package reconcile

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

func currentItemPtr(id ledger.ItemID) *ledger.ItemID {
	return &id
}

func currentInsertRow(t *testing.T, db *gorm.DB, row anomalyRow) anomalyRow {
	t.Helper()
	if row.Tell == "" {
		row.Tell = `["owner"]`
	}
	if row.Basis == "" {
		row.Basis = `{"basis":"","tips":[]}`
	}
	if err := db.Create(&row).Error; err != nil {
		t.Fatalf("insert anomaly %+v: %v", row, err)
	}
	if row.ID == 0 {
		t.Fatalf("insert anomaly: ID is still zero")
	}
	return row
}

func currentAssert(t *testing.T, got, want []Anomaly) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d anomalies (%+v), want %d (%+v)", len(got), got, len(want), want)
	}
	for i := range want {
		g, w := got[i], want[i]
		if g.ID != w.ID || g.Project != w.Project || g.Kind != w.Kind || g.Text != w.Text || !g.Since.Equal(w.Since) {
			t.Errorf("anomaly[%d] = %+v, want %+v", i, g, w)
		}
		switch {
		case w.Item == nil && g.Item != nil:
			t.Errorf("anomaly[%d].Item = %d, want nil", i, *g.Item)
		case w.Item != nil && g.Item == nil:
			t.Errorf("anomaly[%d].Item = nil, want %d", i, *w.Item)
		case w.Item != nil && g.Item != nil && *g.Item != *w.Item:
			t.Errorf("anomaly[%d].Item = %d, want %d", i, *g.Item, *w.Item)
		}
		if !slices.Equal(g.Recipients, w.Recipients) {
			t.Errorf("anomaly[%d].Recipients = %v, want %v", i, g.Recipients, w.Recipients)
		}
		if w.Recipients != nil && g.Recipients == nil {
			t.Errorf("anomaly[%d].Recipients = nil, want non-nil %v", i, w.Recipients)
		}
	}
}

// TestCurrentStates checks that Current returns only current anomalies out of
// the watching, current, dismissed and cleared states.
func TestCurrentStates(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}))
	led := newFakeLedger()
	led.putItem(ledger.Item{ID: 10, Project: 1, Owner: 1, Assignee: 2})
	led.putOwners(1, 1)
	s := newService(db, newFakeExternal(), led, newFakeSessions(), Options{})

	base := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	raised := base.Add(30 * time.Second)
	dismissed := base.Add(40 * time.Second)
	cleared := base.Add(50 * time.Second)

	projectWide := currentInsertRow(t, db, anomalyRow{
		ProjectID: 1,
		Kind:      KindOverdue,
		Key:       "project-wide-current",
		Since:     base.Add(-time.Minute),
		Text:      "current project anomaly",
		Tell:      `["owner"]`,
		RaisedAt:  &raised,
	})
	itemCurrent := currentInsertRow(t, db, anomalyRow{
		ProjectID: 1,
		Kind:      KindIssueClosedEarly,
		Key:       "item-current",
		ItemID:    itemIDPointer(10),
		Since:     base.Add(time.Minute),
		Text:      "current item anomaly",
		Tell:      `["owner","assignee"]`,
		RaisedAt:  &raised,
	})

	currentInsertRow(t, db, anomalyRow{
		ProjectID: 1,
		Kind:      KindIssueLeftOpen,
		Key:       "watching",
		Since:     base.Add(2 * time.Minute),
		Text:      "watching",
		Tell:      `["owner"]`,
	})
	currentInsertRow(t, db, anomalyRow{
		ProjectID:   1,
		Kind:        KindRefLeftBehind,
		Key:         "dismissed",
		Since:       base.Add(3 * time.Minute),
		Text:        "dismissed",
		Tell:        `["owner"]`,
		RaisedAt:    &raised,
		DismissedAt: &dismissed,
	})
	currentInsertRow(t, db, anomalyRow{
		ProjectID: 1,
		Kind:      KindBranchMissing,
		Key:       "cleared",
		Since:     base.Add(4 * time.Minute),
		Text:      "gone",
		Tell:      `["owner"]`,
		RaisedAt:  &raised,
		ClearedAt: &cleared,
	})
	currentInsertRow(t, db, anomalyRow{
		ProjectID:   1,
		Kind:        KindIssueReopened,
		Key:         "dismissed-and-cleared",
		Since:       base.Add(5 * time.Minute),
		Text:        "dismissed and gone",
		Tell:        `["owner"]`,
		RaisedAt:    &raised,
		DismissedAt: &dismissed,
		ClearedAt:   &cleared,
	})
	currentInsertRow(t, db, anomalyRow{
		ProjectID:   1,
		Kind:        KindExternalUnreadable,
		Key:         "watching-dismissed",
		Since:       base.Add(6 * time.Minute),
		Text:        "did not raise dismissed",
		Tell:        `["owner"]`,
		DismissedAt: &dismissed,
	})

	got, err := s.Current(db, []external.ProjectID{1}, nil)
	if err != nil {
		t.Fatalf("Current: %v", err)
	}
	want := []Anomaly{
		{
			ID:         projectWide.ID,
			Project:    1,
			Kind:       KindOverdue,
			Text:       "current project anomaly",
			Since:      base.Add(-time.Minute),
			Recipients: []session.SessionID{1},
		},
		{
			ID:         itemCurrent.ID,
			Project:    1,
			Kind:       KindIssueClosedEarly,
			Item:       currentItemPtr(10),
			Text:       "current item anomaly",
			Since:      base.Add(time.Minute),
			Recipients: []session.SessionID{1, 2},
		},
	}
	currentAssert(t, got, want)
}

