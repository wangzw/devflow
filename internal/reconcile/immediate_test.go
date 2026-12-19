package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
	"github.com/wangzw/devflow/internal/session"
)

func immediateLedgerMethodCalls(f *fakeLedger, method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	count := 0
	for _, call := range f.calls {
		if call.Method == method {
			count++
		}
	}
	return count
}

func immediateEventChange(t *testing.T, seq int64, project external.ProjectID, item ledger.ItemID, kind string, data []byte) ledger.Change {
	t.Helper()
	return ledger.Change{
		Seq:     seq,
		Project: project,
		Item:    item,
		Kind:    kind,
		At:      checkBase,
		Data:    data,
	}
}

func immediateTaskItem(id ledger.ItemID, project external.ProjectID, issue int, owner, assignee session.SessionID) ledger.Item {
	return ledger.Item{
		ID:       id,
		Project:  project,
		Kind:     ledger.KindTask,
		Title:    "task",
		Issue:    issue,
		Owner:    owner,
		Assignee: assignee,
		Status:   ledger.EventCompleted,
		Ended:    true,
		EndedAt:  checkBase,
	}
}

func immediateUnitItem(id, parent ledger.ItemID, project external.ProjectID, issue int, owner, assignee session.SessionID) ledger.Item {
	return ledger.Item{
		ID:       id,
		Parent:   parent,
		Project:  project,
		Kind:     ledger.KindUnit,
		Title:    "unit",
		Issue:    issue,
		Owner:    owner,
		Assignee: assignee,
		Status:   ledger.EventCompleted,
		Ended:    true,
		EndedAt:  checkBase,
	}
}

func immediateTrigger(t *testing.T, f *runnerFixture, changes ...ledger.Change) {
	t.Helper()
	f.led.putChanges(changes...)
	f.led.signalChanges()
	waitForRunner(t, "five-second wait registration", func() bool {
		return f.clk.hasWaiterAt(checkBase.Add(immediateWait))
	})
	f.clk.Advance(immediateWait)
	waitRunnerIdle(t, f.svc)
}

func immediateRaisingFacts(issues ...int) external.Facts {
	list := make([]external.Issue, 0, len(issues))
	for _, number := range issues {
		list = append(list, external.Issue{Number: number, Title: "issue", Open: true})
	}
	return external.Facts{Issues: list, ReadAt: checkReadAt(checkBase.Add(6 * time.Second))}
}

// TestImmediateRaisesTaskAndUnitsInScope checks an immediate check raises only anomalies for the completed task and its units.
func TestImmediateRaisesTaskAndUnitsInScope(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Hour, time.Hour, "")
	f.addProject(1, "example/app")
	f.led.putOwners(1, 101)
	f.led.putItem(immediateTaskItem(10, 1, 5, 101, 0))
	f.led.putItem(immediateUnitItem(11, 10, 1, 6, 101, 102))
	work := ledger.Item{
		ID: 12, Parent: 11, Project: 1, Kind: ledger.KindWorkItem, Title: "work",
		Issue: 7, Owner: 101, Status: ledger.EventCompleted, Ended: true, EndedAt: checkBase,
	}
	f.led.putItem(work)
	f.led.putItem(immediateTaskItem(20, 1, 8, 101, 0))

	startRunner(t, f.svc)
	waitRunnerIdle(t, f.svc)

	tell := listTestTell(t, rules.RoleOwner)
	basis := listTestBasis(t, "event:0;reopened:-")
	makeWatch := func(kind Kind, key string, item ledger.ItemID, text string, since time.Time) anomalyRow {
		return anomalyRow{
			ProjectID: 1,
			Kind:      kind,
			Key:       key,
			ItemID:    itemIDPointer(item),
			Since:     since,
			Text:      text,
			Tell:      tell,
			Basis:     basis,
		}
	}
	taskWatch := makeWatch(KindIssueLeftOpen, "item/10", 10, "task watching", checkBase.Add(-10*time.Minute))
	unitWatch := makeWatch(KindIssueLeftOpen, "item/11", 11, "unit watching", checkBase.Add(-9*time.Minute))
	workWatch := makeWatch(KindIssueLeftOpen, "item/12", 12, "work watching", checkBase.Add(-8*time.Minute))
	otherTaskWatch := makeWatch(KindIssueLeftOpen, "item/20", 20, "other task watching", checkBase.Add(-7*time.Minute))
	noItemWatch := makeWatch(KindIssueUnrecorded, "issue/9", 0, "no item watching", checkBase.Add(-6*time.Minute))
	for _, row := range []*anomalyRow{&taskWatch, &unitWatch, &workWatch, &otherTaskWatch, &noItemWatch} {
		if err := f.db.Create(row).Error; err != nil {
			t.Fatalf("insert watching anomaly %s: %v", row.Key, err)
		}
	}
	workCopy := workWatch
	otherTaskCopy := otherTaskWatch
	noItemCopy := noItemWatch

	f.ext.putFacts(1, immediateRaisingFacts(5, 6, 7, 8, 9))
	immediateTrigger(t, f, runnerChange(t, 1, 1, 10, ledger.EventCompleted, checkBase))

	if got := fakeExternalMethodCalls(f.ext, "Refresh"); got != 1 {
		t.Fatalf("Refresh calls = %d, want 1", got)
	}
	alive, ok := runnerAlive(t, f.db)
	if !ok || alive.At == nil || !alive.At.Equal(checkBase.Add(immediateWait)) {
		t.Fatalf("alive record = %+v (present=%v), want %v", alive, ok, checkBase.Add(immediateWait))
	}
	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 5 {
		t.Fatalf("anomalies = %d, want 5: %+v", len(rows), rows)
	}
	byKey := make(map[string]anomalyRow, len(rows))
	for _, row := range rows {
		byKey[row.Key] = row
	}
	raisedAt := checkBase.Add(immediateWait)
	for _, key := range []string{"item/10", "item/11"} {
		row := byKey[key]
		if row.RaisedAt == nil || !row.RaisedAt.Equal(raisedAt) {
			t.Errorf("%s raised_at = %v, want %v", key, row.RaisedAt, raisedAt)
		}
		if row.NotifiedAt == nil || !row.NotifiedAt.Equal(raisedAt) {
			t.Errorf("%s notified_at = %v, want %v", key, row.NotifiedAt, raisedAt)
		}
		if row.ClearedAt != nil || row.DismissedAt != nil {
			t.Errorf("%s row = %+v, want live and not dismissed", key, row)
		}
	}
	if got := byKey["item/10"]; got.ID != taskWatch.ID || !got.Since.Equal(taskWatch.Since) {
		t.Errorf("item/10 row = %+v, want same row as watch with since %v", got, taskWatch.Since)
	}
	if got := byKey["item/11"]; got.ID != unitWatch.ID || !got.Since.Equal(unitWatch.Since) {
		t.Errorf("item/11 row = %+v, want same row as watch with since %v", got, unitWatch.Since)
	}
	if got := byKey["item/12"]; !reflect.DeepEqual(got, workCopy) {
		t.Errorf("work item row changed: %+v, want %+v", got, workCopy)
	}
	if got := byKey["item/20"]; !reflect.DeepEqual(got, otherTaskCopy) {
		t.Errorf("other task row changed: %+v, want %+v", got, otherTaskCopy)
	}
	if got := byKey["issue/9"]; !reflect.DeepEqual(got, noItemCopy) {
		t.Errorf("no-item row changed: %+v, want %+v", got, noItemCopy)
	}
	if pos, present := checkFlowPosition(t, f.db, 1); present && pos.Seq != 0 {
		t.Errorf("flow position after immediate check = %d, want unchanged 0", pos.Seq)
	}
	notices := loadStandInNotices(t, f.db)
	if len(notices) != 2 {
		t.Errorf("notices = %d, want 2: %+v", len(notices), notices)
	}
	stopRunner(t, f.svc)
}

