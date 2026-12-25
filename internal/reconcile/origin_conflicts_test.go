package reconcile

import (
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

// TestOriginConflictsReturnsLiveRaisedRows checks that OriginConflicts returns
// raised origin-conflict rows that have not cleared, with dismissal details
// decoded, and ignores other kinds, watching rows, duplicates and zero items.
func TestOriginConflictsReturnsLiveRaisedRows(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}))
	var svc Service = newService(db, newFakeExternal(), newFakeLedger(), newFakeSessions(), Options{})
	base := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	raised := base.Add(time.Minute)
	dismissedAt := base.Add(2 * time.Minute)
	origin := ledger.DefectOrigin{Item: 11, Items: []ledger.ItemID{18}, At: base}
	trace := ledger.OriginTrace{Event: 501, Item: 11, Current: true, State: ledger.TraceReady, TracedAt: base.Add(time.Hour)}
	basisText := OriginBasis(origin, trace)
	rawBasis := listTestBasis(t, basisText, "tip")

	current := listTestRow(t, KindOriginConflict, "item/10", base)
	current.ItemID = itemIDPointer(10)
	current.Basis = listTestBasis(t, basisText)
	current.RaisedAt = &raised
	current = listTestInsert(t, db, current)

	reason := "known"
	decision := ledger.DecisionID(42)
	dismissedRow := listTestRow(t, KindOriginConflict, "item/11", base)
	dismissedRow.ItemID = itemIDPointer(11)
	dismissedRow.Basis = rawBasis
	dismissedRow.RaisedAt = &raised
	dismissedRow.DismissedAt = &dismissedAt
	dismissedRow.DismissedBasis = &rawBasis
	dismissedRow.DismissReason = &reason
	dismissedRow.DismissDecision = &decision
	dismissedRow = listTestInsert(t, db, dismissedRow)

	clearedAt := base.Add(3 * time.Hour)
	clearedRow := listTestRow(t, KindOriginConflict, "item/12", base)
	clearedRow.ItemID = itemIDPointer(12)
	clearedRow.RaisedAt = &raised
	clearedRow.ClearedAt = &clearedAt
	clearedRow = listTestInsert(t, db, clearedRow)

	watchingRow := listTestRow(t, KindOriginConflict, "item/13", base)
	watchingRow.ItemID = itemIDPointer(13)
	watchingRow = listTestInsert(t, db, watchingRow)

	otherKind := listTestRow(t, KindOriginUnknown, "item/14", base)
	otherKind.ItemID = itemIDPointer(14)
	otherKind.RaisedAt = &raised
	otherKind = listTestInsert(t, db, otherKind)

	otherProject := listTestRow(t, KindOriginConflict, "item/15", base)
	otherProject.ProjectID = 2
	otherProject.ItemID = itemIDPointer(15)
	otherProject.RaisedAt = &raised
	otherProject = listTestInsert(t, db, otherProject)

	unrequested := listTestRow(t, KindOriginConflict, "item/16", base)
	unrequested.ItemID = itemIDPointer(16)
	unrequested.RaisedAt = &raised
	unrequested = listTestInsert(t, db, unrequested)

	items := []ledger.ItemID{15, 10, 11, 10, 0, 12, 13, 14, 15}
	got, err := svc.OriginConflicts(db, items)
	if err != nil {
		t.Fatalf("OriginConflicts: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("OriginConflicts returned %d entries %+v, want 3", len(got), got)
	}

	conflict, ok := got[10]
	if !ok || conflict.Anomaly != current.ID || !conflict.DismissedAt.IsZero() || conflict.Reason != "" || conflict.DismissedBasis != "" {
		t.Errorf("item 10 conflict = %+v (ok=%v), want current anomaly %d only", conflict, ok, current.ID)
	}
	conflict, ok = got[11]
	if !ok || conflict.Anomaly != dismissedRow.ID || !conflict.DismissedAt.Equal(dismissedAt) ||
		conflict.Reason != reason || conflict.DismissedBasis != basisText {
		t.Errorf("item 11 conflict = %+v (ok=%v), want dismissed anomaly %d with basis %q", conflict, ok, dismissedRow.ID, basisText)
	} else if conflict.DismissedBasis == rawBasis {
		t.Errorf("item 11 DismissedBasis = raw JSON %q, want decoded basis", rawBasis)
	}
	conflict, ok = got[15]
	if !ok || conflict.Anomaly != otherProject.ID || !conflict.DismissedAt.IsZero() || conflict.Reason != "" || conflict.DismissedBasis != "" {
		t.Errorf("item 15 conflict = %+v (ok=%v), want other-project anomaly %d only", conflict, ok, otherProject.ID)
	}
	for _, absent := range []ledger.ItemID{0, 12, 13, 14, 16} {
		if _, exists := got[absent]; exists {
			t.Errorf("OriginConflicts returned excluded item %d", absent)
		}
	}
	if unrequested.ID == 0 {
		t.Fatal("unrequested origin-conflict row was not inserted")
	}

	empty, err := svc.OriginConflicts(db, nil)
	if err != nil || empty == nil || len(empty) != 0 {
		t.Errorf("OriginConflicts(nil) = %v, %v; want non-nil empty map", empty, err)
	}
	zeroOnly, err := svc.OriginConflicts(db, []ledger.ItemID{0, 0})
	if err != nil || zeroOnly == nil || len(zeroOnly) != 0 {
		t.Errorf("OriginConflicts(zero only) = %v, %v; want non-nil empty map", zeroOnly, err)
	}
}

