package reconcile

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/train"
)

func newTargetUnavailableCheckFixture(t *testing.T, now time.Time) *checkFixture {
	t.Helper()
	db := dbtest.Open(t, Module(Options{}), standInNoticeTableModule(t))
	if err := db.AutoMigrate(&standInDecisionRow{}); err != nil {
		t.Fatalf("create stand-in decisions table: %v", err)
	}
	f := newCheckFixtureOnDB(t, db, now, Options{Interval: time.Minute})
	f.addProject(1, "example/app")
	return f
}

func seedApprovedTargetUnit(f *checkFixture, id ledger.ItemID, approvedAt time.Time, owner session.SessionID) {
	f.led.putItem(ledger.Item{
		ID:            id,
		Project:       1,
		Kind:          ledger.KindUnit,
		Issue:         7,
		Title:         "Approved unit",
		Status:        ledger.EventApproved,
		StatusAt:      approvedAt,
		StepStartedAt: approvedAt,
		Owner:         owner,
		Assignee:      owner,
	})
	f.led.putEvents(id,
		ledger.EventRecord{ID: 1, Item: id, Event: ledger.EventCreated, ChangesStatus: true, At: approvedAt.Add(-10 * time.Minute)},
		ledger.EventRecord{ID: 2, Item: id, Event: ledger.EventApproved, ChangesStatus: true, At: approvedAt},
	)
	f.led.putOwners(1, owner)
}

func targetUnavailableCheckRules(limit time.Duration) *rules.Rules {
	return &rules.Rules{Within: []rules.Within{{
		After:  string(ledger.EventApproved),
		Kind:   ledger.KindUnit,
		Expect: []string{string(ledger.EventBoarded)},
		Limit:  rules.Limit{Fixed: limit},
		Tell:   []rules.Role{rules.RoleOwner},
	}}}
}

func runTargetUnavailableCheck(t *testing.T, f *checkFixture, now time.Time, rs *rules.Rules) error {
	t.Helper()
	f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now)})
	return f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: rs})
}

func targetUnavailableRowBasis(t *testing.T, row anomalyRow) string {
	t.Helper()
	decoded, err := decodeBasis(row.Basis)
	if err != nil {
		t.Fatalf("decode basis %q: %v", row.Basis, err)
	}
	return decoded.Basis
}

func requireOverdueRow(t *testing.T, rows []anomalyRow, key string) anomalyRow {
	t.Helper()
	var matched []anomalyRow
	for _, row := range rows {
		if row.Kind == KindOverdue && row.Key == key {
			matched = append(matched, row)
		}
	}
	if len(matched) != 1 {
		t.Fatalf("overdue rows for %q = %+v, want 1", key, matched)
	}
	return matched[0]
}

func targetUnavailableCurrentRows(t *testing.T, f *checkFixture) []anomalyRow {
	t.Helper()
	var rows []anomalyRow
	if err := f.db.Where("raised_at IS NOT NULL AND dismissed_at IS NULL AND cleared_at IS NULL").Order("id").Find(&rows).Error; err != nil {
		t.Fatalf("load current anomalies: %v", err)
	}
	return rows
}

