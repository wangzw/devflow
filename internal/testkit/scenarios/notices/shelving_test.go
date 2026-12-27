package notices

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/scenarios/scene"
)

func shelvingHarness(t *testing.T, interval time.Duration, opts ...testkit.Option) *testkit.Harness {
	t.Helper()
	all := []testkit.Option{testkit.WithConfig(func(c *host.Config) {
		c.External.PollInterval = interval
		c.Reconcile.Interval = interval
	})}
	all = append(all, opts...)
	return startHarnessUpTo(t, reconcile.ModuleName, all...)
}

func boardedUnit(t *testing.T, h *testkit.Harness, owner, assignee *testkit.FakeSession, parent, title string) *scene.Unit {
	t.Helper()
	u := scene.NewUnit(t, h, project, owner, assignee, scene.Options{
		Title:  title,
		Parent: parent,
		Until:  ledger.EventBoarded,
	})
	u.CompleteWorkItems()
	return u
}

func TestNotifyShelvingDelayedAndAnomaly(t *testing.T) {
	blocker := newNotificationEventBlocker(recipients.EventUnitLanded)
	h := shelvingHarness(t, 5*time.Minute, testkit.WithPlugins(blocker.Plugin()))
	architect, engineer := newSessions(t, h)
	taskID, taskIssue := scene.Task(t, h, project, architect, "Shelving delayed task")
	_ = boardedUnit(t, h, architect, architect, taskID, "Open keeper unit")
	landed1 := boardedUnit(t, h, architect, architect, taskID, "First shelved unit")
	h.Settle()
	if got := scene.Received(t, h, architect, 0); len(got) != 0 {
		t.Fatalf("architect received %s before landing, want none", describeNotifications(got))
	}
	if got := scene.Received(t, h, engineer, 0); len(got) != 0 {
		t.Fatalf("engineer received %s before landing, want none", describeNotifications(got))
	}

	beforePositions := readNotifyPositions(t, h)
	beforeLedger := beforePositions["ledger"]
	blocker.Arm()
	landed1.To(ledger.EventLanded)
	if !blocker.Fired() {
		t.Fatalf("unit-landed blocker did not fire while processing the first landing")
	}
	if got := readNotifyPositions(t, h)["ledger"]; got != beforeLedger {
		t.Fatalf("notify ledger position after failed landing = %d, want %d", got, beforeLedger)
	}
	if rows := readShelvedChanges(t, h); len(rows) != 0 {
		t.Fatalf("shelved rows after failed landing = %+v, want none", rows)
	}

	h.Elapse(10 * time.Minute)
	if rows := readShelvedChanges(t, h); len(rows) != 0 {
		t.Fatalf("shelved rows after exactly 10 minutes = %+v, want none", rows)
	}
	if got := readNotifyPositions(t, h)["ledger"]; got != beforeLedger {
		t.Fatalf("notify ledger position before shelving = %d, want %d", got, beforeLedger)
	}
	if got := scene.Received(t, h, architect, 0); len(got) != 0 {
		t.Fatalf("architect received %s while the landing failed within 10 minutes, want none", describeNotifications(got))
	}

	h.Elapse(5 * time.Minute)
	rows := readShelvedChanges(t, h)
	if len(rows) != 1 || rows[0].Source != "ledger" || rows[0].Project == 0 {
		t.Fatalf("shelved rows after exceeding 10 minutes = %+v, want one ledger row with a project", rows)
	}
	firstRow := rows[0]
	firstPos := readNotifyPositions(t, h)["ledger"]
	if firstPos <= beforeLedger || firstRow.Seq > firstPos {
		t.Fatalf("notify ledger position after shelving = %d, want greater than %d and at least row seq %d", firstPos, beforeLedger, firstRow.Seq)
	}

	// The first landing moved the target, so the second unit can board and land
	// on top of it while the notification blocker stays armed.
	landed2 := boardedUnit(t, h, architect, architect, taskID, "Second shelved unit")
	landed2.To(ledger.EventLanded)
	if !blocker.Fired() {
		t.Fatalf("unit-landed blocker did not fire while processing the second landing")
	}
	h.Elapse(10 * time.Minute)
	if gotRows := readShelvedChanges(t, h); len(gotRows) != 1 {
		t.Fatalf("shelved rows after the second landing within 10 minutes = %+v, want only the first row", gotRows)
	}
	h.Elapse(5 * time.Minute)
	rows = readShelvedChanges(t, h)
	if len(rows) != 2 {
		t.Fatalf("shelved rows after the second landing exceeded 10 minutes = %+v, want two rows", rows)
	}
	if rows[0].Project != rows[1].Project || rows[0].Project == 0 {
		t.Fatalf("shelved projects = %d and %d, want the same non-zero project", rows[0].Project, rows[1].Project)
	}
	if rows[0].Source != "ledger" || rows[1].Source != "ledger" || rows[0].Seq >= rows[1].Seq {
		t.Fatalf("shelved rows = %+v, want two ledger rows ordered by sequence", rows)
	}
	secondPos := readNotifyPositions(t, h)["ledger"]
	if secondPos <= firstPos || rows[1].Seq > secondPos {
		t.Fatalf("notify ledger position after second shelving = %d, want greater than %d and at least row seq %d", secondPos, firstPos, rows[1].Seq)
	}

	h.Elapse(5 * time.Minute)
	anomalies := scene.Anomalies(t, architect, project)
	if len(anomalies) != 1 {
		t.Fatalf("anomalies for two shelved rows = %+v, want one notification-shelved", anomalies)
	}
	anomaly := anomalies[0]
	if anomaly.Kind != "notification-shelved" || anomaly.Item != "" {
		t.Fatalf("anomaly = %+v, want project-scoped notification-shelved", anomaly)
	}
	if len(anomaly.Recipients) != 1 || anomaly.Recipients[0] != "architect-a" {
		t.Fatalf("anomaly recipients = %v, want [architect-a]", anomaly.Recipients)
	}
	assertTextContains(t, testkit.Notification{Number: 0, Event: anomaly.Kind, Text: anomaly.Text},
		fmt.Sprintf("%s: 2 shelved notification changes from ledger", project),
		"latest error: "+errBlockedWrite.Error())

	architectBefore := scene.Received(t, h, architect, 0)
	if len(architectBefore) != 1 {
		t.Fatalf("architect received %s for two shelved rows, want one anomaly notice", describeNotifications(architectBefore))
	}
	anomalyNotice := architectBefore[0]
	if anomalyNotice.Event != recipients.EventAnomaly {
		t.Fatalf("architect notice event = %q, want %q", anomalyNotice.Event, recipients.EventAnomaly)
	}
	assertItem(t, anomalyNotice, "")
	assertRecipients(t, anomalyNotice, "architect-a")
	if len(anomalyNotice.Anomalies) != 1 || anomalyNotice.Anomalies[0] != anomaly.ID {
		t.Fatalf("anomaly notice ids = %v, want [%d]", anomalyNotice.Anomalies, anomaly.ID)
	}
	if got := scene.Received(t, h, engineer, 0); len(got) != 0 {
		t.Fatalf("engineer received %s for the project anomaly, want none", describeNotifications(got))
	}

	addIssueComment(t, h, taskIssue, "alice", "later comment one")
	addIssueComment(t, h, taskIssue, "bob", "later comment two")
	h.Elapse(5 * time.Minute)
	later := scene.Received(t, h, architect, anomalyNotice.Number)
	if len(later) != 2 {
		t.Fatalf("architect received %s after two comments, want two issue-comment notices", describeNotifications(later))
	}
	assertEventsInOrder(t, later, recipients.EventIssueComment, recipients.EventIssueComment)
	for i, comment := range later {
		assertItem(t, comment, taskID)
		assertRecipients(t, comment, "architect-a")
		assertDelayed(t, comment, false)
		wantBody := []string{"later comment one", "later comment two"}[i]
		assertTextContains(t, comment, wantBody)
	}
	commentMax := later[len(later)-1].Number
	if commentMax <= anomalyNotice.Number {
		t.Fatalf("comment notice numbers = %d, want greater than anomaly #%d", commentMax, anomalyNotice.Number)
	}
	if got := readNotifyPositions(t, h)["ledger"]; got != secondPos {
		t.Fatalf("notify ledger position after comments = %d, want unchanged %d", got, secondPos)
	}
	if got := scene.Received(t, h, architect, commentMax); len(got) != 0 {
		t.Fatalf("architect received %s after the two comments, want none", describeNotifications(got))
	}

	blocker.Disarm()
	h.Elapse(time.Hour)
	retried := scene.Received(t, h, architect, commentMax)
	if len(retried) != 2 {
		t.Fatalf("architect received %s after the hourly retry, want two delayed unit-landed notices", describeNotifications(retried))
	}
	assertEventsInOrder(t, retried, recipients.EventUnitLanded, recipients.EventUnitLanded)
	items := map[string]bool{}
	for i, notice := range retried {
		if notice.Number <= commentMax {
			t.Fatalf("delayed notice #%d is not greater than later comment notice #%d", notice.Number, commentMax)
		}
		if i > 0 && notice.Number <= retried[i-1].Number {
			t.Fatalf("delayed notifications %s are not in ascending number order", describeNotifications(retried))
		}
		assertRecipients(t, notice, "architect-a")
		assertDelayed(t, notice, true)
		if notice.Item == nil {
			t.Fatalf("delayed notice #%d has no item", notice.Number)
		}
		items[fmt.Sprint(notice.Item.ID)] = true
	}
	if !items[landed1.ID] || !items[landed2.ID] {
		t.Fatalf("delayed notice items = %v, want %s and %s", items, landed1.ID, landed2.ID)
	}
	if got := architect.Notifications(retried[len(retried)-1].Number + 1000); len(got.Notifications) == 0 {
		t.Fatalf("querying with a large number returned no notifications, want the delayed notices to remain visible")
	} else {
		seen := 0
		for _, notice := range got.Notifications {
			if notice.Event == recipients.EventUnitLanded && notice.Delayed {
				seen++
			}
		}
		if seen != 2 {
			t.Fatalf("querying with a large number found %d delayed unit-landed notices, want 2", seen)
		}
	}
	if rows := readShelvedChanges(t, h); len(rows) != 0 {
		t.Fatalf("shelved rows after successful retry = %+v, want none", rows)
	}
	if positions := readNotifyPositions(t, h); positions["ledger"] != secondPos {
		t.Fatalf("notify ledger position after retry = %d, want unchanged %d", positions["ledger"], secondPos)
	}
	if anomalies := scene.Anomalies(t, architect, project); len(anomalies) != 0 {
		t.Fatalf("anomalies after retry and reconcile = %+v, want none", anomalies)
	}
	if got := scene.Received(t, h, architect, retried[len(retried)-1].Number); len(got) != 0 {
		t.Fatalf("architect received %s after successful retry, want none", describeNotifications(got))
	}
}