// TestImmediateSnapshotNotBeforeAndRefreshError checks an immediate check judges only sources read after the five-second wait and still runs after Refresh errors.
func TestImmediateSnapshotNotBeforeAndRefreshError(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		readAt     time.Time
		refreshErr error
		wantRaised bool
	}{
		{
			name:       "old snapshot dropped",
			readAt:     checkBase.Add(4 * time.Second),
			wantRaised: false,
		},
		{
			name:       "new snapshot kept",
			readAt:     checkBase.Add(6 * time.Second),
			wantRaised: true,
		},
		{
			name:       "refresh error drops old snapshot",
			readAt:     checkBase.Add(4 * time.Second),
			refreshErr: errors.New("refresh failed"),
			wantRaised: false,
		},
		{
			name:       "refresh error keeps new snapshot",
			readAt:     checkBase.Add(6 * time.Second),
			refreshErr: errors.New("refresh failed"),
			wantRaised: true,
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newRunnerFixture(t, checkBase, time.Hour, time.Hour, "")
			f.addProject(1, "example/app")
			f.led.putOwners(1, 101)
			f.led.putItem(immediateTaskItem(10, 1, 5, 101, 0))
			f.led.putItem(immediateUnitItem(11, 10, 1, 6, 101, 102))

			startRunner(t, f.svc)
			waitRunnerIdle(t, f.svc)

			readAt := tc.readAt
			refreshErr := tc.refreshErr
			f.ext.putRefresh(func(ctx context.Context, id external.ProjectID) error {
				if id != 1 {
					t.Errorf("Refresh project = %d, want 1", id)
				}
				f.ext.putFacts(1, external.Facts{
					Issues: []external.Issue{
						{Number: 5, Title: "task issue", Open: true},
						{Number: 6, Title: "unit issue", Open: true},
					},
					ReadAt: checkReadAt(readAt),
				})
				return refreshErr
			})

			immediateTrigger(t, f, runnerChange(t, 1, 1, 10, ledger.EventCompleted, checkBase))

			if got := fakeExternalMethodCalls(f.ext, "Refresh"); got != 1 {
				t.Fatalf("Refresh calls = %d, want 1", got)
			}
			if got := fakeExternalMethodCalls(f.ext, "Facts"); got < 3 {
				t.Fatalf("Facts calls = %d, want initial check plus immediate check", got)
			}
			rows := loadCheckAnomalies(t, f.db)
			if !tc.wantRaised {
				if len(rows) != 0 {
					t.Fatalf("anomalies = %+v, want none", rows)
				}
				stopRunner(t, f.svc)
				return
			}
			if len(rows) != 2 {
				t.Fatalf("anomalies = %d, want 2: %+v", len(rows), rows)
			}
			wantKeys := map[string]bool{"item/10": true, "item/11": true}
			raisedAt := checkBase.Add(immediateWait)
			for _, row := range rows {
				if !wantKeys[row.Key] || row.Kind != KindIssueLeftOpen {
					t.Errorf("row = %+v, want issue-left-open for task or unit", row)
				}
				if row.RaisedAt == nil || !row.RaisedAt.Equal(raisedAt) {
					t.Errorf("%s raised_at = %v, want %v", row.Key, row.RaisedAt, raisedAt)
				}
			}
			stopRunner(t, f.svc)
		})
	}
}