// TestOverdueTargetUnavailableRecomputeAndClear checks an existing overdue row
// is updated when target intervals still leave it over limit, cleared when
// they bring it under limit, and recreated when the condition is met again.
func TestOverdueTargetUnavailableRecomputeAndClear(t *testing.T) {
	t.Parallel()

	base := checkBase
	approvedAt := base
	const key = "approved/unit/boarded/owner/item/10"
	f := newTargetUnavailableCheckFixture(t, base.Add(11*time.Minute))
	seedApprovedTargetUnit(f, 10, approvedAt, 101)
	reader := &fakeTargetUnavailableReader{}
	f.svc.targetUnavailable = reader
	rs := targetUnavailableCheckRules(10 * time.Minute)
	wantBasis := "from:" + approvedAt.UTC().Format(time.RFC3339Nano)

	t1 := base.Add(11 * time.Minute)
	if err := runTargetUnavailableCheck(t, f, t1, rs); err != nil {
		t.Fatalf("check at t1: %v", err)
	}
	rows := loadCheckAnomalies(t, f.db)
	row1 := requireOverdueRow(t, rows, key)
	if row1.RaisedAt == nil || !row1.RaisedAt.Equal(t1) {
		t.Fatalf("row1 raised_at = %v, want %v", row1.RaisedAt, t1)
	}
	if row1.Text != "Unit 10 (example/app#7 Approved unit): 11 minutes passed since Approved without reaching Boarded; limit 10 minutes" {
		t.Errorf("row1.Text = %q", row1.Text)
	}
	if basis := targetUnavailableRowBasis(t, row1); basis != wantBasis {
		t.Errorf("row1 basis = %q, want %q", basis, wantBasis)
	}
	if notices := loadStandInNotices(t, f.db); len(notices) != 1 {
		t.Fatalf("notices after first raise = %d, want 1: %+v", len(notices), notices)
	}

	// A target interval that still leaves the timer over limit updates the
	// row in place without publishing a duplicate notice.
	reader.intervals = []train.TargetUnavailableInterval{{Start: base.Add(1 * time.Minute), End: base.Add(5 * time.Minute)}}
	t2 := base.Add(16 * time.Minute)
	if err := runTargetUnavailableCheck(t, f, t2, rs); err != nil {
		t.Fatalf("check at t2: %v", err)
	}
	updated := requireOverdueRow(t, loadCheckAnomalies(t, f.db), key)
	if updated.ID != row1.ID {
		t.Errorf("updated row ID = %d, want original %d", updated.ID, row1.ID)
	}
	if updated.RaisedAt == nil || !updated.RaisedAt.Equal(t1) {
		t.Errorf("updated raised_at = %v, want %v", updated.RaisedAt, t1)
	}
	if updated.Text != "Unit 10 (example/app#7 Approved unit): 12 minutes passed since Approved without reaching Boarded; limit 10 minutes; target unavailable time excluded" {
		t.Errorf("updated.Text = %q", updated.Text)
	}
	if basis := targetUnavailableRowBasis(t, updated); basis != wantBasis {
		t.Errorf("updated basis = %q, want %q", basis, wantBasis)
	}
	if notices := loadStandInNotices(t, f.db); len(notices) != 1 {
		t.Errorf("notices after update = %d, want 1: %+v", len(notices), notices)
	}

	// A longer interval brings elapsed to or below limit and clears the row.
	reader.intervals = []train.TargetUnavailableInterval{{Start: base.Add(1 * time.Minute), End: base.Add(10 * time.Minute)}}
	if err := runTargetUnavailableCheck(t, f, t2, rs); err != nil {
		t.Fatalf("check clearing row at t2: %v", err)
	}
	cleared := requireOverdueRow(t, loadCheckAnomalies(t, f.db), key)
	if cleared.ID != row1.ID {
		t.Errorf("cleared row ID = %d, want %d", cleared.ID, row1.ID)
	}
	if cleared.ClearedAt == nil || !cleared.ClearedAt.Equal(t2) {
		t.Errorf("cleared_at = %v, want %v", cleared.ClearedAt, t2)
	}
	if current := targetUnavailableCurrentRows(t, f); len(current) != 0 {
		t.Errorf("current anomalies after clear = %+v, want none", current)
	}
	if notices := loadStandInNotices(t, f.db); len(notices) != 1 {
		t.Errorf("notices after clear = %d, want 1", len(notices))
	}

	// When elapsed exceeds the limit again, a new row is raised and notified.
	t3 := base.Add(25 * time.Minute)
	if err := runTargetUnavailableCheck(t, f, t3, rs); err != nil {
		t.Fatalf("check at t3: %v", err)
	}
	allRows := loadCheckAnomalies(t, f.db)
	var live []anomalyRow
	for _, row := range allRows {
		if row.Kind == KindOverdue && row.Key == key && row.ClearedAt == nil {
			live = append(live, row)
		}
	}
	if len(live) != 1 {
		t.Fatalf("live overdue rows at t3 = %d, want 1: %+v", len(live), live)
	}
	row2 := live[0]
	if row2.ID == row1.ID {
		t.Errorf("re-created row reused ID %d", row2.ID)
	}
	if row2.RaisedAt == nil || !row2.RaisedAt.Equal(t3) {
		t.Errorf("row2 raised_at = %v, want %v", row2.RaisedAt, t3)
	}
	if row2.Text != "Unit 10 (example/app#7 Approved unit): 16 minutes passed since Approved without reaching Boarded; limit 10 minutes; target unavailable time excluded" {
		t.Errorf("row2.Text = %q", row2.Text)
	}
	if basis := targetUnavailableRowBasis(t, row2); basis != wantBasis {
		t.Errorf("row2 basis = %q, want %q", basis, wantBasis)
	}
	notices := loadStandInNotices(t, f.db)
	if len(notices) != 2 {
		t.Fatalf("notices after re-raise = %d, want 2: %+v", len(notices), notices)
	}
	if ids := noticeRowDataIDs(t, notices[1]); !reflect.DeepEqual(ids, []int64{int64(row2.ID)}) {
		t.Errorf("second notice anomaly IDs = %v, want [%d]", ids, row2.ID)
	}
}

