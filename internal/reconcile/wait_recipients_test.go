package reconcile

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

// TestWaitRecipientsCurrent checks wait anomaly recipients add the wait
// starter and answer waited session, deduplicate, leave non-answer kinds
// without the waited session, and read waits once per project.
func TestWaitRecipientsCurrent(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}))
	led := newFakeLedger()
	led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Owner: 5, Assignee: 6})
	led.putItem(ledger.Item{ID: 20, Project: 1, Kind: ledger.KindUnit, Owner: 1, Assignee: 2})
	led.putWaits(
		ledger.Wait{ID: 1, Project: 1, Item: 10, Kind: ledger.WaitAnswer, StartedBy: 5, WaitedSession: 6, StartedAt: listBase.Add(-time.Hour)},
		ledger.Wait{ID: 2, Project: 1, Item: 20, Kind: ledger.WaitAnswer, StartedBy: 3, WaitedSession: 7, StartedAt: listBase.Add(-time.Hour)},
		ledger.Wait{ID: 3, Project: 1, Kind: ledger.WaitAnswer, StartedBy: 5, WaitedSession: 5, StartedAt: listBase.Add(-time.Hour)},
		ledger.Wait{ID: 4, Project: 1, Item: 10, Kind: ledger.WaitLoad, StartedBy: 6, WaitedSession: 9, StartedAt: listBase.Add(-time.Hour)},
		ledger.Wait{ID: 5, Project: 1, Item: 20, Kind: ledger.WaitLoad, StartedBy: 1, StartedAt: listBase.Add(-time.Hour)},
	)
	s := newService(db, newFakeExternal(), led, newFakeSessions(), Options{})

	base := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	raised := base
	insert := func(kind Kind, key string, item ledger.ItemID, tell []rules.Role) anomalyRow {
		return currentInsertRow(t, db, anomalyRow{
			ProjectID: 1, Kind: kind, Key: key, ItemID: itemIDPointer(item),
			Since: base, Text: key, Tell: listTestTell(t, tell...), RaisedAt: &raised,
			Basis: listTestBasis(t, "from:"+base.UTC().Format(time.RFC3339Nano)),
		})
	}
	row1 := insert(KindWaitOverdue, "wait/1", 10, []rules.Role{rules.RoleOwner, rules.RoleAssignee})
	row2 := insert(KindWaitOverdue, "wait/2", 20, []rules.Role{rules.RoleOwner, rules.RoleAssignee})
	row3 := insert(KindWaitOverdue, "wait/3", 0, nil)
	row4 := insert(KindWaitLoadIdle, "wait/4", 10, []rules.Role{rules.RoleOwner, rules.RoleAssignee})
	row5 := insert(KindWaitLoadIdle, "wait/5", 20, []rules.Role{rules.RoleOwner, rules.RoleAssignee})
	rowBad := insert(KindWaitOverdue, "bad-key", 10, []rules.Role{rules.RoleOwner, rules.RoleAssignee})
	rowMissing := insert(KindWaitOverdue, "wait/999", 10, []rules.Role{rules.RoleOwner})

	got, err := s.Current(db, []external.ProjectID{1}, nil)
	if err != nil {
		t.Fatalf("Current: %v", err)
	}
	byID := make(map[AnomalyID]Anomaly, len(got))
	for _, anomaly := range got {
		byID[anomaly.ID] = anomaly
	}
	want := map[AnomalyID][]session.SessionID{
		row1.ID:       {5, 6},
		row2.ID:       {1, 2, 3, 7},
		row3.ID:       {5},
		row4.ID:       {5, 6},
		row5.ID:       {1, 2},
		rowBad.ID:     {5, 6},
		rowMissing.ID: {5},
	}
	for id, wantRecips := range want {
		if gotRecips := byID[id].Recipients; !reflect.DeepEqual(gotRecips, wantRecips) {
			t.Errorf("recipients for anomaly %d = %v, want %v", id, gotRecips, wantRecips)
		}
	}
	calls := gatherCallsByMethod(led.calls, "Waits")
	if len(calls) != 1 || calls[0].WaitFilter.Project != 1 {
		t.Errorf("Waits calls = %+v, want one project 1 read for all wait anomalies", calls)
	}
}

// TestWaitRecipientsCurrentErrors checks a wait read failure in Current is
// returned to the caller.
func TestWaitRecipientsCurrentErrors(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}))
	sentinel := errors.New("waits unavailable")
	led := newFakeLedger()
	led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Owner: 5, Assignee: 6})
	s := newService(db, newFakeExternal(), led, newFakeSessions(), Options{})
	base := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	currentInsertRow(t, db, anomalyRow{
		ProjectID: 1, Kind: KindWaitLoadIdle, Key: "wait/1", ItemID: itemIDPointer(10),
		Since: base, Text: "wait", Tell: listTestTell(t, rules.RoleOwner, rules.RoleAssignee),
		RaisedAt: &base, Basis: listTestBasis(t, ""),
	})
	led.failOn("Waits", sentinel)

	got, err := s.Current(db, []external.ProjectID{1}, nil)
	if !errors.Is(err, sentinel) {
		t.Fatalf("Current error = %v, want %v", err, sentinel)
	}
	if len(got) != 0 {
		t.Errorf("Current returned %d anomalies on error, want none", len(got))
	}
}