// TestImmediateRefreshStuckScheduledContinuesAndTimesOut checks a stuck immediate Refresh does not block other projects' scheduled checks and times out after one minute.
func TestImmediateRefreshStuckScheduledContinuesAndTimesOut(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Minute, time.Minute, "")
	f.addProject(1, "example/app")
	f.addProject(2, "example/b")
	f.led.putOwners(1, 101)
	f.led.putOwners(2, 201)
	f.led.putItem(immediateTaskItem(10, 1, 0, 101, 0))

	startRunner(t, f.svc)
	waitRunnerIdle(t, f.svc)

	f.ext.putFacts(2, external.Facts{
		Issues: []external.Issue{{Number: 99, Title: "later issue", Open: true}},
		ReadAt: checkReadAt(checkBase.Add(time.Minute)),
	})
	entered := make(chan struct{})
	canceled := make(chan time.Time, 1)
	var enterOnce sync.Once
	f.ext.putRefresh(func(ctx context.Context, id external.ProjectID) error {
		if id != 1 {
			return nil
		}
		enterOnce.Do(func() { close(entered) })
		<-ctx.Done()
		canceled <- f.clk.Now()
		return ctx.Err()
	})

	f.led.putChanges(runnerChange(t, 1, 1, 10, ledger.EventCompleted, checkBase))
	f.led.signalChanges()
	waitForRunner(t, "five-second wait registration", func() bool {
		return f.clk.hasWaiterAt(checkBase.Add(immediateWait))
	})
	f.clk.Advance(immediateWait)
	waitChannel(t, "stuck Refresh call", entered)

	if f.svc.Idle() {
		t.Fatal("Idle = true while Refresh is running")
	}
	f.clk.Advance(55 * time.Second)
	waitForRunner(t, "scheduled check while Refresh is stuck", func() bool {
		return fakeExternalMethodCalls(f.ext, "List") >= 2
	})
	waitForRunner(t, "project 2 scheduled anomaly", func() bool {
		var rows []anomalyRow
		if err := f.db.Order("id").Find(&rows).Error; err != nil {
			return false
		}
		for _, row := range rows {
			if row.ProjectID == 2 && row.Kind == KindIssueUnrecorded && row.Key == "issue/99" {
				return true
			}
		}
		return false
	})
	if got := fakeExternalMethodCalls(f.ext, "Refresh"); got != 1 {
		t.Fatalf("Refresh calls while stuck = %d, want 1", got)
	}
	select {
	case at := <-canceled:
		t.Fatalf("Refresh canceled early at %v", at)
	default:
	}
	if gaps := runnerGaps(t, f.db); len(gaps) != 0 {
		t.Fatalf("service gaps while Refresh stuck = %+v, want none", gaps)
	}
	alive, ok := runnerAlive(t, f.db)
	if !ok || alive.At == nil || !alive.At.Equal(checkBase.Add(time.Minute)) {
		t.Fatalf("alive while Refresh stuck = %+v (present=%v), want %v", alive, ok, checkBase.Add(time.Minute))
	}

	f.clk.Advance(5 * time.Second)
	var canceledAt time.Time
	select {
	case canceledAt = <-canceled:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for Refresh cancellation")
	}
	wantCancel := checkBase.Add(time.Minute + 5*time.Second)
	if !canceledAt.Equal(wantCancel) {
		t.Fatalf("Refresh canceled at %v, want %v", canceledAt, wantCancel)
	}
	waitRunnerIdle(t, f.svc)

	if got := fakeExternalMethodCalls(f.ext, "Refresh"); got != 1 {
		t.Fatalf("Refresh calls after timeout = %d, want 1", got)
	}
	if got := fakeExternalMethodCalls(f.ext, "List"); got != 2 {
		t.Fatalf("List calls after timeout = %d, want 2", got)
	}
	if gaps := runnerGaps(t, f.db); len(gaps) != 0 {
		t.Fatalf("service gaps after timeout = %+v, want none", gaps)
	}
	alive, ok = runnerAlive(t, f.db)
	if !ok || alive.At == nil || !alive.At.Equal(wantCancel) {
		t.Fatalf("alive after timeout = %+v (present=%v), want %v", alive, ok, wantCancel)
	}
	rows := loadCheckAnomalies(t, f.db)
	foundProject2 := false
	for _, row := range rows {
		if row.ProjectID == 2 && row.Key == "issue/99" {
			foundProject2 = true
		}
	}
	if !foundProject2 {
		t.Fatalf("project 2 anomaly disappeared: %+v", rows)
	}
	stopRunner(t, f.svc)
}

// TestImmediateRestartedTaskSkipsCheck checks a task restarted during the five-second wait causes the immediate check to skip judging.
func TestImmediateRestartedTaskSkipsCheck(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Hour, time.Hour, "")
	f.addProject(1, "example/app")
	f.led.putOwners(1, 101)
	f.led.putItem(immediateTaskItem(10, 1, 5, 101, 0))

	startRunner(t, f.svc)
	waitRunnerIdle(t, f.svc)

	f.ext.putFacts(1, external.Facts{
		Issues: []external.Issue{{Number: 5, Title: "task issue", Open: false}},
		ReadAt: checkReadAt(checkBase.Add(6 * time.Second)),
	})
	factsBefore := fakeExternalMethodCalls(f.ext, "Facts")

	f.led.putChanges(runnerChange(t, 1, 1, 10, ledger.EventCompleted, checkBase))
	f.led.signalChanges()
	waitForRunner(t, "five-second wait registration", func() bool {
		return f.clk.hasWaiterAt(checkBase.Add(immediateWait))
	})
	f.clk.Advance(4 * time.Second)
	restarted := immediateTaskItem(10, 1, 5, 101, 0)
	restarted.Status = ledger.EventReopened
	restarted.Ended = false
	restarted.EndedAt = time.Time{}
	f.led.putItem(restarted)
	f.clk.Advance(time.Second)
	waitRunnerIdle(t, f.svc)

	if got := fakeExternalMethodCalls(f.ext, "Refresh"); got != 1 {
		t.Fatalf("Refresh calls = %d, want 1", got)
	}
	if got := fakeExternalMethodCalls(f.ext, "Facts"); got != factsBefore {
		t.Fatalf("Facts calls = %d, want unchanged %d", got, factsBefore)
	}
	if rows := loadCheckAnomalies(t, f.db); len(rows) != 0 {
		t.Fatalf("anomalies = %+v, want none", rows)
	}
	if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
		t.Fatalf("notices = %+v, want none", notices)
	}
	alive, ok := runnerAlive(t, f.db)
	if !ok || alive.At == nil || !alive.At.Equal(checkBase.Add(immediateWait)) {
		t.Fatalf("alive after skipped check = %+v (present=%v), want %v",
			alive, ok, checkBase.Add(immediateWait))
	}
	stopRunner(t, f.svc)
}