// TestOverdueTargetUnavailableDismiss checks dismissal restarts timing from
// the dismissal time, clips earlier spans away, and keeps deducting later or
// crossing spans.
func TestOverdueTargetUnavailableDismiss(t *testing.T) {
	t.Parallel()

	base := checkBase
	approvedAt := base
	const key = "approved/unit/boarded/owner/item/10"
	wantOriginalBasis := "from:" + approvedAt.UTC().Format(time.RFC3339Nano)

	setupDismissed := func(t *testing.T) (*checkFixture, *fakeTargetUnavailableReader, *rules.Rules, anomalyRow, time.Time) {
		t.Helper()
		t1 := base.Add(13 * time.Minute)
		f := newTargetUnavailableCheckFixture(t, t1)
		seedApprovedTargetUnit(f, 10, approvedAt, 101)
		reader := &fakeTargetUnavailableReader{intervals: []train.TargetUnavailableInterval{
			{Start: base.Add(2 * time.Minute), End: base.Add(4 * time.Minute)},
		}}
		f.svc.targetUnavailable = reader
		rs := targetUnavailableCheckRules(10 * time.Minute)
		if err := runTargetUnavailableCheck(t, f, t1, rs); err != nil {
			t.Fatalf("initial check: %v", err)
		}
		row := requireOverdueRow(t, loadCheckAnomalies(t, f.db), key)
		if notices := loadStandInNotices(t, f.db); len(notices) != 1 {
			t.Fatalf("initial notices = %d, want 1", len(notices))
		}
		dismissAt := t1
		dismissed, gone, err := runDismissTest(t, f.db, f.svc, session.SessionID(101), []AnomalyID{row.ID}, "known target outage", dismissAt)
		if err != nil {
			t.Fatalf("dismiss: %v", err)
		}
		if len(dismissed) != 1 || dismissed[0] != row.ID || len(gone) != 0 {
			t.Fatalf("dismiss result = dismissed %v gone %v, want [%d] []", dismissed, gone, row.ID)
		}
		stored := loadDismissTestRows(t, f.db, row.ID)[row.ID]
		if stored.DismissedAt == nil || !stored.DismissedAt.Equal(dismissAt) {
			t.Fatalf("dismissed_at = %v, want %v", stored.DismissedAt, dismissAt)
		}
		if stored.DismissedBasis == nil {
			t.Fatalf("dismissed_basis is nil")
		}
		decoded, err := decodeBasis(*stored.DismissedBasis)
		if err != nil {
			t.Fatalf("decode dismissed basis: %v", err)
		}
		if decoded.Basis != wantOriginalBasis {
			t.Errorf("dismissed_basis = %q, want %q", decoded.Basis, wantOriginalBasis)
		}
		return f, reader, rs, row, dismissAt
	}

	t.Run("earlier span clips away and basis changes on re-raise", func(t *testing.T) {
		t.Parallel()
		f, _, rs, row, dismissAt := setupDismissed(t)
		wantDismissBasis := "from:" + dismissAt.UTC().Format(time.RFC3339Nano)

		// The only recorded span ended before dismissal and must not count.
		atExact := dismissAt.Add(10 * time.Minute)
		if err := runTargetUnavailableCheck(t, f, atExact, rs); err != nil {
			t.Fatalf("check at exact post-dismiss limit: %v", err)
		}
		kept := loadDismissTestRows(t, f.db, row.ID)[row.ID]
		if kept.ClearedAt != nil || kept.DismissedAt == nil {
			t.Errorf("dismissed row changed at exact limit: cleared_at=%v dismissed_at=%v", kept.ClearedAt, kept.DismissedAt)
		}
		if current := targetUnavailableCurrentRows(t, f); len(current) != 0 {
			t.Errorf("current anomalies at exact limit = %+v, want none", current)
		}

		reRaisedAt := atExact.Add(time.Nanosecond)
		if err := runTargetUnavailableCheck(t, f, reRaisedAt, rs); err != nil {
			t.Fatalf("check re-raise: %v", err)
		}
		old := loadDismissTestRows(t, f.db, row.ID)[row.ID]
		if old.ClearedAt == nil || !old.ClearedAt.Equal(reRaisedAt) {
			t.Errorf("old row cleared_at = %v, want %v", old.ClearedAt, reRaisedAt)
		}
		var live []anomalyRow
		for _, candidate := range loadCheckAnomalies(t, f.db) {
			if candidate.Kind == KindOverdue && candidate.Key == key && candidate.ClearedAt == nil {
				live = append(live, candidate)
			}
		}
		if len(live) != 1 {
			t.Fatalf("live overdue rows after re-raise = %d, want 1: %+v", len(live), live)
		}
		next := live[0]
		if next.ID == row.ID {
			t.Errorf("re-raised row reused ID %d", next.ID)
		}
		if got := targetUnavailableRowBasis(t, next); got != wantDismissBasis {
			t.Errorf("re-raised basis = %q, want %q", got, wantDismissBasis)
		}
		if next.Text != "Unit 10 (example/app#7 Approved unit): 10 minutes passed since Approved without reaching Boarded; limit 10 minutes" {
			t.Errorf("re-raised Text = %q", next.Text)
		}
		if next.RaisedAt == nil || !next.RaisedAt.Equal(reRaisedAt) {
			t.Errorf("re-raised raised_at = %v, want %v", next.RaisedAt, reRaisedAt)
		}
		notices := loadStandInNotices(t, f.db)
		if len(notices) != 2 {
			t.Fatalf("notices after re-raise = %d, want 2: %+v", len(notices), notices)
		}
		if ids := noticeRowDataIDs(t, notices[1]); !reflect.DeepEqual(ids, []int64{int64(next.ID)}) {
			t.Errorf("second notice anomaly IDs = %v, want [%d]", ids, next.ID)
		}
	})

	t.Run("crossing and later spans still deduct after dismissal", func(t *testing.T) {
		t.Parallel()
		f, reader, rs, row, dismissAt := setupDismissed(t)
		wantDismissBasis := "from:" + dismissAt.UTC().Format(time.RFC3339Nano)
		reader.intervals = []train.TargetUnavailableInterval{
			{Start: dismissAt.Add(-1 * time.Minute), End: dismissAt.Add(4 * time.Minute)},
			{Start: dismissAt.Add(5 * time.Minute), End: dismissAt.Add(6 * time.Minute)},
		}

		atExact := dismissAt.Add(15 * time.Minute)
		if err := runTargetUnavailableCheck(t, f, atExact, rs); err != nil {
			t.Fatalf("check at exact post-dismiss limit: %v", err)
		}
		if current := targetUnavailableCurrentRows(t, f); len(current) != 0 {
			t.Fatalf("current anomalies at exact limit = %+v, want none", current)
		}
		kept := loadDismissTestRows(t, f.db, row.ID)[row.ID]
		if kept.ClearedAt != nil || kept.DismissedAt == nil {
			t.Errorf("dismissed row changed at exact limit: cleared_at=%v dismissed_at=%v", kept.ClearedAt, kept.DismissedAt)
		}

		reRaisedAt := atExact.Add(time.Nanosecond)
		if err := runTargetUnavailableCheck(t, f, reRaisedAt, rs); err != nil {
			t.Fatalf("check re-raise: %v", err)
		}
		var live []anomalyRow
		for _, candidate := range loadCheckAnomalies(t, f.db) {
			if candidate.Kind == KindOverdue && candidate.Key == key && candidate.ClearedAt == nil {
				live = append(live, candidate)
			}
		}
		if len(live) != 1 {
			t.Fatalf("live overdue rows after re-raise = %d, want 1: %+v", len(live), live)
		}
		next := live[0]
		if got := targetUnavailableRowBasis(t, next); got != wantDismissBasis {
			t.Errorf("re-raised basis = %q, want %q", got, wantDismissBasis)
		}
		if next.Text != "Unit 10 (example/app#7 Approved unit): 10 minutes passed since Approved without reaching Boarded; limit 10 minutes; target unavailable time excluded" {
			t.Errorf("re-raised Text = %q", next.Text)
		}
		notices := loadStandInNotices(t, f.db)
		if len(notices) != 2 {
			t.Errorf("notices after re-raise = %d, want 2", len(notices))
		}
	})
}

