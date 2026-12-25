package reconcile

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/reconcile/rules"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

func closedTestRow(t *testing.T, key string, raisedAt, clearedAt, dismissedAt *time.Time) anomalyRow {
	t.Helper()
	return anomalyRow{
		ProjectID:   1,
		Kind:        KindOverdue,
		Key:         key,
		Since:       checkBase,
		Text:        "overdue",
		Tell:        listTestTell(t, rules.RoleOwner),
		Basis:       listTestBasis(t, "basis"),
		RaisedAt:    raisedAt,
		ClearedAt:   clearedAt,
		DismissedAt: dismissedAt,
	}
}

func insertClosedTestRow(t *testing.T, db *gorm.DB, row anomalyRow) anomalyRow {
	t.Helper()
	if err := db.Create(&row).Error; err != nil {
		t.Fatalf("insert anomaly %s: %v", row.Key, err)
	}
	return row
}

func closedTestTimePtr(value time.Time) *time.Time {
	return &value
}

func TestClosedReturnsClosedIDs(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}))
	s := newService(db, newFakeExternal(), newFakeLedger(), newFakeSessions(), Options{})
	now := time.Date(2026, 7, 8, 9, 10, 11, 0, time.UTC)
	raised := closedTestTimePtr(now.Add(-time.Hour))

	open := insertClosedTestRow(t, db, closedTestRow(t, "open", raised, nil, nil))
	cleared := insertClosedTestRow(t, db, closedTestRow(t, "cleared", raised, closedTestTimePtr(now), nil))
	dismissed := insertClosedTestRow(t, db, closedTestRow(t, "dismissed", raised, nil, closedTestTimePtr(now)))
	both := insertClosedTestRow(t, db, closedTestRow(t, "both", raised, closedTestTimePtr(now), closedTestTimePtr(now)))

	ids := []int64{
		int64(both.ID),
		int64(open.ID),
		999999,
		int64(dismissed.ID),
		int64(cleared.ID),
		int64(dismissed.ID),
		int64(cleared.ID),
	}
	var got []int64
	if err := dbtx.Read(t.Context(), db, func(tx *gorm.DB) error {
		var err error
		got, err = s.Closed(tx, ids)
		return err
	}); err != nil {
		t.Fatalf("Closed: %v", err)
	}
	want := []int64{int64(cleared.ID), int64(dismissed.ID), int64(both.ID)}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("Closed = %v, want %v", got, want)
	}
}

func TestClosedEmptyIDsNoQuery(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}))
	s := newService(db, newFakeExternal(), newFakeLedger(), newFakeSessions(), Options{})
	var queries int
	if err := db.Callback().Query().Before("gorm:query").Register("closed_test_count_query", func(*gorm.DB) {
		queries++
	}); err != nil {
		t.Fatalf("register query counter: %v", err)
	}
	if err := db.Callback().Row().Before("gorm:row").Register("closed_test_count_row", func(*gorm.DB) {
		queries++
	}); err != nil {
		t.Fatalf("register row counter: %v", err)
	}
	if err := db.Callback().Raw().Before("gorm:raw").Register("closed_test_count_raw", func(*gorm.DB) {
		queries++
	}); err != nil {
		t.Fatalf("register raw counter: %v", err)
	}

	for _, ids := range [][]int64{nil, {}} {
		got, err := s.Closed(db, ids)
		if err != nil {
			t.Fatalf("Closed(%v): %v", ids, err)
		}
		if got == nil || len(got) != 0 {
			t.Errorf("Closed(%v) = %#v, want non-nil empty slice", ids, got)
		}
	}
	if queries != 0 {
		t.Errorf("Closed with empty ids ran %d queries, want 0", queries)
	}

	if _, err := s.Closed(db, []int64{1}); err != nil {
		t.Fatalf("Closed(non-empty): %v", err)
	}
	if queries == 0 {
		t.Error("query counter did not observe a query for non-empty ids")
	}
}