// TestImmediatePreStartCompletionIgnored checks completions recorded before Start do not schedule immediate checks.
func TestImmediatePreStartCompletionIgnored(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Hour, time.Hour, "")
	f.addProject(1, "example/app")
	f.led.putOwners(1, 101)
	f.led.putItem(immediateTaskItem(10, 1, 5, 101, 0))
	f.led.putChanges(runnerChange(t, 1, 1, 10, ledger.EventCompleted, checkBase.Add(-time.Minute)))

	startRunner(t, f.svc)
	waitRunnerIdle(t, f.svc)

	if got := fakeExternalMethodCalls(f.ext, "Refresh"); got != 0 {
		t.Fatalf("Refresh calls for a pre-start completion = %d, want 0", got)
	}
	if f.clk.hasWaiterAt(checkBase.Add(immediateWait)) {
		t.Fatal("five-second waiter registered for a pre-start completion")
	}
	baseline := immediateLedgerMethodCalls(f.led, "Changes")
	f.clk.Advance(time.Minute)
	waitForRunner(t, "polling change read", func() bool {
		return immediateLedgerMethodCalls(f.led, "Changes") > baseline
	})
	waitRunnerIdle(t, f.svc)

	if got := fakeExternalMethodCalls(f.ext, "Refresh"); got != 0 {
		t.Fatalf("Refresh calls after polling = %d, want 0", got)
	}
	if f.clk.hasWaiterAt(checkBase.Add(time.Minute + immediateWait)) {
		t.Fatal("five-second waiter registered after polling a pre-start completion")
	}
	if rows := loadCheckAnomalies(t, f.db); len(rows) != 0 {
		t.Fatalf("anomalies = %+v, want none", rows)
	}
	stopRunner(t, f.svc)
}

// TestImmediatePollsChangesWithoutSignal checks the immediate watcher picks up completions at its minute poll without a subscription signal.
func TestImmediatePollsChangesWithoutSignal(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Hour, time.Hour, "")
	f.addProject(1, "example/app")
	f.led.putOwners(1, 101)
	f.led.putItem(immediateTaskItem(10, 1, 5, 101, 0))

	startRunner(t, f.svc)
	waitRunnerIdle(t, f.svc)

	f.ext.putFacts(1, external.Facts{
		Issues: []external.Issue{{Number: 5, Title: "task issue", Open: true}},
		ReadAt: checkReadAt(checkBase.Add(time.Minute + 6*time.Second)),
	})
	f.led.putChanges(runnerChange(t, 1, 1, 10, ledger.EventCompleted, checkBase))
	if f.svc.Idle() {
		t.Fatal("Idle = true before the immediate change was read")
	}

	f.clk.Advance(time.Minute)
	waitForRunner(t, "polled five-second wait", func() bool {
		return f.clk.hasWaiterAt(checkBase.Add(time.Minute + immediateWait))
	})
	if !f.svc.Idle() {
		t.Fatal("Idle = false while an immediate check waits out its five seconds")
	}
	f.clk.Advance(immediateWait)
	waitRunnerIdle(t, f.svc)

	if got := fakeExternalMethodCalls(f.ext, "Refresh"); got != 1 {
		t.Fatalf("Refresh calls = %d, want 1", got)
	}
	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 1 || rows[0].Kind != KindIssueLeftOpen || rows[0].ItemID == nil || *rows[0].ItemID != 10 {
		t.Fatalf("anomalies = %+v, want one issue-left-open for task 10", rows)
	}
	raisedAt := checkBase.Add(time.Minute + immediateWait)
	if rows[0].RaisedAt == nil || !rows[0].RaisedAt.Equal(raisedAt) {
		t.Fatalf("raised_at = %v, want %v", rows[0].RaisedAt, raisedAt)
	}
	stopRunner(t, f.svc)
}

// TestImmediateSelectsOnlyTaskCompletedEvents checks only event changes marking a task completed schedule immediate checks, including backfilled ones.
func TestImmediateSelectsOnlyTaskCompletedEvents(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Hour, time.Hour, "")
	f.addProject(1, "example/app")
	f.led.putOwners(1, 101)
	f.led.putItem(immediateTaskItem(10, 1, 5, 101, 0))
	f.led.putItem(immediateUnitItem(11, 10, 1, 6, 101, 102))
	f.led.putItem(immediateTaskItem(20, 1, 8, 101, 0))
	f.led.putItem(immediateUnitItem(30, 0, 1, 9, 101, 0))
	work := ledger.Item{
		ID: 40, Project: 1, Kind: ledger.KindWorkItem, Title: "work",
		Issue: 10, Owner: 101, Status: ledger.EventCompleted, Ended: true, EndedAt: checkBase,
	}
	f.led.putItem(work)
	f.led.putItem(immediateTaskItem(50, 1, 11, 101, 0))

	startRunner(t, f.svc)
	waitRunnerIdle(t, f.svc)

	f.ext.putFacts(1, immediateRaisingFacts(5, 6, 8, 9, 10, 11))
	encode := func(data ledger.EventData) []byte {
		raw, err := json.Marshal(data)
		if err != nil {
			t.Fatalf("encode event data: %v", err)
		}
		return raw
	}
	completed := encode(ledger.EventData{Event: ledger.EventCompleted})
	f.led.putChanges(
		immediateEventChange(t, 1, 1, 10, ledger.ChangeEvent,
			encode(ledger.EventData{Event: ledger.EventCompleted, Backfilled: true})),
		immediateEventChange(t, 2, 1, 20, ledger.ChangeItemUpdated, completed),
		immediateEventChange(t, 3, 1, 20, ledger.ChangeEvent, encode(ledger.EventData{Event: ledger.EventStarted})),
		immediateEventChange(t, 4, 1, 30, ledger.ChangeEvent, completed),
		immediateEventChange(t, 5, 1, 40, ledger.ChangeEvent, completed),
		immediateEventChange(t, 6, 1, 20, ledger.ChangeEventDeleted, completed),
		immediateEventChange(t, 7, 1, 50, ledger.ChangeEvent, []byte("{")),
	)
	f.led.signalChanges()
	waitForRunner(t, "five-second wait registration", func() bool {
		return f.clk.hasWaiterAt(checkBase.Add(immediateWait))
	})
	f.clk.Advance(immediateWait)
	waitRunnerIdle(t, f.svc)

	if got := fakeExternalMethodCalls(f.ext, "Refresh"); got != 1 {
		t.Fatalf("Refresh calls = %d, want 1", got)
	}
	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 2 {
		t.Fatalf("anomalies = %d, want 2: %+v", len(rows), rows)
	}
	for _, row := range rows {
		if row.Kind != KindIssueLeftOpen || row.RaisedAt == nil {
			t.Errorf("row = %+v, want raised issue-left-open", row)
		}
		if row.ItemID == nil || (*row.ItemID != 10 && *row.ItemID != 11) {
			t.Errorf("row item = %v, want task 10 or unit 11", row.ItemID)
		}
	}
	stopRunner(t, f.svc)
}