// TestCurrentProjectsRecipientsOrder checks project filtering, ordering by
// Since then ID, and recipients for item and project-wide anomalies including
// changes to an item's assignee.
func TestCurrentProjectsRecipientsOrder(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}))
	led := newFakeLedger()
	led.putItem(ledger.Item{ID: 10, Project: 1, Owner: 5, Assignee: 8})
	led.putItem(ledger.Item{ID: 11, Project: 1, Owner: 5, Assignee: 9})
	led.putItem(ledger.Item{ID: 20, Project: 2, Owner: 7, Assignee: 8})
	led.putOwners(1, 9, 2, 9, 0, 5)
	led.putOwners(2, 4)
	s := newService(db, newFakeExternal(), led, newFakeSessions(), Options{})

	base := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	raised := base

	item10First := currentInsertRow(t, db, anomalyRow{
		ProjectID: 1, Kind: KindRefLeftBehind, Key: "item-10-both",
		ItemID: itemIDPointer(10), Since: base.Add(2 * time.Minute), Text: "item 10 both",
		Tell: `["owner","assignee"]`, RaisedAt: &raised,
	})
	item11 := currentInsertRow(t, db, anomalyRow{
		ProjectID: 1, Kind: KindCommitsAfterSubmit, Key: "item-11-assignee",
		ItemID: itemIDPointer(11), Since: base.Add(time.Minute), Text: "item 11 assignee",
		Tell: `["assignee"]`, RaisedAt: &raised,
	})
	project1Wide := currentInsertRow(t, db, anomalyRow{
		ProjectID: 1, Kind: KindIssueUnrecorded, Key: "p1-wide",
		Since: base.Add(3 * time.Minute), Text: "project 1 all",
		Tell: `["owner"]`, RaisedAt: &raised,
	})
	item10Second := currentInsertRow(t, db, anomalyRow{
		ProjectID: 1, Kind: KindLandedCommitMissing, Key: "item-10-owner",
		ItemID: itemIDPointer(10), Since: base.Add(time.Minute), Text: "item 10 owner",
		Tell: `["owner"]`, RaisedAt: &raised,
	})
	item20 := currentInsertRow(t, db, anomalyRow{
		ProjectID: 2, Kind: KindOverdue, Key: "item-20-both",
		ItemID: itemIDPointer(20), Since: base, Text: "item 20 both",
		Tell: `["owner","assignee"]`, RaisedAt: &raised,
	})
	project2Wide := currentInsertRow(t, db, anomalyRow{
		ProjectID: 2, Kind: KindTargetCommitUnrecorded, Key: "p2-wide",
		Since: base.Add(3 * time.Minute), Text: "project 2 all",
		Tell: `["owner"]`, RaisedAt: &raised,
	})

	allGot, err := s.Current(db, []external.ProjectID{1, 2}, nil)
	if err != nil {
		t.Fatalf("Current both projects: %v", err)
	}
	allWant := []Anomaly{
		{ID: item20.ID, Project: 2, Kind: KindOverdue, Item: currentItemPtr(20), Text: "item 20 both", Since: base, Recipients: []session.SessionID{7, 8}},
		{ID: item11.ID, Project: 1, Kind: KindCommitsAfterSubmit, Item: currentItemPtr(11), Text: "item 11 assignee", Since: base.Add(time.Minute), Recipients: []session.SessionID{9}},
		{ID: item10Second.ID, Project: 1, Kind: KindLandedCommitMissing, Item: currentItemPtr(10), Text: "item 10 owner", Since: base.Add(time.Minute), Recipients: []session.SessionID{5}},
		{ID: item10First.ID, Project: 1, Kind: KindRefLeftBehind, Item: currentItemPtr(10), Text: "item 10 both", Since: base.Add(2 * time.Minute), Recipients: []session.SessionID{5, 8}},
		{ID: project1Wide.ID, Project: 1, Kind: KindIssueUnrecorded, Text: "project 1 all", Since: base.Add(3 * time.Minute), Recipients: []session.SessionID{2, 5, 9}},
		{ID: project2Wide.ID, Project: 2, Kind: KindTargetCommitUnrecorded, Text: "project 2 all", Since: base.Add(3 * time.Minute), Recipients: []session.SessionID{4}},
	}
	currentAssert(t, allGot, allWant)

	reversedGot, err := s.Current(db, []external.ProjectID{2, 1}, nil)
	if err != nil {
		t.Fatalf("Current reversed projects: %v", err)
	}
	currentAssert(t, reversedGot, allWant)

	project2Got, err := s.Current(db, []external.ProjectID{2}, nil)
	if err != nil {
		t.Fatalf("Current project 2: %v", err)
	}
	currentAssert(t, project2Got, []Anomaly{allWant[0], allWant[5]})

	emptyGot, err := s.Current(db, []external.ProjectID{3}, nil)
	if err != nil {
		t.Fatalf("Current unknown project: %v", err)
	}
	if len(emptyGot) != 0 || emptyGot == nil {
		t.Errorf("Current unknown project = %#v, want non-nil empty slice", emptyGot)
	}

	led.putItem(ledger.Item{ID: 10, Project: 1, Owner: 5, Assignee: 12})
	led.putOwners(1, 3)
	afterChangeGot, err := s.Current(db, []external.ProjectID{1}, nil)
	if err != nil {
		t.Fatalf("Current after assignee change: %v", err)
	}
	afterChangeWant := []Anomaly{
		{ID: item11.ID, Project: 1, Kind: KindCommitsAfterSubmit, Item: currentItemPtr(11), Text: "item 11 assignee", Since: base.Add(time.Minute), Recipients: []session.SessionID{9}},
		{ID: item10Second.ID, Project: 1, Kind: KindLandedCommitMissing, Item: currentItemPtr(10), Text: "item 10 owner", Since: base.Add(time.Minute), Recipients: []session.SessionID{5}},
		{ID: item10First.ID, Project: 1, Kind: KindRefLeftBehind, Item: currentItemPtr(10), Text: "item 10 both", Since: base.Add(2 * time.Minute), Recipients: []session.SessionID{5, 12}},
		{ID: project1Wide.ID, Project: 1, Kind: KindIssueUnrecorded, Text: "project 1 all", Since: base.Add(3 * time.Minute), Recipients: []session.SessionID{3}},
	}
	currentAssert(t, afterChangeGot, afterChangeWant)
}