func TestClosedUsesCallerTransaction(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}))
	s := newService(db, newFakeExternal(), newFakeLedger(), newFakeSessions(), Options{})
	now := time.Date(2026, 7, 8, 9, 10, 11, 0, time.UTC)
	rollback := errors.New("rollback caller transaction")
	var (
		createdID   int64
		beforeClear []int64
		afterClear  []int64
	)

	err := dbtx.Write(t.Context(), db, func(tx *gorm.DB) error {
		row := closedTestRow(t, "caller", nil, nil, nil)
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		createdID = int64(row.ID)
		var closedErr error
		beforeClear, closedErr = s.Closed(tx, []int64{createdID})
		if closedErr != nil {
			return closedErr
		}
		if err := tx.Model(&anomalyRow{}).Where("id = ?", createdID).Update("cleared_at", now).Error; err != nil {
			return err
		}
		afterClear, closedErr = s.Closed(tx, []int64{createdID})
		if closedErr != nil {
			return closedErr
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatalf("write transaction error = %v, want %v", err, rollback)
	}
	if len(beforeClear) != 0 {
		t.Errorf("Closed inside transaction before clear = %v, want none", beforeClear)
	}
	if !slices.Equal(afterClear, []int64{createdID}) {
		t.Errorf("Closed inside transaction after clear = %v, want [%d]", afterClear, createdID)
	}
	var count int64
	if err := db.Model(&anomalyRow{}).Where("id = ?", createdID).Count(&count).Error; err != nil {
		t.Fatalf("count rolled back row: %v", err)
	}
	if count != 0 {
		t.Errorf("row count after rollback = %d, want 0", count)
	}
}

func TestClosedDoesNotWrite(t *testing.T) {
	t.Parallel()

	fault := dbtest.NewWriteFault()
	faultModule := core.Module{
		Name:      "test-closed-write-fault",
		Resources: []any{fault.Plugin()},
	}
	db := dbtest.Open(t, Module(Options{}), faultModule)
	s := newService(db, newFakeExternal(), newFakeLedger(), newFakeSessions(), Options{})
	now := time.Date(2026, 7, 8, 9, 10, 11, 0, time.UTC)
	row := insertClosedTestRow(t, db, closedTestRow(t, "closed", nil, closedTestTimePtr(now), nil))

	fault.Arm(1)
	var got []int64
	if err := dbtx.Read(t.Context(), db, func(tx *gorm.DB) error {
		var err error
		got, err = s.Closed(tx, []int64{int64(row.ID)})
		return err
	}); err != nil {
		t.Fatalf("Closed: %v", err)
	}
	if fault.Fired() {
		t.Error("Closed triggered a write statement")
	}
	if !slices.Equal(got, []int64{int64(row.ID)}) {
		t.Errorf("Closed = %v, want [%d]", got, row.ID)
	}
}

func TestClosedReturnsQueryError(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}))
	s := newService(db, newFakeExternal(), newFakeLedger(), newFakeSessions(), Options{})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := s.Closed(db.WithContext(ctx), []int64{1})
	if err == nil {
		t.Fatal("Closed with canceled context returned nil error")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Closed error = %v, want context.Canceled", err)
	}
}

func TestClosedSeesLaterClosure(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}))
	s := newService(db, newFakeExternal(), newFakeLedger(), newFakeSessions(), Options{})
	now := time.Date(2026, 7, 8, 9, 10, 11, 0, time.UTC)
	raised := closedTestTimePtr(now.Add(-time.Hour))
	row := insertClosedTestRow(t, db, closedTestRow(t, "later", raised, nil, nil))

	readClosed := func() []int64 {
		t.Helper()
		var got []int64
		if err := dbtx.Read(t.Context(), db, func(tx *gorm.DB) error {
			var err error
			got, err = s.Closed(tx, []int64{int64(row.ID)})
			return err
		}); err != nil {
			t.Fatalf("Closed: %v", err)
		}
		return got
	}
	if got := readClosed(); len(got) != 0 {
		t.Fatalf("Closed before closure = %v, want none", got)
	}
	if err := db.Model(&anomalyRow{}).Where("id = ?", row.ID).Update("cleared_at", now).Error; err != nil {
		t.Fatalf("clear anomaly: %v", err)
	}
	if got := readClosed(); !slices.Equal(got, []int64{int64(row.ID)}) {
		t.Errorf("Closed after clear = %v, want [%d]", got, row.ID)
	}
}

func TestReconcileServiceImplementsAnomalyStates(t *testing.T) {
	t.Parallel()

	serviceType := reflect.TypeOf((*Service)(nil)).Elem()
	method, ok := serviceType.MethodByName("Closed")
	if !ok {
		t.Fatal("reconcile.Service has no Closed method")
	}
	want := reflect.TypeOf((func(*gorm.DB, []int64) ([]int64, error))(nil))
	if method.Type != want {
		t.Errorf("Closed type = %v, want %v", method.Type, want)
	}
	anomalyStates := reflect.TypeOf((*notify.AnomalyStates)(nil)).Elem()
	if !serviceType.Implements(anomalyStates) {
		t.Error("reconcile.Service does not implement notify.AnomalyStates")
	}
	if !reflect.TypeOf((*service)(nil)).Implements(anomalyStates) {
		t.Error("*reconcile.service does not implement notify.AnomalyStates")
	}
}