// TestImmediateTasksDoNotWaitForEachOther checks an immediate task blocked in Refresh does not stop another project's immediate check.
func TestImmediateTasksDoNotWaitForEachOther(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Hour, time.Hour, "")
	f.addProject(1, "example/a")
	f.addProject(2, "example/b")
	f.led.putOwners(1, 101)
	f.led.putOwners(2, 201)
	f.led.putItem(immediateTaskItem(10, 1, 5, 101, 0))
	f.led.putItem(immediateTaskItem(20, 2, 6, 201, 0))

	startRunner(t, f.svc)
	waitRunnerIdle(t, f.svc)

	boundary := checkBase.Add(immediateWait)
	f.ext.putFacts(1, external.Facts{
		Issues: []external.Issue{{Number: 5, Title: "task issue", Open: true}},
		ReadAt: checkReadAt(boundary),
	})
	f.ext.putFacts(2, external.Facts{
		Issues: []external.Issue{{Number: 6, Title: "task issue", Open: true}},
		ReadAt: checkReadAt(boundary),
	})
	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce, releaseOnce sync.Once
	releaseNow := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseNow()
	f.ext.putRefresh(func(ctx context.Context, id external.ProjectID) error {
		if id != 1 {
			return nil
		}
		enterOnce.Do(func() { close(entered) })
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})

	f.led.putChanges(
		runnerChange(t, 1, 1, 10, ledger.EventCompleted, checkBase),
		runnerChange(t, 2, 2, 20, ledger.EventCompleted, checkBase),
	)
	f.led.signalChanges()
	waitForRunner(t, "five-second wait registration", func() bool {
		return f.clk.hasWaiterAt(boundary)
	})
	f.clk.Advance(immediateWait)
	waitChannel(t, "project 1 Refresh call", entered)
	waitForRunner(t, "project 2 immediate check", func() bool {
		var rows []anomalyRow
		if err := f.db.Order("id").Find(&rows).Error; err != nil {
			return false
		}
		for _, row := range rows {
			if row.ProjectID == 2 && row.ItemID != nil && *row.ItemID == 20 && row.RaisedAt != nil {
				return true
			}
		}
		return false
	})
	if got := fakeExternalMethodCalls(f.ext, "Refresh"); got != 2 {
		t.Fatalf("Refresh calls while one is blocked = %d, want 2", got)
	}
	for _, row := range loadCheckAnomalies(t, f.db) {
		if row.ProjectID == 1 {
			t.Fatalf("project 1 anomaly appeared while its Refresh is blocked: %+v", row)
		}
	}
	if f.svc.Idle() {
		t.Fatal("Idle = true while one immediate Refresh is blocked")
	}

	releaseNow()
	waitRunnerIdle(t, f.svc)
	foundProject1 := false
	for _, row := range loadCheckAnomalies(t, f.db) {
		if row.ProjectID == 1 && row.ItemID != nil && *row.ItemID == 10 && row.RaisedAt != nil {
			foundProject1 = true
		}
	}
	if !foundProject1 {
		t.Fatal("project 1 anomaly missing after its Refresh returned")
	}
	stopRunner(t, f.svc)
}

// TestImmediateCheckFailureDoesNotRetry checks a failed immediate check is logged once and not retried.
func TestImmediateCheckFailureDoesNotRetry(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Hour, time.Hour, "")
	f.addProject(1, "example/app")
	f.led.putOwners(1, 101)
	f.led.putItem(immediateTaskItem(10, 1, 5, 101, 0))

	startRunner(t, f.svc)
	waitRunnerIdle(t, f.svc)

	f.ext.putFacts(1, immediateRaisingFacts(5))
	factsBefore := fakeExternalMethodCalls(f.ext, "Facts")
	f.ext.failOn("Facts", errors.New("facts unavailable"))

	immediateTrigger(t, f, runnerChange(t, 1, 1, 10, ledger.EventCompleted, checkBase))

	if got := fakeExternalMethodCalls(f.ext, "Refresh"); got != 1 {
		t.Fatalf("Refresh calls = %d, want 1", got)
	}
	if got := fakeExternalMethodCalls(f.ext, "Facts"); got != factsBefore+1 {
		t.Fatalf("Facts calls = %d, want %d", got, factsBefore+1)
	}
	if rows := loadCheckAnomalies(t, f.db); len(rows) != 0 {
		t.Fatalf("anomalies = %+v, want none", rows)
	}
	alive, ok := runnerAlive(t, f.db)
	if !ok || alive.At == nil || !alive.At.Equal(checkBase.Add(immediateWait)) {
		t.Fatalf("alive after failed check = %+v (present=%v), want %v",
			alive, ok, checkBase.Add(immediateWait))
	}
	if !f.svc.Idle() {
		t.Fatal("Idle = false after a failed immediate check")
	}
	f.clk.Advance(time.Minute)
	waitRunnerIdle(t, f.svc)
	if got := fakeExternalMethodCalls(f.ext, "Refresh"); got != 1 {
		t.Fatalf("Refresh calls after waiting = %d, want 1 (no retry)", got)
	}
	stopRunner(t, f.svc)
}