// TestOriginConflictsErrors checks that query and basis decoding failures
// return an error and no partial result.
func TestOriginConflictsErrors(t *testing.T) {
	t.Parallel()

	t.Run("malformed dismissed basis", func(t *testing.T) {
		t.Parallel()
		db := dbtest.Open(t, Module(Options{}))
		s := newService(db, newFakeExternal(), newFakeLedger(), newFakeSessions(), Options{})
		base := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
		raised := base.Add(time.Minute)
		dismissedAt := base.Add(2 * time.Minute)
		valid := listTestRow(t, KindOriginConflict, "item/10", base)
		valid.ItemID = itemIDPointer(10)
		valid.RaisedAt = &raised
		listTestInsert(t, db, valid)
		badBasis := "not-json"
		bad := listTestRow(t, KindOriginConflict, "item/11", base)
		bad.ItemID = itemIDPointer(11)
		bad.RaisedAt = &raised
		bad.DismissedAt = &dismissedAt
		bad.DismissedBasis = &badBasis
		listTestInsert(t, db, bad)

		got, err := s.OriginConflicts(db, []ledger.ItemID{10, 11})
		if err == nil {
			t.Fatal("OriginConflicts with malformed dismissed_basis returned nil error")
		}
		if got != nil {
			t.Errorf("OriginConflicts with malformed dismissed_basis = %v, want nil", got)
		}
	})

	t.Run("query failure", func(t *testing.T) {
		t.Parallel()
		db := dbtest.Open(t, Module(Options{}))
		if err := db.Migrator().DropTable("anomalies"); err != nil {
			t.Fatalf("drop anomalies table: %v", err)
		}
		s := newService(db, newFakeExternal(), newFakeLedger(), newFakeSessions(), Options{})
		got, err := s.OriginConflicts(db, []ledger.ItemID{1})
		if err == nil {
			t.Fatal("OriginConflicts on missing anomalies table returned nil error")
		}
		if got != nil {
			t.Errorf("OriginConflicts on missing anomalies table = %v, want nil", got)
		}
	})
}

// TestOriginConflictsBasisMatchesOriginBasis checks that a basis stored and
// dismissed through the service decodes to the exact OriginBasis value.
func TestOriginConflictsBasisMatchesOriginBasis(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}), standInDecisionTableModule(t))
	s := newService(db, newFakeExternal(), newFakeLedger(), newFakeSessions(), Options{})
	base := listBase
	originAt := time.Date(2026, 4, 5, 6, 7, 8, 123456789, time.UTC)
	tracedAt := time.Date(2026, 4, 6, 7, 8, 9, 987654321, time.UTC)
	origin := ledger.DefectOrigin{Item: 75, Items: []ledger.ItemID{18}, At: originAt}
	trace := ledger.OriginTrace{Event: 501, Item: 75, Current: true, State: ledger.TraceReady, TracedAt: tracedAt}
	basis := OriginBasis(origin, trace)

	raised := base.Add(time.Minute)
	row := listTestRow(t, KindOriginConflict, "item/75", base)
	row.ItemID = itemIDPointer(75)
	row.Basis = listTestBasis(t, basis, "tip")
	row.RaisedAt = &raised
	row = listTestInsert(t, db, row)

	by := session.SessionID(9)
	dismissedAt := base.Add(time.Hour)
	reason := "accepted"
	if _, _, err := runDismissTest(t, db, s, by, []AnomalyID{row.ID}, reason, dismissedAt); err != nil {
		t.Fatalf("dismiss: %v", err)
	}

	got, err := s.OriginConflicts(db, []ledger.ItemID{75})
	if err != nil {
		t.Fatalf("OriginConflicts: %v", err)
	}
	conflict, ok := got[75]
	if !ok {
		t.Fatalf("OriginConflicts = %v, want item 75", got)
	}
	if conflict.Anomaly != row.ID || !conflict.DismissedAt.Equal(dismissedAt) ||
		conflict.Reason != reason || conflict.DismissedBasis != basis {
		t.Errorf("conflict = %+v, want anomaly %d dismissed at %v with reason %q and basis %q",
			conflict, row.ID, dismissedAt, reason, basis)
	}
	if conflict.DismissedBasis == row.Basis {
		t.Errorf("DismissedBasis = stored JSON %q, want decoded basis %q", row.Basis, basis)
	}
}
