package reconcile

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

// TestRetiredRecipientsCurrent checks that Current lists the session now responsible for each retired
// recipient, drops a retirement without a hand-over, and leaves sessions that are not retired and those
// missing from the CurrentOf result as they are.
func TestRetiredRecipientsCurrent(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}))
	base := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	led := newFakeLedger()
	led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Owner: 2})
	led.putItem(ledger.Item{ID: 11, Project: 1, Kind: ledger.KindUnit, Owner: 12})
	led.putItem(ledger.Item{ID: 12, Project: 1, Kind: ledger.KindUnit, Owner: 9, Assignee: 3})
	led.putItem(ledger.Item{ID: 20, Project: 1, Kind: ledger.KindUnit, Owner: 5})
	led.putItem(ledger.Item{ID: 21, Project: 1, Kind: ledger.KindUnit, Owner: 9})
	led.putItem(ledger.Item{ID: 30, Project: 1, Kind: ledger.KindUnit, Owner: 5})
	led.putItem(ledger.Item{ID: 40, Project: 1, Kind: ledger.KindUnit, Owner: 2})
	led.putItem(ledger.Item{ID: 41, Project: 1, Kind: ledger.KindUnit, Owner: 12})
	led.putItem(ledger.Item{ID: 50, Project: 1, Kind: ledger.KindUnit, Owner: 5, Assignee: 6})
	led.putItem(ledger.Item{ID: 60, Project: 1, Kind: ledger.KindUnit, Owner: 7})
	led.putOwners(1, 2, 5)
	led.putEvents(20, ledger.EventRecord{ID: 200, Item: 20, Event: ledger.EventSubmitted, By: 4})
	led.putEvents(21, ledger.EventRecord{ID: 210, Item: 21, Event: ledger.EventSubmitted, By: 2})
	led.putWaits(ledger.Wait{ID: 1, Project: 1, Item: 30, Kind: ledger.WaitAnswer, StartedBy: 2, WaitedSession: 4, StartedAt: base.Add(-time.Hour)})
	sessions := newFakeSessions()
	sessions.putCurrent(2, 9)
	sessions.putCurrent(3, 9)
	sessions.putCurrent(4, 8)
	sessions.putCurrent(12, 0)
	sessions.leaveOutOfCurrent(7)
	s := newService(db, newFakeExternal(), led, sessions, Options{})

	insert := func(kind Kind, key string, item ledger.ItemID, basis string, tell ...rules.Role) anomalyRow {
		return currentInsertRow(t, db, anomalyRow{
			ProjectID: 1, Kind: kind, Key: key, ItemID: itemIDPointer(item),
			Since: base, Text: key, Tell: listTestTell(t, tell...), RaisedAt: &base,
			Basis: listTestBasis(t, basis),
		})
	}
	want := map[AnomalyID][]session.SessionID{
		insert(KindOverdue, "owner-handed-over", 10, "", rules.RoleOwner).ID:                        {9},
		insert(KindOverdue, "owner-retired", 11, "", rules.RoleOwner).ID:                            {},
		insert(KindOverdue, "assignee-handed-over", 12, "", rules.RoleOwner, rules.RoleAssignee).ID: {9},
		insert(KindContentIncorrect, "event/200", 20, "missing:reason", rules.RoleOwner).ID:         {5, 8},
		insert(KindContentIncorrect, "event/210", 21, "missing:reason", rules.RoleOwner).ID:         {9},
		insert(KindWaitOverdue, "wait/1", 30, "", rules.RoleOwner).ID:                               {5, 8, 9},
		insert(KindIssueUnrecorded, "issue/#1", 0, "", rules.RoleOwner).ID:                          {5, 9},
		insert(KindLongDependencyChain, "project", 0, "unit:40:1;unit:41:1", rules.RoleOwner).ID:    {9},
		insert(KindOverdue, "not-retired", 50, "", rules.RoleOwner, rules.RoleAssignee).ID:          {5, 6},
		insert(KindOverdue, "missing-from-current", 60, "", rules.RoleOwner).ID:                     {7},
	}

	got, err := s.Current(db, []external.ProjectID{1}, nil)
	if err != nil {
		t.Fatalf("Current: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("Current returned %d anomalies, want %d", len(got), len(want))
	}
	for _, anomaly := range got {
		if !slices.Equal(anomaly.Recipients, want[anomaly.ID]) {
			t.Errorf("recipients for %s %d = %v, want %v", anomaly.Kind, anomaly.ID, anomaly.Recipients, want[anomaly.ID])
		}
	}
	for _, tx := range sessions.currentOfTxs() {
		if tx != db {
			t.Errorf("CurrentOf tx = %p, want the caller's %p", tx, db)
		}
	}
}

// TestRetiredRecipientsCurrentError checks that a failure to read the responsible sessions is returned
// from Current.
func TestRetiredRecipientsCurrentError(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}))
	sentinel := errors.New("sessions unavailable")
	led := newFakeLedger()
	led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Owner: 2})
	sessions := newFakeSessions()
	sessions.failCurrentOf(sentinel)
	s := newService(db, newFakeExternal(), led, sessions, Options{})
	base := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	currentInsertRow(t, db, anomalyRow{
		ProjectID: 1, Kind: KindOverdue, Key: "owner", ItemID: itemIDPointer(10),
		Since: base, Text: "overdue", Tell: listTestTell(t, rules.RoleOwner), RaisedAt: &base,
	})

	got, err := s.Current(db, []external.ProjectID{1}, nil)
	if !errors.Is(err, sentinel) {
		t.Fatalf("Current error = %v, want %v", err, sentinel)
	}
	if len(got) != 0 {
		t.Errorf("Current returned %d anomalies on error, want none", len(got))
	}
}