// TestImmediateWaitClockRollback checks a clock rollback during the five-second wait does not stretch the registered wait so Refresh runs immediately.
func TestImmediateWaitClockRollback(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Hour, time.Hour, "")
	f.addProject(1, "example/app")
	f.led.putOwners(1, 101)
	started := ledger.Item{
		ID: 10, Project: 1, Kind: ledger.KindTask, Title: "task ten",
		Issue: 5, Status: ledger.EventStarted, Owner: 101,
	}
	f.led.putItem(started)
	f.ext.putFacts(1, external.Facts{
		Issues: []external.Issue{{Number: 5, Title: "task issue", Open: true}},
		ReadAt: checkReadAt(checkBase),
	})
	startRunner(t, f.svc)
	waitRunnerIdle(t, f.svc)

	completed := started
	completed.Status = ledger.EventCompleted
	completed.Ended = true
	completed.EndedAt = checkBase
	f.led.putItem(completed)
	future := checkBase.Add(24 * time.Hour)
	f.clk.Set(future)
	f.led.putChanges(runnerChange(t, 1, 1, 10, ledger.EventCompleted, checkBase))
	f.led.signalChanges()
	waitDeadline := future.Add(immediateWait)
	waitForRunner(t, "five-second wait registration", func() bool {
		return f.clk.hasWaiterAt(waitDeadline)
	})
	f.clk.Set(future.Add(-24 * time.Hour))
	if !f.clk.Fire(waitDeadline) {
		t.Fatal("could not fire the registered five-second wait")
	}
	waitForRunner(t, "Refresh after rollback", func() bool {
		return fakeExternalMethodCalls(f.ext, "Refresh") == 1
	})
	waitRunnerIdle(t, f.svc)
	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 1 || rows[0].Kind != KindIssueLeftOpen || rows[0].ItemID == nil || *rows[0].ItemID != 10 || rows[0].RaisedAt == nil {
		t.Fatalf("anomalies after rollback = %+v, want raised issue-left-open for task 10", rows)
	}
	stopRunner(t, f.svc)
}

// TestImmediateRefreshTimeoutClockRollback checks a clock rollback during the Refresh timeout still cancels the Refresh context when the registered timer fires.
func TestImmediateRefreshTimeoutClockRollback(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Hour, time.Hour, "")
	f.addProject(1, "example/app")
	f.led.putOwners(1, 101)
	f.led.putItem(ledger.Item{
		ID: 10, Project: 1, Kind: ledger.KindTask, Title: "task ten",
		Status: ledger.EventStarted, Owner: 101,
	})
	f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(checkBase)})
	startRunner(t, f.svc)
	waitRunnerIdle(t, f.svc)

	completed := immediateTaskItem(10, 1, 0, 101, 0)
	completed.Status = ledger.EventCompleted
	completed.Ended = true
	completed.EndedAt = checkBase
	f.led.putItem(completed)
	entered := make(chan struct{})
	canceled := make(chan struct{})
	var enterOnce, cancelOnce sync.Once
	f.ext.putRefresh(func(ctx context.Context, id external.ProjectID) error {
		if id != 1 {
			return nil
		}
		enterOnce.Do(func() { close(entered) })
		<-ctx.Done()
		cancelOnce.Do(func() { close(canceled) })
		return ctx.Err()
	})
	f.led.putChanges(runnerChange(t, 1, 1, 10, ledger.EventCompleted, checkBase))
	f.led.signalChanges()
	waitForRunner(t, "five-second wait registration", func() bool {
		return f.clk.hasWaiterAt(checkBase.Add(immediateWait))
	})
	f.clk.Advance(immediateWait)
	waitChannel(t, "stuck Refresh call", entered)
	deadline := checkBase.Add(immediateWait + immediateRefreshTimeout)
	waitForRunner(t, "one-minute timeout registration", func() bool {
		return f.clk.hasWaiterAtFrom(deadline, "waitForClockDeadline")
	})
	rollback := checkBase.Add(immediateWait).Add(-24 * time.Hour)
	f.clk.Set(rollback)
	if !f.clk.Fire(deadline) {
		t.Fatal("could not fire the registered Refresh timeout")
	}
	select {
	case <-canceled:
	case <-time.After(10 * time.Second):
		t.Fatal("Refresh context was not canceled after the clock rollback")
	}
	waitRunnerIdle(t, f.svc)
	stopRunner(t, f.svc)
}

// TestImmediateWaitingRecompletionResetsWait checks another completion during the five-second wait restarts the full five-second wait.
func TestImmediateWaitingRecompletionResetsWait(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Hour, time.Hour, "")
	f.addProject(1, "example/app")
	f.led.putOwners(1, 101)
	started := ledger.Item{
		ID: 10, Project: 1, Kind: ledger.KindTask, Title: "task ten",
		Issue: 5, Status: ledger.EventStarted, Owner: 101,
	}
	f.led.putItem(started)
	f.ext.putFacts(1, external.Facts{
		Issues: []external.Issue{{Number: 5, Title: "task issue", Open: true}},
		ReadAt: checkReadAt(checkBase.Add(10 * time.Second)),
	})
	startRunner(t, f.svc)
	waitRunnerIdle(t, f.svc)

	completed := started
	completed.Status = ledger.EventCompleted
	completed.Ended = true
	completed.EndedAt = checkBase
	f.led.putItem(completed)
	first := runnerChange(t, 1, 1, 10, ledger.EventCompleted, checkBase)
	f.led.putChanges(first)
	f.led.signalChanges()
	waitForRunner(t, "first five-second wait registration", func() bool {
		return f.clk.hasWaiterAt(checkBase.Add(immediateWait))
	})

	f.clk.Advance(4 * time.Second)
	second := runnerChange(t, 2, 1, 10, ledger.EventCompleted, checkBase.Add(4*time.Second))
	f.led.putChanges(first, second)
	f.led.signalChanges()
	secondDeadline := checkBase.Add(4*time.Second + immediateWait)
	waitForRunner(t, "rescheduled five-second wait", func() bool {
		return f.clk.hasWaiterAt(secondDeadline)
	})
	f.clk.Advance(time.Second)
	<-time.After(200 * time.Millisecond)
	if got := fakeExternalMethodCalls(f.ext, "Refresh"); got != 0 {
		t.Fatalf("Refresh calls at the old deadline = %d, want 0", got)
	}
	f.clk.Advance(4 * time.Second)
	waitForRunner(t, "Refresh at the rescheduled deadline", func() bool {
		return fakeExternalMethodCalls(f.ext, "Refresh") == 1
	})
	waitRunnerIdle(t, f.svc)
	if got := fakeExternalMethodCalls(f.ext, "Refresh"); got != 1 {
		t.Fatalf("Refresh calls after the second completion = %d, want 1", got)
	}
	stopRunner(t, f.svc)
}