// TestCurrentItemQuery checks that an item query returns only that item's
// anomalies, excludes child items, ignores projects, and orders by Since then
// ID; a nil item with no projects returns an empty slice.
func TestCurrentItemQuery(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}))
	led := newFakeLedger()
	led.putItem(ledger.Item{ID: 100, Project: 1, Kind: ledger.KindUnit, Owner: 1, Assignee: 2})
	led.putItem(ledger.Item{ID: 101, Project: 1, Kind: ledger.KindWorkItem, Parent: 100, Owner: 1, Assignee: 3})
	led.putItem(ledger.Item{ID: 200, Project: 2, Kind: ledger.KindTask, Owner: 4})
	led.putOwners(1, 1)
	led.putOwners(2, 4)
	s := newService(db, newFakeExternal(), led, newFakeSessions(), Options{})

	base := time.Date(2026, 4, 5, 6, 7, 8, 0, time.UTC)
	raised := base

	item100Later := currentInsertRow(t, db, anomalyRow{
		ProjectID: 1, Kind: KindOverdue, Key: "item-100-later",
		ItemID: itemIDPointer(100), Since: base.Add(2 * time.Minute), Text: "Unit 100 overdue",
		Tell: `["owner","assignee"]`, RaisedAt: &raised,
	})
	item100Earlier := currentInsertRow(t, db, anomalyRow{
		ProjectID: 1, Kind: KindPreviousMismatch, Key: "item-100-earlier",
		ItemID: itemIDPointer(100), Since: base, Text: "Unit 100 order",
		Tell: `["owner","assignee"]`, RaisedAt: &raised,
	})
	item101Child := currentInsertRow(t, db, anomalyRow{
		ProjectID: 1, Kind: KindCommitMismatch, Key: "item-101-child",
		ItemID: itemIDPointer(101), Since: base.Add(time.Minute), Text: "Work item 101",
		Tell: `["owner","assignee"]`, RaisedAt: &raised,
	})
	item200 := currentInsertRow(t, db, anomalyRow{
		ProjectID: 2, Kind: KindIssueLeftOpen, Key: "item-200",
		ItemID: itemIDPointer(200), Since: base.Add(3 * time.Minute), Text: "Task 200",
		Tell: `["owner"]`, RaisedAt: &raised,
	})
	project1Wide := currentInsertRow(t, db, anomalyRow{
		ProjectID: 1, Kind: KindIssueUnrecorded, Key: "p1-wide",
		Since: base.Add(4 * time.Minute), Text: "project 1 all",
		Tell: `["owner"]`, RaisedAt: &raised,
	})

	item100Got, err := s.Current(db, nil, currentItemPtr(100))
	if err != nil {
		t.Fatalf("Current item 100 with nil projects: %v", err)
	}
	currentAssert(t, item100Got, []Anomaly{
		{ID: item100Earlier.ID, Project: 1, Kind: KindPreviousMismatch, Item: currentItemPtr(100), Text: "Unit 100 order", Since: base, Recipients: []session.SessionID{1, 2}},
		{ID: item100Later.ID, Project: 1, Kind: KindOverdue, Item: currentItemPtr(100), Text: "Unit 100 overdue", Since: base.Add(2 * time.Minute), Recipients: []session.SessionID{1, 2}},
	})

	otherProjectGot, err := s.Current(db, []external.ProjectID{2}, currentItemPtr(100))
	if err != nil {
		t.Fatalf("Current item 100 ignoring projects: %v", err)
	}
	currentAssert(t, otherProjectGot, []Anomaly{
		{ID: item100Earlier.ID, Project: 1, Kind: KindPreviousMismatch, Item: currentItemPtr(100), Text: "Unit 100 order", Since: base, Recipients: []session.SessionID{1, 2}},
		{ID: item100Later.ID, Project: 1, Kind: KindOverdue, Item: currentItemPtr(100), Text: "Unit 100 overdue", Since: base.Add(2 * time.Minute), Recipients: []session.SessionID{1, 2}},
	})

	childGot, err := s.Current(db, nil, currentItemPtr(101))
	if err != nil {
		t.Fatalf("Current item 101: %v", err)
	}
	currentAssert(t, childGot, []Anomaly{
		{ID: item101Child.ID, Project: 1, Kind: KindCommitMismatch, Item: currentItemPtr(101), Text: "Work item 101", Since: base.Add(time.Minute), Recipients: []session.SessionID{1, 3}},
	})

	projectGot, err := s.Current(db, []external.ProjectID{1}, nil)
	if err != nil {
		t.Fatalf("Current project 1: %v", err)
	}
	currentAssert(t, projectGot, []Anomaly{
		{ID: item100Earlier.ID, Project: 1, Kind: KindPreviousMismatch, Item: currentItemPtr(100), Text: "Unit 100 order", Since: base, Recipients: []session.SessionID{1, 2}},
		{ID: item101Child.ID, Project: 1, Kind: KindCommitMismatch, Item: currentItemPtr(101), Text: "Work item 101", Since: base.Add(time.Minute), Recipients: []session.SessionID{1, 3}},
		{ID: item100Later.ID, Project: 1, Kind: KindOverdue, Item: currentItemPtr(100), Text: "Unit 100 overdue", Since: base.Add(2 * time.Minute), Recipients: []session.SessionID{1, 2}},
		{ID: project1Wide.ID, Project: 1, Kind: KindIssueUnrecorded, Text: "project 1 all", Since: base.Add(4 * time.Minute), Recipients: []session.SessionID{1}},
	})

	for _, tc := range []struct {
		name     string
		projects []external.ProjectID
		item     *ledger.ItemID
	}{
		{name: "nil projects and nil item", projects: nil, item: nil},
		{name: "empty projects and nil item", projects: []external.ProjectID{}, item: nil},
		{name: "unknown item", projects: []external.ProjectID{1}, item: currentItemPtr(999)},
		{name: "zero item", projects: []external.ProjectID{1}, item: currentItemPtr(0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, currentErr := s.Current(db, tc.projects, tc.item)
			if currentErr != nil {
				t.Fatalf("Current: %v", currentErr)
			}
			if len(got) != 0 || got == nil {
				t.Errorf("Current = %#v, want non-nil empty slice", got)
			}
		})
	}
	item200Got, err := s.Current(db, []external.ProjectID{2}, currentItemPtr(200))
	if err != nil {
		t.Fatalf("Current item 200: %v", err)
	}
	currentAssert(t, item200Got, []Anomaly{
		{ID: item200.ID, Project: 2, Kind: KindIssueLeftOpen, Item: currentItemPtr(200), Text: "Task 200", Since: base.Add(3 * time.Minute), Recipients: []session.SessionID{4}},
	})
}