// TestRetiredRecipientsNotice checks that a newly raised anomaly of a handed-over owner is notified to
// and recorded as raised to the successor, and that one whose owner retired without a hand-over stays
// listed without a notice.
func TestRetiredRecipientsNotice(t *testing.T) {
	t.Parallel()

	now := checkBase
	created := now.Add(-2 * time.Hour)
	setup := func(t *testing.T, owner session.SessionID) *checkFixture {
		t.Helper()
		f := rbfFixture(t, now)
		f.led.putItem(ledger.Item{
			ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "unit ten",
			Owner: owner, Status: ledger.EventCreated, StatusAt: created, StepStartedAt: created,
		})
		f.led.putEvents(10, ledger.EventRecord{
			ID: 10, Item: 10, Position: 1, At: created, Event: ledger.EventCreated, ChangesStatus: true,
		})
		return f
	}

	t.Run("handed-over owner", func(t *testing.T) {
		t.Parallel()
		f := setup(t, 2)
		f.sessions.putCurrent(2, 9)

		rbfCheck(t, f, now)

		rows := loadCheckAnomalies(t, f.db)
		if len(rows) != 2 {
			t.Fatalf("anomalies = %d, want 2: %+v", len(rows), rows)
		}
		current := rbfCurrent(t, f)
		for _, row := range rows {
			rbfAssertRaised(t, row, []session.SessionID{9}, now, current)
		}
		notices := loadStandInNotices(t, f.db)
		if len(notices) != 1 {
			t.Fatalf("notices = %d, want 1: %+v", len(notices), notices)
		}
		if got := noticeRowRecipients(t, notices[0]); !slices.Equal(got, []session.SessionID{9}) {
			t.Errorf("notice recipients = %v, want [9]", got)
		}
	})

	t.Run("retired owner without a hand-over", func(t *testing.T) {
		t.Parallel()
		f := setup(t, 12)
		f.sessions.putCurrent(12, 0)

		rbfCheck(t, f, now)

		rows := loadCheckAnomalies(t, f.db)
		if len(rows) != 2 {
			t.Fatalf("anomalies = %d, want 2: %+v", len(rows), rows)
		}
		current := rbfCurrent(t, f)
		for _, row := range rows {
			if row.RaisedAt == nil || !row.RaisedAt.Equal(now) {
				t.Errorf("%s %s raised_at = %v, want %v", row.Kind, row.Key, row.RaisedAt, now)
			}
			if row.NotifiedAt != nil || row.RaisedTo != nil {
				t.Errorf("%s %s notified_at/raised_to = %v/%v, want nil/nil", row.Kind, row.Key, row.NotifiedAt, row.RaisedTo)
			}
			anomaly, ok := current[row.ID]
			if !ok {
				t.Errorf("%s %s missing from Current", row.Kind, row.Key)
				continue
			}
			if len(anomaly.Recipients) != 0 {
				t.Errorf("%s %s Current recipients = %v, want empty", row.Kind, row.Key, anomaly.Recipients)
			}
		}
		if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
			t.Fatalf("notices = %+v, want none", notices)
		}
	})
}

// TestRetiredRecipientsList checks that reconcile.list names the successor of a handed-over owner and
// lists an anomaly whose owner retired without a hand-over with no recipients.
func TestRetiredRecipientsList(t *testing.T) {
	t.Parallel()

	f := newToolsFixture(t)
	f.setCaller(9, "engineer-2")
	f.sess.setProject(external.Project{ID: 1, Name: "example/app"})
	f.sess.setNames(map[session.SessionID]string{2: "engineer-1", 9: "engineer-2", 12: "engineer-3"})
	f.ext.putProject(external.Project{ID: 1, Name: "example/app"})
	f.led.putItem(ledger.Item{ID: 12, Project: 1, Kind: ledger.KindUnit, Title: "Handed over", Status: ledger.EventStarted, Owner: 2})
	f.led.putItem(ledger.Item{ID: 13, Project: 1, Kind: ledger.KindUnit, Title: "Retired", Status: ledger.EventStarted, Owner: 12})
	f.cur.putCurrent(2, 9)
	f.cur.putCurrent(12, 0)

	base := f.clock.Now().Add(-time.Hour)
	handed := listTestInsert(t, f.db, toolsRow(t, 1, KindIssueLeftOpen, "item/12", 12, "handed over", base, &base, rules.RoleOwner))
	retired := listTestInsert(t, f.db, toolsRow(t, 1, KindIssueLeftOpen, "item/13", 13, "retired", base.Add(time.Minute), &base, rules.RoleOwner))

	out := decodeToolsList(t, f.list(nil))
	if len(out.Anomalies) != 2 || out.Anomalies[0].ID != int64(handed.ID) || out.Anomalies[1].ID != int64(retired.ID) {
		t.Fatalf("anomalies = %+v, want %d then %d", out.Anomalies, handed.ID, retired.ID)
	}
	if got := out.Anomalies[0].Recipients; !slices.Equal(got, []string{"engineer-2"}) {
		t.Errorf("handed-over recipients = %v, want [engineer-2]", got)
	}
	if got := out.Anomalies[1].Recipients; got == nil || len(got) != 0 {
		t.Errorf("retired recipients = %#v, want empty non-nil", got)
	}
}