// TestImmediateRefreshRecompletionReruns checks a completion during Refresh schedules a second Refresh five seconds after the first check ends.
func TestImmediateRefreshRecompletionReruns(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Hour, time.Hour, "")
	f.addProject(1, "example/app")
	f.led.putOwners(1, 101)
	started := ledger.Item{
		ID: 10, Project: 1, Kind: ledger.KindTask, Title: "task ten",
		Issue: 5, Status: ledger.EventStarted, Owner: 101,
	}
	f.led.putItem(started)
	f.ext.putFacts(1, external.Facts{
		Issues: []external.Issue{{Number: 5, Title: "task issue", Open: true}},
		ReadAt: checkReadAt(checkBase.Add(time.Hour)),
	})
	startRunner(t, f.svc)
	waitRunnerIdle(t, f.svc)

	completed := started
	completed.Status = ledger.EventCompleted
	completed.Ended = true
	completed.EndedAt = checkBase
	f.led.putItem(completed)
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseNow := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseNow()
	var enterOnce sync.Once
	var callsMu sync.Mutex
	var callTimes []time.Time
	f.ext.putRefresh(func(ctx context.Context, id external.ProjectID) error {
		if id != 1 {
			return nil
		}
		callsMu.Lock()
		callTimes = append(callTimes, f.clk.Now())
		firstCall := len(callTimes) == 1
		callsMu.Unlock()
		if !firstCall {
			return nil
		}
		enterOnce.Do(func() { close(entered) })
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	first := runnerChange(t, 1, 1, 10, ledger.EventCompleted, checkBase)
	f.led.putChanges(first)
	f.led.signalChanges()
	waitForRunner(t, "five-second wait registration", func() bool {
		return f.clk.hasWaiterAt(checkBase.Add(immediateWait))
	})
	f.clk.Advance(immediateWait)
	waitChannel(t, "first Refresh call", entered)

	second := runnerChange(t, 2, 1, 10, ledger.EventCompleted, checkBase.Add(5*time.Second))
	f.led.putChanges(first, second)
	f.led.signalChanges()
	waitForRunner(t, "again flag while Refresh is blocked", func() bool {
		f.svc.immMu.Lock()
		defer f.svc.immMu.Unlock()
		task := f.svc.immTasks[10]
		return task != nil && task.again
	})
	releaseNow()
	waitForRunner(t, "second five-second wait registration", func() bool {
		return f.clk.hasWaiterAt(checkBase.Add(10 * time.Second))
	})
	f.clk.Advance(5 * time.Second)
	waitForRunner(t, "second Refresh call", func() bool {
		return fakeExternalMethodCalls(f.ext, "Refresh") == 2
	})
	waitRunnerIdle(t, f.svc)
	callsMu.Lock()
	times := append([]time.Time(nil), callTimes...)
	callsMu.Unlock()
	if len(times) != 2 {
		t.Fatalf("Refresh call count = %d, want 2", len(times))
	}
	if got := times[1].Sub(times[0]); got != immediateWait {
		t.Errorf("gap between Refresh calls = %v, want %v", got, immediateWait)
	}
	stopRunner(t, f.svc)
}

// TestImmediateRestartDuringReachSkipsCheck checks a task restarted while NotReachable is running causes the immediate check to return without anomalies.
func TestImmediateRestartDuringReachSkipsCheck(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Hour, time.Hour, "")
	f.addProject(1, "example/app")
	f.led.putOwners(1, 101)
	runnerPutSubmittedUnit(f, 1, 11, 101, "feature/a", "base-a")
	started := ledger.Item{
		ID: 10, Project: 1, Kind: ledger.KindTask, Title: "task ten",
		Issue: 5, Status: ledger.EventStarted, Owner: 101,
	}
	f.led.putItem(started)
	f.ext.putFacts(1, external.Facts{
		Issues:     []external.Issue{{Number: 5, Title: "task issue", Open: true}},
		Branches:   []external.Branch{checkBranchPlace("feature/a", "tip-a", checkBase.Add(-5*time.Minute))},
		TargetHead: "target-a",
		ReadAt:     checkReadAt(checkBase.Add(6 * time.Second)),
	})
	var armed atomic.Bool
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseNow := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseNow()
	var once sync.Once
	f.ext.putNotReachable(func(ctx context.Context, _ external.ProjectID, _ string, _ []string) ([]string, error) {
		if !armed.Load() {
			return nil, nil
		}
		once.Do(func() {
			restarted := started
			restarted.Status = ledger.EventReopened
			f.led.putItem(restarted)
			close(entered)
		})
		select {
		case <-release:
			return nil, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	startRunner(t, f.svc)
	waitRunnerIdle(t, f.svc)

	completed := started
	completed.Status = ledger.EventCompleted
	completed.Ended = true
	completed.EndedAt = checkBase
	f.led.putItem(completed)
	armed.Store(true)
	f.led.putChanges(runnerChange(t, 1, 1, 10, ledger.EventCompleted, checkBase))
	f.led.signalChanges()
	waitForRunner(t, "five-second wait registration", func() bool {
		return f.clk.hasWaiterAt(checkBase.Add(immediateWait))
	})
	f.clk.Advance(immediateWait)
	waitChannel(t, "immediate NotReachable call", entered)
	releaseNow()
	waitRunnerIdle(t, f.svc)
	if rows := loadCheckAnomalies(t, f.db); len(rows) != 0 {
		t.Fatalf("anomalies after task restarted = %+v, want none", rows)
	}
	if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
		t.Fatalf("notices after task restarted = %+v, want none", notices)
	}
	if got := fakeExternalMethodCalls(f.ext, "Refresh"); got != 1 {
		t.Fatalf("Refresh calls = %d, want 1", got)
	}
	stopRunner(t, f.svc)
}

// TestImmediatePanicRecovered checks a panic during an immediate check is logged with a stack, Idle becomes true and the next scheduled check still runs.
func TestImmediatePanicRecovered(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Minute, time.Hour, "")
	buf, logger := newTestLogger()
	f.svc.logger = logger
	f.addProject(1, "example/app")
	f.led.putOwners(1, 101)
	started := ledger.Item{
		ID: 10, Project: 1, Kind: ledger.KindTask, Title: "task ten",
		Issue: 5, Status: ledger.EventStarted, Owner: 101,
	}
	f.led.putItem(started)
	facts := external.Facts{
		Issues: []external.Issue{{Number: 5, Title: "task issue", Open: true}},
		ReadAt: checkReadAt(checkBase),
	}
	var armed atomic.Bool
	f.ext.putFactsFn(func(_ *gorm.DB, _ external.ProjectID) (external.Facts, error) {
		if armed.Load() {
			panic("facts boom")
		}
		return facts, nil
	})
	startRunner(t, f.svc)
	waitRunnerIdle(t, f.svc)
	buf.Reset()

	completed := started
	completed.Status = ledger.EventCompleted
	completed.Ended = true
	completed.EndedAt = checkBase
	f.led.putItem(completed)
	armed.Store(true)
	f.led.putChanges(runnerChange(t, 1, 1, 10, ledger.EventCompleted, checkBase))
	f.led.signalChanges()
	waitForRunner(t, "five-second wait registration", func() bool {
		return f.clk.hasWaiterAt(checkBase.Add(immediateWait))
	})
	f.clk.Advance(immediateWait)
	waitForRunner(t, "immediate panic log", func() bool {
		text := buf.String()
		return strings.Contains(text, "immediate check panicked") && strings.Contains(text, "facts boom")
	})
	waitRunnerIdle(t, f.svc)
	logText := buf.String()
	if !strings.Contains(logText, "project=1") || !strings.Contains(logText, "item=10") ||
		!strings.Contains(logText, "panic=") || !strings.Contains(logText, "goroutine") {
		t.Errorf("log = %q, want project, item, panic value and stack", logText)
	}
	if !f.svc.Idle() {
		t.Fatal("Idle = false after an immediate check panic")
	}

	armed.Store(false)
	listsBefore := fakeExternalMethodCalls(f.ext, "List")
	f.clk.Advance(55 * time.Second)
	waitRunnerIdle(t, f.svc)
	if got := fakeExternalMethodCalls(f.ext, "List"); got <= listsBefore {
		t.Fatalf("List calls after the next interval = %d, want more than %d", got, listsBefore)
	}
	stopRunner(t, f.svc)
}

type panicChangesLedger struct {
	*fakeLedger
	mu      sync.Mutex
	panics  int
	changes int
}

func (l *panicChangesLedger) Changes(tx *gorm.DB, after int64, limit int) ([]ledger.Change, error) {
	l.mu.Lock()
	l.changes++
	if l.panics > 0 {
		l.panics--
		l.mu.Unlock()
		panic("changes boom")
	}
	l.mu.Unlock()
	return l.fakeLedger.Changes(tx, after, limit)
}

func (l *panicChangesLedger) changeCalls() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.changes
}