// TestCurrentQueryCount checks that the number of database queries and ledger
// lookups does not grow when cleared rows are added.
func TestCurrentQueryCount(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}))
	led := newFakeLedger()
	led.putItem(ledger.Item{ID: 10, Project: 1, Owner: 5, Assignee: 8})
	led.putOwners(1, 2, 5)
	s := newService(db, newFakeExternal(), led, newFakeSessions(), Options{})

	base := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	raised := base
	cleared := base.Add(time.Hour)
	currentInsertRow(t, db, anomalyRow{
		ProjectID: 1, Kind: KindOverdue, Key: "current-item",
		ItemID: itemIDPointer(10), Since: base, Text: "current item",
		Tell: `["owner","assignee"]`, RaisedAt: &raised,
	})
	currentInsertRow(t, db, anomalyRow{
		ProjectID: 1, Kind: KindRulesInvalid, Key: "current-project",
		Since: base.Add(time.Minute), Text: "current project",
		Tell: `["owner"]`, RaisedAt: &raised,
	})

	run := func(callbackName string) (anomalies []Anomaly, queries, ledgerCalls int) {
		t.Helper()
		queries = 0
		if err := db.Callback().Query().Before("gorm:query").Register(callbackName, func(*gorm.DB) {
			queries++
		}); err != nil {
			t.Fatalf("register query callback: %v", err)
		}
		defer func() {
			if err := db.Callback().Query().Remove(callbackName); err != nil {
				t.Fatalf("remove query callback: %v", err)
			}
		}()
		led.mu.Lock()
		beforeGet, beforeOwners := led.getCalls, led.ownersCalls
		led.mu.Unlock()
		var err error
		anomalies, err = s.Current(db, []external.ProjectID{1}, nil)
		if err != nil {
			t.Fatalf("Current: %v", err)
		}
		led.mu.Lock()
		ledgerCalls = (led.getCalls - beforeGet) + (led.ownersCalls - beforeOwners)
		led.mu.Unlock()
		return anomalies, queries, ledgerCalls
	}

	baseAnomalies, baseQueries, baseLedgerCalls := run("test-current-count-base")
	if len(baseAnomalies) != 2 {
		t.Fatalf("got %d current anomalies before adding cleared rows, want 2", len(baseAnomalies))
	}
	if baseQueries == 0 || baseLedgerCalls == 0 {
		t.Fatalf("base counts: queries=%d ledgerCalls=%d, want both positive", baseQueries, baseLedgerCalls)
	}

	for i := range 40 {
		currentInsertRow(t, db, anomalyRow{
			ProjectID: 1, Kind: KindOverdue, Key: fmt.Sprintf("cleared-%d", i),
			ItemID: itemIDPointer(10), Since: base.Add(time.Duration(i-20) * time.Minute), Text: "gone",
			Tell: `["owner","assignee"]`, RaisedAt: &raised, ClearedAt: &cleared,
		})
	}

	afterAnomalies, afterQueries, afterLedgerCalls := run("test-current-count-cleared")
	if len(afterAnomalies) != 2 {
		t.Fatalf("got %d current anomalies after adding cleared rows, want 2", len(afterAnomalies))
	}
	if afterQueries != baseQueries {
		t.Errorf("queries after cleared rows = %d, want %d", afterQueries, baseQueries)
	}
	if afterLedgerCalls != baseLedgerCalls {
		t.Errorf("ledger lookups after cleared rows = %d, want %d", afterLedgerCalls, baseLedgerCalls)
	}
}