func TestNotifyShelvingTransitionsAndFaults(t *testing.T) {
	t.Run("shelved write failure keeps state and retries once", func(t *testing.T) {
		notifyBlocker := newNotificationEventBlocker(recipients.EventUnitLanded)
		shelveBlocker := newTableWriteBlocker("notify_shelved")
		h := shelvingHarness(t, 5*time.Minute,
			testkit.WithPlugins(notifyBlocker.Plugin(), shelveBlocker.Plugin()))
		architect, engineer := newSessions(t, h)
		taskID, _ := scene.Task(t, h, project, architect, "Shelved write fault task")
		_ = boardedUnit(t, h, architect, engineer, taskID, "Shelved write fault keeper")
		unit := boardedUnit(t, h, architect, engineer, taskID, "Shelved write fault unit")
		h.Settle()

		beforePositions := readNotifyPositions(t, h)
		beforeLedger := beforePositions["ledger"]
		notifyBlocker.Arm()
		shelveBlocker.Arm()
		unit.To(ledger.EventLanded)
		if !notifyBlocker.Fired() {
			t.Fatalf("unit-landed blocker did not fire")
		}
		if got := readNotifyPositions(t, h)["ledger"]; got != beforeLedger {
			t.Fatalf("notify ledger position after first failure = %d, want %d", got, beforeLedger)
		}

		h.Elapse(10 * time.Minute)
		if rows := readShelvedChanges(t, h); len(rows) != 0 {
			t.Fatalf("shelved rows at 10 minutes = %+v, want none", rows)
		}
		if shelveBlocker.Fired() {
			t.Fatalf("notify_shelved write blocker fired at exactly 10 minutes")
		}
		h.Elapse(5 * time.Minute)
		if !shelveBlocker.Fired() {
			t.Fatalf("notify_shelved write blocker did not fire when shelving after 10 minutes")
		}
		if rows := readShelvedChanges(t, h); len(rows) != 0 {
			t.Fatalf("shelved rows after failed shelve insert = %+v, want none", rows)
		}
		if got := readNotifyPositions(t, h)["ledger"]; got != beforeLedger {
			t.Fatalf("notify ledger position after failed shelve insert = %d, want %d", got, beforeLedger)
		}
		if got := scene.Received(t, h, engineer, 0); len(got) != 0 {
			t.Fatalf("engineer received %s after failed shelve insert, want none", describeNotifications(got))
		}

		shelveBlocker.Disarm()
		h.Elapse(5 * time.Minute)
		rows := readShelvedChanges(t, h)
		if len(rows) != 1 || rows[0].Source != "ledger" || rows[0].Project == 0 {
			t.Fatalf("shelved rows after retry = %+v, want one ledger row", rows)
		}
		shelvedRow := rows[0]
		if !strings.Contains(shelvedRow.LastError, errBlockedWrite.Error()) {
			t.Fatalf("shelved last_error = %q, want it to contain %q", shelvedRow.LastError, errBlockedWrite.Error())
		}
		if shelvedRow.Seq > readNotifyPositions(t, h)["ledger"] {
			t.Fatalf("notify ledger position = %d, want at least shelved seq %d", readNotifyPositions(t, h)["ledger"], shelvedRow.Seq)
		}
		if got := scene.Received(t, h, engineer, 0); len(got) != 0 {
			t.Fatalf("engineer received %s after shelving, want none", describeNotifications(got))
		}

		notifyBlocker.Disarm()
		positionsBeforeRetry := readNotifyPositions(t, h)
		h.Elapse(time.Hour)
		if rows := readShelvedChanges(t, h); len(rows) != 0 {
			t.Fatalf("shelved rows after restore = %+v, want none", rows)
		}
		received := scene.Received(t, h, engineer, 0)
		if len(received) != 1 {
			t.Fatalf("engineer received %s after restore, want one delayed unit-landed", describeNotifications(received))
		}
		notice := received[0]
		if notice.Event != recipients.EventUnitLanded {
			t.Fatalf("restored notice event = %q, want %q", notice.Event, recipients.EventUnitLanded)
		}
		assertItem(t, notice, unit.ID)
		assertRecipients(t, notice, "engineer-1")
		assertDelayed(t, notice, true)
		if positions := readNotifyPositions(t, h); positions["ledger"] != positionsBeforeRetry["ledger"] {
			t.Fatalf("notify ledger position after restore = %d, want %d", positions["ledger"], positionsBeforeRetry["ledger"])
		}

		h.Elapse(time.Hour)
		if got := scene.Received(t, h, engineer, notice.Number); len(got) != 0 {
			t.Fatalf("engineer received %s after another hourly round, want none", describeNotifications(got))
		}
	})

	t.Run("retry notification write failure keeps state and succeeds once", func(t *testing.T) {
		notifyBlocker := newNotificationEventBlocker(recipients.EventUnitLanded)
		h := shelvingHarness(t, 5*time.Minute, testkit.WithPlugins(notifyBlocker.Plugin()))
		architect, engineer := newSessions(t, h)
		taskID, _ := scene.Task(t, h, project, architect, "Retry fault task")
		_ = boardedUnit(t, h, architect, engineer, taskID, "Retry fault keeper")
		unit := boardedUnit(t, h, architect, engineer, taskID, "Retry fault unit")
		h.Settle()

		beforeLedger := readNotifyPositions(t, h)["ledger"]
		notifyBlocker.Arm()
		unit.To(ledger.EventLanded)
		if !notifyBlocker.Fired() {
			t.Fatalf("unit-landed blocker did not fire")
		}
		h.Elapse(15 * time.Minute)
		rows := readShelvedChanges(t, h)
		if len(rows) != 1 {
			t.Fatalf("shelved rows before hourly retry = %+v, want one row", rows)
		}
		shelved := rows[0]
		positionsBeforeRetry := readNotifyPositions(t, h)
		if positionsBeforeRetry["ledger"] <= beforeLedger {
			t.Fatalf("notify ledger position after shelving = %d, want greater than %d", positionsBeforeRetry["ledger"], beforeLedger)
		}

		h.Elapse(5 * time.Minute)
		architectBeforeRetry := scene.Received(t, h, architect, 0)
		if len(architectBeforeRetry) != 1 || architectBeforeRetry[0].Event != recipients.EventAnomaly {
			t.Fatalf("architect notifications before retry = %s, want one anomaly notice", describeNotifications(architectBeforeRetry))
		}
		architectLast := architectBeforeRetry[0].Number
		h.Elapse(40 * time.Minute)
		rows = readShelvedChanges(t, h)
		if len(rows) != 1 {
			t.Fatalf("shelved rows after failed hourly retry = %+v, want one row", rows)
		}
		afterFailed := rows[0]
		if afterFailed.Source != shelved.Source || afterFailed.Seq != shelved.Seq ||
			afterFailed.Project != shelved.Project || !afterFailed.FirstFailedAt.Equal(shelved.FirstFailedAt) {
			t.Fatalf("shelved row after failed retry = %+v, want identity of %+v", afterFailed, shelved)
		}
		if afterFailed.Attempts <= shelved.Attempts {
			t.Fatalf("shelved attempts after failed retry = %d, want greater than %d", afterFailed.Attempts, shelved.Attempts)
		}
		if !afterFailed.LastFailedAt.After(shelved.LastFailedAt) {
			t.Fatalf("last failed at = %v, want after %v", afterFailed.LastFailedAt, shelved.LastFailedAt)
		}
		if !strings.Contains(afterFailed.LastError, errBlockedWrite.Error()) {
			t.Fatalf("shelved last_error after failed retry = %q, want it to contain %q", afterFailed.LastError, errBlockedWrite.Error())
		}
		if positions := readNotifyPositions(t, h); positions["ledger"] != positionsBeforeRetry["ledger"] {
			t.Fatalf("notify ledger position after failed retry = %d, want unchanged %d", positions["ledger"], positionsBeforeRetry["ledger"])
		}
		if got := scene.Received(t, h, engineer, 0); len(got) != 0 {
			t.Fatalf("engineer received %s after failed retry, want none", describeNotifications(got))
		}
		if got := scene.Received(t, h, architect, architectLast); len(got) != 0 {
			t.Fatalf("architect received %s after failed retry, want none", describeNotifications(got))
		}

		notifyBlocker.Disarm()
		h.Elapse(time.Hour)
		if rows := readShelvedChanges(t, h); len(rows) != 0 {
			t.Fatalf("shelved rows after successful retry = %+v, want none", rows)
		}
		received := scene.Received(t, h, engineer, 0)
		if len(received) != 1 {
			t.Fatalf("engineer received %s after successful retry, want one delayed unit-landed", describeNotifications(received))
		}
		notice := received[0]
		if notice.Event != recipients.EventUnitLanded {
			t.Fatalf("restored notice event = %q, want %q", notice.Event, recipients.EventUnitLanded)
		}
		assertItem(t, notice, unit.ID)
		assertRecipients(t, notice, "engineer-1")
		assertDelayed(t, notice, true)
		if positions := readNotifyPositions(t, h); positions["ledger"] != positionsBeforeRetry["ledger"] {
			t.Fatalf("notify ledger position after successful retry = %d, want unchanged %d", positions["ledger"], positionsBeforeRetry["ledger"])
		}
		h.Restart(testkit.WithPlugins())
		if got := scene.Received(t, h, engineer, notice.Number); len(got) != 0 {
			t.Fatalf("engineer received %s after restart, want none", describeNotifications(got))
		}
	})

	t.Run("partial retry success keeps anomaly until remaining row drops", func(t *testing.T) {
		notifyBlocker := newNotificationEventBlocker(recipients.EventUnitLanded)
		remainingBlocker := &writeBlocker{match: func(query string, args []any) bool {
			if writtenSQLTable(query) != "notifications" {
				return false
			}
			for _, arg := range args {
				if text, ok := arg.(string); ok && strings.Contains(text, "Partial retry remaining") {
					return true
				}
			}
			return false
		}}
		h := shelvingHarness(t, 5*time.Minute,
			testkit.WithPlugins(notifyBlocker.Plugin(), remainingBlocker.Plugin()))
		architect, engineer := newSessions(t, h)
		taskID, _ := scene.Task(t, h, project, architect, "Partial retry task")
		_ = boardedUnit(t, h, architect, engineer, taskID, "Partial retry keeper")
		firstUnit := boardedUnit(t, h, architect, engineer, taskID, "Partial retry first")
		h.Settle()

		notifyBlocker.Arm()
		firstUnit.To(ledger.EventLanded)
		if !notifyBlocker.Fired() {
			t.Fatalf("unit-landed blocker did not fire for the first unit")
		}
		h.Elapse(15 * time.Minute)
		rows := readShelvedChanges(t, h)
		if len(rows) != 1 {
			t.Fatalf("shelved rows after first unit = %+v, want one row", rows)
		}
		firstRow := rows[0]

		remainingUnit := boardedUnit(t, h, architect, engineer, taskID, "Partial retry remaining")
		notifyBlocker.Arm()
		remainingUnit.To(ledger.EventLanded)
		if !notifyBlocker.Fired() {
			t.Fatalf("unit-landed blocker did not fire for the remaining unit")
		}
		h.Elapse(15 * time.Minute)
		h.Elapse(5 * time.Minute)
		rows = readShelvedChanges(t, h)
		if len(rows) != 2 {
			t.Fatalf("shelved rows after second unit = %+v, want two rows", rows)
		}
		if rows[0].Source != "ledger" || rows[1].Source != "ledger" || rows[0].Seq != firstRow.Seq || rows[1].Seq <= rows[0].Seq {
			t.Fatalf("shelved rows = %+v, want two ordered ledger rows after %d", rows, firstRow.Seq)
		}
		remainingRow := rows[1]

		anomalies := scene.Anomalies(t, architect, project)
		if len(anomalies) != 1 || anomalies[0].Kind != "notification-shelved" {
			t.Fatalf("anomalies before partial retry = %+v, want one notification-shelved", anomalies)
		}
		anomaly := anomalies[0]
		architectBefore := scene.Received(t, h, architect, 0)
		if len(architectBefore) != 1 || architectBefore[0].Event != recipients.EventAnomaly {
			t.Fatalf("architect received %s before partial retry, want one anomaly notice", describeNotifications(architectBefore))
		}
		anomalyNotice := architectBefore[0]
		if got := scene.Received(t, h, engineer, 0); len(got) != 0 {
			t.Fatalf("engineer received %s before partial retry, want none", describeNotifications(got))
		}

		notifyBlocker.Disarm()
		remainingBlocker.Arm()
		h.Elapse(time.Hour)
		rows = readShelvedChanges(t, h)
		if len(rows) != 1 || rows[0].Source != remainingRow.Source || rows[0].Seq != remainingRow.Seq {
			t.Fatalf("shelved rows after partial retry = %+v, want remaining row %s/%d", rows, remainingRow.Source, remainingRow.Seq)
		}
		if rows[0].Attempts <= remainingRow.Attempts || !strings.Contains(rows[0].LastError, errBlockedWrite.Error()) {
			t.Fatalf("remaining row after partial retry = %+v, want attempts greater than %d and last error containing %q",
				rows[0], remainingRow.Attempts, errBlockedWrite.Error())
		}
		if !remainingBlocker.Fired() {
			t.Fatalf("remaining notification blocker did not fire during partial retry")
		}
		received := scene.Received(t, h, engineer, 0)
		if len(received) != 1 || received[0].Event != recipients.EventUnitLanded || received[0].Item == nil || fmt.Sprint(received[0].Item.ID) != firstUnit.ID {
			t.Fatalf("engineer received %s after partial retry, want only delayed unit-landed for item %s", describeNotifications(received), firstUnit.ID)
		}
		assertRecipients(t, received[0], "engineer-1")
		assertDelayed(t, received[0], true)
		if got := scene.Received(t, h, architect, anomalyNotice.Number); len(got) != 0 {
			t.Fatalf("architect received %s after partial retry, want no new anomaly notice", describeNotifications(got))
		}
		stillAnomalies := scene.Anomalies(t, architect, project)
		if len(stillAnomalies) != 1 || stillAnomalies[0].ID != anomaly.ID || stillAnomalies[0].Kind != "notification-shelved" {
			t.Fatalf("anomalies after partial retry = %+v, want retained anomaly %d", stillAnomalies, anomaly.ID)
		}

		triggersBeforeDrop := remainingBlocker.TriggerCount()
		setShelvedFirstFailedAt(t, h, remainingRow.Source, remainingRow.Seq, h.Clock().Now().Add(-8*24*time.Hour))
		h.Elapse(time.Hour)
		if rows := readShelvedChanges(t, h); len(rows) != 0 {
			t.Fatalf("shelved rows after remaining row expiry = %+v, want none", rows)
		}
		if got := remainingBlocker.TriggerCount(); got != triggersBeforeDrop+1 {
			t.Fatalf("remaining blocker triggers after expiry retry = %d, want %d", got, triggersBeforeDrop+1)
		}
		if got := scene.Anomalies(t, architect, project); len(got) != 0 {
			t.Fatalf("anomalies after remaining row expiry = %+v, want none", got)
		}
		architectAll := scene.Received(t, h, architect, 0)
		if len(architectAll) != 1 || architectAll[0].Event != recipients.EventAnomaly {
			t.Fatalf("architect received %s after remaining row expiry, want only the anomaly notice", describeNotifications(architectAll))
		}
		engineerAll := scene.Received(t, h, engineer, 0)
		if len(engineerAll) != 1 || engineerAll[0].Event != recipients.EventUnitLanded || engineerAll[0].Item == nil || fmt.Sprint(engineerAll[0].Item.ID) != firstUnit.ID {
			t.Fatalf("engineer received %s after remaining row expiry, want only the first delayed unit-landed notice", describeNotifications(engineerAll))
		}
		drops := 0
		for _, record := range readServiceLogRecords(t, h) {
			if record["msg"] != "notify: dropped shelved change after 7 days" {
				continue
			}
			drops++
			if fmt.Sprint(record["stream"]) != remainingRow.Source || fmt.Sprint(record["seq"]) != fmt.Sprint(remainingRow.Seq) ||
				fmt.Sprint(record["project"]) != fmt.Sprint(remainingRow.Project) {
				t.Errorf("drop log = %v, want remaining row %s/%d project %d", record, remainingRow.Source, remainingRow.Seq, remainingRow.Project)
			}
			if errText, _ := record["error"].(string); !strings.Contains(errText, errBlockedWrite.Error()) {
				t.Errorf("drop log error = %v, want it to contain %q", record["error"], errBlockedWrite.Error())
			}
		}
		if drops != 1 {
			t.Fatalf("drop log records = %d, want 1", drops)
		}
	})

	t.Run("kill and restart preserve shelved rows and run startup retry", func(t *testing.T) {
		notifyBlocker := newNotificationEventBlocker(recipients.EventUnitLanded)
		h := shelvingHarness(t, 5*time.Minute, testkit.WithPlugins(notifyBlocker.Plugin()))
		architect, engineer := newSessions(t, h)
		taskID, _ := scene.Task(t, h, project, architect, "Restart shelving task")
		_ = boardedUnit(t, h, architect, engineer, taskID, "Restart shelving keeper")
		unit := boardedUnit(t, h, architect, engineer, taskID, "Restart shelving unit")
		h.Settle()

		notifyBlocker.Arm()
		unit.To(ledger.EventLanded)
		h.Elapse(15 * time.Minute)
		rows := readShelvedChanges(t, h)
		if len(rows) != 1 {
			t.Fatalf("shelved rows before kill = %+v, want one row", rows)
		}
		before := rows[0]
		positionsBefore := readNotifyPositions(t, h)

		h.Kill()
		if positions := readNotifyPositions(t, h); positions["ledger"] != positionsBefore["ledger"] {
			t.Fatalf("notify ledger position after kill = %d, want %d", positions["ledger"], positionsBefore["ledger"])
		}
		h.Restart(testkit.WithPlugins(notifyBlocker.Plugin()))
		h.Settle()
		rows = readShelvedChanges(t, h)
		if len(rows) != 1 {
			t.Fatalf("shelved rows after restart with blocker = %+v, want one row", rows)
		}
		afterStartupFailure := rows[0]
		if afterStartupFailure.Source != before.Source || afterStartupFailure.Seq != before.Seq ||
			afterStartupFailure.Project != before.Project || !afterStartupFailure.FirstFailedAt.Equal(before.FirstFailedAt) {
			t.Fatalf("shelved row after restart = %+v, want identity of %+v", afterStartupFailure, before)
		}
		if afterStartupFailure.Attempts <= before.Attempts {
			t.Fatalf("shelved attempts after startup retry = %d, want greater than %d", afterStartupFailure.Attempts, before.Attempts)
		}
		if positions := readNotifyPositions(t, h); positions["ledger"] != positionsBefore["ledger"] {
			t.Fatalf("notify ledger position after startup retry failure = %d, want %d", positions["ledger"], positionsBefore["ledger"])
		}
		if got := scene.Received(t, h, engineer, 0); len(got) != 0 {
			t.Fatalf("engineer received %s after startup retry failure, want none", describeNotifications(got))
		}

		notifyBlocker.Disarm()
		h.Kill()
		h.Restart(testkit.WithPlugins())
		h.Settle()
		if rows := readShelvedChanges(t, h); len(rows) != 0 {
			t.Fatalf("shelved rows after successful startup retry = %+v, want none", rows)
		}
		received := scene.Received(t, h, engineer, 0)
		if len(received) != 1 {
			t.Fatalf("engineer received %s after successful startup retry, want one delayed unit-landed", describeNotifications(received))
		}
		notice := received[0]
		if notice.Event != recipients.EventUnitLanded {
			t.Fatalf("startup retry notice event = %q, want %q", notice.Event, recipients.EventUnitLanded)
		}
		assertItem(t, notice, unit.ID)
		assertRecipients(t, notice, "engineer-1")
		assertDelayed(t, notice, true)
		if positions := readNotifyPositions(t, h); positions["ledger"] != positionsBefore["ledger"] {
			t.Fatalf("notify ledger position after successful startup retry = %d, want %d", positions["ledger"], positionsBefore["ledger"])
		}
		h.Restart(testkit.WithPlugins())
		if got := scene.Received(t, h, engineer, notice.Number); len(got) != 0 {
			t.Fatalf("engineer received %s after another restart, want none", describeNotifications(got))
		}
	})

	t.Run("drop after seven days logs without notification and clears anomaly", func(t *testing.T) {
		notifyBlocker := newNotificationEventBlocker(recipients.EventUnitLanded)
		h := shelvingHarness(t, 24*time.Hour, testkit.WithPlugins(notifyBlocker.Plugin()))
		architect, engineer := newSessions(t, h)
		taskID, _ := scene.Task(t, h, project, architect, "Expired shelving task")
		_ = boardedUnit(t, h, architect, engineer, taskID, "Expired shelving keeper")
		unit := boardedUnit(t, h, architect, engineer, taskID, "Expired shelving unit")
		h.Settle()

		notifyBlocker.Arm()
		unit.To(ledger.EventLanded)
		if !notifyBlocker.Fired() {
			t.Fatalf("unit-landed blocker did not fire")
		}
		h.Elapse(24 * time.Hour)
		rows := readShelvedChanges(t, h)
		if len(rows) != 1 {
			t.Fatalf("shelved rows after first day = %+v, want one row", rows)
		}
		shelved := rows[0]
		if shelved.Project == 0 {
			t.Fatalf("shelved project = 0, want a real project")
		}
		positionsAfterShelf := readNotifyPositions(t, h)
		if positionsAfterShelf["ledger"] <= 0 {
			t.Fatalf("notify ledger position after shelving = %d, want positive", positionsAfterShelf["ledger"])
		}

		h.Elapse(24 * time.Hour)
		anomalies := scene.Anomalies(t, architect, project)
		if len(anomalies) != 1 || anomalies[0].Kind != "notification-shelved" {
			t.Fatalf("anomalies after second day = %+v, want one notification-shelved", anomalies)
		}
		beforeDrop := scene.Received(t, h, architect, 0)
		if len(beforeDrop) != 1 || beforeDrop[0].Event != recipients.EventAnomaly {
			t.Fatalf("architect notifications before drop = %s, want one anomaly notice", describeNotifications(beforeDrop))
		}
		lastNotice := beforeDrop[0].Number
		if got := scene.Received(t, h, engineer, 0); len(got) != 0 {
			t.Fatalf("engineer received %s before drop, want none", describeNotifications(got))
		}

		for i := 0; i < 6; i++ {
			h.Elapse(24 * time.Hour)
		}
		if rows := readShelvedChanges(t, h); len(rows) != 0 {
			t.Fatalf("shelved rows after seven days = %+v, want none", rows)
		}
		if positions := readNotifyPositions(t, h); positions["ledger"] != positionsAfterShelf["ledger"] {
			t.Fatalf("notify ledger position after drop = %d, want unchanged %d", positions["ledger"], positionsAfterShelf["ledger"])
		}
		if got := scene.Received(t, h, architect, lastNotice); len(got) != 0 {
			t.Fatalf("architect received %s after drop, want none", describeNotifications(got))
		}
		if got := scene.Received(t, h, engineer, 0); len(got) != 0 {
			t.Fatalf("engineer received %s after drop, want none", describeNotifications(got))
		}
		if anomalies := scene.Anomalies(t, architect, project); len(anomalies) != 0 {
			t.Fatalf("anomalies after drop and reconcile = %+v, want none", anomalies)
		}

		drops := 0
		for _, record := range readServiceLogRecords(t, h) {
			if record["msg"] != "notify: dropped shelved change after 7 days" {
				continue
			}
			drops++
			if fmt.Sprint(record["stream"]) != shelved.Source {
				t.Errorf("drop log stream = %v, want %s", record["stream"], shelved.Source)
			}
			if fmt.Sprint(record["seq"]) != fmt.Sprint(shelved.Seq) {
				t.Errorf("drop log seq = %v, want %d", record["seq"], shelved.Seq)
			}
			if fmt.Sprint(record["project"]) != fmt.Sprint(shelved.Project) {
				t.Errorf("drop log project = %v, want %d", record["project"], shelved.Project)
			}
			if errText, _ := record["error"].(string); !strings.Contains(errText, errBlockedWrite.Error()) {
				t.Errorf("drop log error = %v, want it to contain %q", record["error"], errBlockedWrite.Error())
			}
		}
		if drops != 1 {
			t.Fatalf("drop log records = %d, want 1", drops)
		}
	})

	t.Run("service shelving query retains project zero rows in order and reconcile ignores them", func(t *testing.T) {
		h := shelvingHarness(t, 5*time.Minute)
		architect, engineer := newSessions(t, h)
		h.Settle()
		now := h.Clock().Now().UTC()
		want := []notify.ShelvedChange{
			{
				Project: 0, Source: "train", Seq: 7, Attempts: 2, LastError: "train later",
				FirstFailedAt: now.Add(-3 * time.Hour), LastFailedAt: now.Add(-2 * time.Hour),
			},
			{
				Project: 0, Source: "ledger", Seq: 4, Attempts: 1, LastError: "ledger error",
				FirstFailedAt: now.Add(-2 * time.Hour), LastFailedAt: now.Add(-time.Hour),
			},
			{
				Project: 0, Source: "external", Seq: 9, Attempts: 3, LastError: "external error",
				FirstFailedAt: now.Add(-time.Hour), LastFailedAt: now,
			},
			{
				Project: 0, Source: "train", Seq: 2, Attempts: 1, LastError: "train early",
				FirstFailedAt: now.Add(-4 * time.Hour), LastFailedAt: now.Add(-3 * time.Hour),
			},
		}
		seedShelvedChanges(t, h, want...)

		got := readShelvedChanges(t, h)
		ordered := []notify.ShelvedChange{
			want[2], // external seq 9
			want[1], // ledger seq 4
			want[3], // train seq 2
			want[0], // train seq 7
		}
		if len(got) != len(ordered) {
			t.Fatalf("Shelved returned %d rows, want %d: %+v", len(got), len(ordered), got)
		}
		for i := range ordered {
			if got[i].Project != ordered[i].Project || got[i].Source != ordered[i].Source ||
				got[i].Seq != ordered[i].Seq || got[i].Attempts != ordered[i].Attempts ||
				got[i].LastError != ordered[i].LastError ||
				!got[i].FirstFailedAt.Equal(ordered[i].FirstFailedAt) ||
				!got[i].LastFailedAt.Equal(ordered[i].LastFailedAt) {
				t.Errorf("Shelved[%d] = %+v, want %+v", i, got[i], ordered[i])
			}
		}

		h.Elapse(5 * time.Minute)
		if anomalies := scene.Anomalies(t, architect, project); len(anomalies) != 0 {
			t.Fatalf("anomalies for project zero shelved rows = %+v, want none", anomalies)
		}
		if got := scene.Received(t, h, architect, 0); len(got) != 0 {
			t.Fatalf("architect received %s for project zero shelved rows, want none", describeNotifications(got))
		}
		if got := scene.Received(t, h, engineer, 0); len(got) != 0 {
			t.Fatalf("engineer received %s for project zero shelved rows, want none", describeNotifications(got))
		}
		kept := readShelvedChanges(t, h)
		if len(kept) != len(ordered) {
			t.Fatalf("Shelved rows after reconcile = %+v, want %d rows preserved", kept, len(ordered))
		}
	})
}