func (l *panicChangesLedger) armPanic() {
	l.mu.Lock()
	l.panics++
	l.mu.Unlock()
}

// TestImmediateWatcherPanicRecovered checks a watcher panic logs a stack and the watcher keeps reading changes.
func TestImmediateWatcherPanicRecovered(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Hour, time.Hour, "")
	wrapper := &panicChangesLedger{fakeLedger: f.led}
	f.svc.ledger = wrapper
	buf, logger := newTestLogger()
	f.svc.logger = logger
	f.addProject(1, "example/app")
	startRunner(t, f.svc)
	waitRunnerIdle(t, f.svc)
	buf.Reset()

	wrapper.armPanic()
	f.led.signalChanges()
	waitForRunner(t, "watcher panic log", func() bool {
		text := buf.String()
		return strings.Contains(text, "immediate watcher panicked") && strings.Contains(text, "changes boom")
	})
	logText := buf.String()
	if !strings.Contains(logText, "goroutine") || !strings.Contains(logText, "panic=") {
		t.Errorf("log = %q, want panic value and stack", logText)
	}
	before := wrapper.changeCalls()
	f.led.signalChanges()
	waitForRunner(t, "watcher continues reading changes", func() bool {
		return wrapper.changeCalls() > before
	})
	waitRunnerIdle(t, f.svc)
	stopRunner(t, f.svc)
}

// TestImmediatePollClockRollback checks a clock rollback during the minute poll still runs the registered poll and picks up new changes.
func TestImmediatePollClockRollback(t *testing.T) {
	t.Parallel()

	f := newRunnerFixture(t, checkBase, time.Hour, time.Hour, "")
	f.addProject(1, "example/app")
	f.led.putOwners(1, 101)
	f.led.putItem(immediateTaskItem(10, 1, 5, 101, 0))
	f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(checkBase)})
	startRunner(t, f.svc)
	waitRunnerIdle(t, f.svc)

	pollDeadline := checkBase.Add(immediatePollInterval)
	waitForRunner(t, "minute poll registration", func() bool {
		return f.clk.hasWaiterAt(pollDeadline)
	})
	f.led.putChanges(runnerChange(t, 1, 1, 10, ledger.EventCompleted, checkBase))
	rollback := checkBase.Add(-24 * time.Hour)
	f.clk.Set(rollback)
	if !f.clk.Fire(pollDeadline) {
		t.Fatal("could not fire the registered minute poll")
	}
	waitForRunner(t, "watch wait after rolled-back poll", func() bool {
		return f.clk.hasWaiterAt(rollback.Add(immediateWait))
	})
	stopRunner(t, f.svc)
}