// TestCurrentCallerTransaction checks that Current reads anomalies inside the
// caller's transaction and sees a row inserted there before commit.
func TestCurrentCallerTransaction(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}))
	led := newFakeLedger()
	led.putItem(ledger.Item{ID: 10, Project: 1, Owner: 5, Assignee: 8})
	led.putOwners(1, 2)
	s := newService(db, newFakeExternal(), led, newFakeSessions(), Options{})
	base := time.Date(2026, 7, 8, 9, 10, 11, 0, time.UTC)
	raised := base

	var got []Anomaly
	var insertedID AnomalyID
	err := dbtx.Write(t.Context(), db, func(tx *gorm.DB) error {
		row := anomalyRow{
			ProjectID: 1, Kind: KindOverdue, Key: "uncommitted-current", ItemID: itemIDPointer(10),
			Since: base, Text: "current anomaly in transaction", Tell: `["owner","assignee"]`, Basis: `{"basis":"","tips":[]}`, RaisedAt: &raised,
		}
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		insertedID = row.ID
		var readErr error
		got, readErr = s.Current(tx, []external.ProjectID{1}, nil)
		return readErr
	})
	if err != nil {
		t.Fatalf("Current in caller transaction: %v", err)
	}
	if insertedID == 0 {
		t.Fatal("inserted row ID is zero")
	}
	currentAssert(t, got, []Anomaly{{
		ID: insertedID, Project: 1, Kind: KindOverdue, Item: currentItemPtr(10),
		Text: "current anomaly in transaction", Since: base, Recipients: []session.SessionID{5, 8},
	}})
}