// TestTargetUnavailableReaderErrorLeavesOverdueRows checks a reader error
// during a later check neither clears nor creates anomalies and changes no
// notice or flow position.
func TestTargetUnavailableReaderErrorLeavesOverdueRows(t *testing.T) {
	t.Parallel()

	base := checkBase
	const key = "approved/unit/boarded/owner/item/10"
	t1 := base.Add(11 * time.Minute)
	f := newTargetUnavailableCheckFixture(t, t1)
	seedApprovedTargetUnit(f, 10, base, 101)
	reader := &fakeTargetUnavailableReader{}
	f.svc.targetUnavailable = reader
	rs := targetUnavailableCheckRules(10 * time.Minute)
	if err := runTargetUnavailableCheck(t, f, t1, rs); err != nil {
		t.Fatalf("initial check: %v", err)
	}
	requireOverdueRow(t, loadCheckAnomalies(t, f.db), key)
	beforeRows := loadCheckAnomalies(t, f.db)
	beforeNotices := loadStandInNotices(t, f.db)
	beforePosition, hasPosition := checkFlowPosition(t, f.db, 1)
	beforeCalls := len(reader.callList())

	sentinel := errors.New("target unavailable read failed")
	reader.err = sentinel
	reader.intervals = []train.TargetUnavailableInterval{{Start: base.Add(1 * time.Minute), End: base.Add(10 * time.Minute)}}
	err := runTargetUnavailableCheck(t, f, base.Add(16*time.Minute), rs)
	if !errors.Is(err, sentinel) {
		t.Fatalf("check error = %v, want %v", err, sentinel)
	}
	if !strings.Contains(err.Error(), "reconcile: gathering target unavailable:") {
		t.Errorf("check error = %q, want gathering target unavailable wrapper", err.Error())
	}
	if calls := reader.callList(); len(calls) != beforeCalls+1 {
		t.Errorf("reader calls = %d, want %d", len(calls), beforeCalls+1)
	}
	if afterRows := loadCheckAnomalies(t, f.db); !reflect.DeepEqual(afterRows, beforeRows) {
		t.Errorf("anomalies changed after reader error: before %+v after %+v", beforeRows, afterRows)
	}
	if afterNotices := loadStandInNotices(t, f.db); !reflect.DeepEqual(afterNotices, beforeNotices) {
		t.Errorf("notices changed after reader error: before %+v after %+v", beforeNotices, afterNotices)
	}
	afterPosition, hasAfterPosition := checkFlowPosition(t, f.db, 1)
	if hasAfterPosition != hasPosition || !reflect.DeepEqual(afterPosition, beforePosition) {
		t.Errorf("flow position changed after reader error: before %+v after %+v", beforePosition, afterPosition)
	}

	t.Run("first check error creates no rows", func(t *testing.T) {
		t.Parallel()
		f := newTargetUnavailableCheckFixture(t, t1)
		seedApprovedTargetUnit(f, 10, base, 101)
		reader := &fakeTargetUnavailableReader{err: sentinel}
		f.svc.targetUnavailable = reader
		if err := runTargetUnavailableCheck(t, f, t1, rs); !errors.Is(err, sentinel) {
			t.Fatalf("check error = %v, want %v", err, sentinel)
		}
		if rows := loadCheckAnomalies(t, f.db); len(rows) != 0 {
			t.Errorf("anomalies = %+v, want none", rows)
		}
		if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
			t.Errorf("notices = %+v, want none", notices)
		}
	})
}