// TestCurrentErrors checks that read, recipient lookup and malformed tell
// errors from Current are returned to the caller.
func TestCurrentErrors(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 6, 7, 8, 9, 10, 0, time.UTC)
	raised := base

	t.Run("item lookup error", func(t *testing.T) {
		t.Parallel()
		db := dbtest.Open(t, Module(Options{}))
		sentinel := errors.New("item lookup failed")
		led := newFakeLedger()
		led.getFn = func(*gorm.DB, ledger.ItemID) (ledger.Item, error) {
			return ledger.Item{}, sentinel
		}
		s := newService(db, newFakeExternal(), led, newFakeSessions(), Options{})
		currentInsertRow(t, db, anomalyRow{
			ProjectID: 1, Kind: KindOverdue, Key: "item-error",
			ItemID: itemIDPointer(10), Since: base, Text: "item query failed",
			Tell: `["owner"]`, RaisedAt: &raised,
		})
		got, err := s.Current(db, []external.ProjectID{1}, nil)
		if !errors.Is(err, sentinel) {
			t.Errorf("Current error = %v, want %v", err, sentinel)
		}
		if len(got) != 0 {
			t.Errorf("Current returned %d anomalies on error, want none", len(got))
		}
	})

	t.Run("owners lookup error", func(t *testing.T) {
		t.Parallel()
		db := dbtest.Open(t, Module(Options{}))
		sentinel := errors.New("owners lookup failed")
		led := newFakeLedger()
		led.ownersFn = func(*gorm.DB, external.ProjectID) ([]session.SessionID, error) {
			return nil, sentinel
		}
		s := newService(db, newFakeExternal(), led, newFakeSessions(), Options{})
		currentInsertRow(t, db, anomalyRow{
			ProjectID: 1, Kind: KindRulesInvalid, Key: "owners-error",
			Since: base, Text: "project query failed",
			Tell: `["owner"]`, RaisedAt: &raised,
		})
		got, err := s.Current(db, []external.ProjectID{1}, nil)
		if !errors.Is(err, sentinel) {
			t.Errorf("Current error = %v, want %v", err, sentinel)
		}
		if len(got) != 0 {
			t.Errorf("Current returned %d anomalies on error, want none", len(got))
		}
	})

	t.Run("malformed tell", func(t *testing.T) {
		t.Parallel()
		db := dbtest.Open(t, Module(Options{}))
		s := newService(db, newFakeExternal(), newFakeLedger(), newFakeSessions(), Options{})
		currentInsertRow(t, db, anomalyRow{
			ProjectID: 1, Kind: KindIssueLeftOpen, Key: "bad-tell",
			Since: base, Text: "tell is not JSON",
			Tell: `not-json`, RaisedAt: &raised,
		})
		if _, err := s.Current(db, []external.ProjectID{1}, nil); err == nil {
			t.Error("Current with malformed tell returned nil error")
		}
	})

	t.Run("anomaly read error", func(t *testing.T) {
		t.Parallel()
		db := dbtest.Open(t, Module(Options{}))
		if err := db.Migrator().DropTable("anomalies"); err != nil {
			t.Fatalf("drop anomalies table: %v", err)
		}
		s := newService(db, newFakeExternal(), newFakeLedger(), newFakeSessions(), Options{})
		if _, err := s.Current(db, []external.ProjectID{1}, nil); err == nil {
			t.Error("Current on missing anomalies table returned nil error")
		}
	})
}