// TestTargetUnavailableNilReaderAndEmptySpans checks train disabled (nil
// reader) and empty recorded spans leave existing timing behavior unchanged.
func TestTargetUnavailableNilReaderAndEmptySpans(t *testing.T) {
	t.Parallel()

	base := checkBase
	const key = "approved/unit/boarded/owner/item/10"
	tExact := base.Add(10 * time.Minute)
	rs := targetUnavailableCheckRules(10 * time.Minute)
	cases := []struct {
		name   string
		reader *fakeTargetUnavailableReader
	}{
		{name: "nil reader"},
		{name: "empty spans", reader: &fakeTargetUnavailableReader{intervals: []train.TargetUnavailableInterval{}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newTargetUnavailableCheckFixture(t, tExact)
			seedApprovedTargetUnit(f, 10, base, 101)
			if tc.reader != nil {
				f.svc.targetUnavailable = tc.reader
			}
			if err := runTargetUnavailableCheck(t, f, tExact, rs); err != nil {
				t.Fatalf("check at exact limit: %v", err)
			}
			if rows := loadCheckAnomalies(t, f.db); len(rows) != 0 {
				t.Fatalf("anomalies at exact limit = %+v, want none", rows)
			}
			raisedAt := tExact.Add(time.Nanosecond)
			if err := runTargetUnavailableCheck(t, f, raisedAt, rs); err != nil {
				t.Fatalf("check over limit: %v", err)
			}
			row := requireOverdueRow(t, loadCheckAnomalies(t, f.db), key)
			want := "Unit 10 (example/app#7 Approved unit): 10 minutes passed since Approved without reaching Boarded; limit 10 minutes"
			if row.Text != want {
				t.Errorf("Text = %q\nwant %q", row.Text, want)
			}
			if basis := targetUnavailableRowBasis(t, row); basis != "from:"+base.UTC().Format(time.RFC3339Nano) {
				t.Errorf("basis = %q, want from %v", basis, base)
			}
			if notices := loadStandInNotices(t, f.db); len(notices) != 1 {
				t.Errorf("notices = %d, want 1", len(notices))
			}
		})
	}
}
