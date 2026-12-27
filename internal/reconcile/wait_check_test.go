package reconcile

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/hostload"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
	"github.com/wangzw/devflow/internal/session"
)

func waitCheckRules(t *testing.T, waits ...rules.Wait) *rules.Rules {
	t.Helper()
	r := checkEmptyRules(t)
	r.Waits = waits
	return r
}

func waitCheckDismiss(t *testing.T, f *checkFixture, id AnomalyID, at time.Time) {
	t.Helper()
	f.led.addDecisionFn = func(*gorm.DB, ledger.Decision) (ledger.DecisionID, error) {
		return 1, nil
	}
	err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		_, _, err := f.svc.dismiss(tx, session.SessionID(9), []AnomalyID{id}, "known", at)
		return err
	})
	if err != nil {
		t.Fatalf("dismiss anomaly %d: %v", id, err)
	}
}

func waitCheckRowByKey(t *testing.T, rows []anomalyRow, kind Kind, key string) anomalyRow {
	t.Helper()
	var matches []anomalyRow
	for _, row := range rows {
		if row.Kind == kind && row.Key == key {
			matches = append(matches, row)
		}
	}
	if len(matches) != 1 {
		t.Fatalf("rows for %s %q = %+v, want one", kind, key, matches)
	}
	return matches[0]
}

// TestCheckWaitConflictEnded checks conflict waits against ended waited items
// across projects, recipients, owner changes, single wait reading and clearing.
func TestCheckWaitConflictEnded(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 20 * time.Minute})
	f.addProject(1, "example/app")
	f.addProject(2, "other/app")
	f.led.putItem(ledger.Item{ID: 15, Project: 1, Kind: ledger.KindUnit, Issue: 44, Title: "Export to CSV", Status: ledger.EventCreated, Owner: 1, Assignee: 9})
	f.led.putItem(ledger.Item{ID: 12, Project: 2, Kind: ledger.KindUnit, Issue: 41, Title: "Landing work", Status: ledger.EventLanded, Ended: true, EndedAt: now.Add(-time.Hour), Owner: 5, Assignee: 6})
	f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
	wait := ledger.Wait{
		ID: 9, Project: 1, Item: 15, Kind: ledger.WaitConflict, WaitedItem: 12,
		Reason: "conflict", StartedAt: now.Add(-time.Hour), StartedBy: 3,
	}
	f.led.putWaits(wait)

	req := checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)}
	if err := f.svc.check(t.Context(), req); err != nil {
		t.Fatalf("check: %v", err)
	}

	waitCalls := gatherCallsByMethod(f.led.calls, "Waits")
	if len(waitCalls) != 1 {
		t.Fatalf("Waits calls = %+v, want one per check", waitCalls)
	}
	if waitCalls[0].WaitFilter.Project != 1 || waitCalls[0].WaitFilter.Open != nil {
		t.Errorf("Waits filter = %+v, want all waits of project 1", waitCalls[0].WaitFilter)
	}

	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 1 {
		t.Fatalf("anomalies = %d, want 1: %+v", len(rows), rows)
	}
	row := rows[0]
	wantText := "Wait 9 (Unit example/app#44, Export to CSV): waiting because of a conflict with Unit other/app#41 (Landing work), which has Landed"
	if row.Kind != KindWaitConflictEnded || row.Key != "wait/9" || row.ItemID == nil || *row.ItemID != 15 || row.Text != wantText {
		t.Errorf("anomaly = %+v, want wait-conflict-ended wait/9 item 15 text %q", row, wantText)
	}
	if row.RaisedAt == nil || !row.RaisedAt.Equal(now) || row.NotifiedAt == nil || !row.NotifiedAt.Equal(now) {
		t.Errorf("anomaly = %+v, want raised and notified at %v without grace", row, now)
	}

	notices := loadStandInNotices(t, f.db)
	if len(notices) != 1 {
		t.Fatalf("notices = %d, want 1: %+v", len(notices), notices)
	}
	if notices[0].ItemID != 15 || !reflect.DeepEqual(noticeRowRecipients(t, notices[0]), []session.SessionID{1, 3, 9}) {
		t.Errorf("notice item=%d recipients=%v, want item 15 and [1 3 9]", notices[0].ItemID, noticeRowRecipients(t, notices[0]))
	}

	current, err := f.svc.Current(f.db, []external.ProjectID{1}, nil)
	if err != nil {
		t.Fatalf("Current: %v", err)
	}
	if len(current) != 1 || !reflect.DeepEqual(current[0].Recipients, []session.SessionID{1, 3, 9}) {
		t.Errorf("Current = %+v, want recipients [1 3 9]", current)
	}
	f.led.putItem(ledger.Item{ID: 15, Project: 1, Kind: ledger.KindUnit, Issue: 44, Title: "Export to CSV", Status: ledger.EventCreated, Owner: 1, Assignee: 10})
	current, err = f.svc.Current(f.db, []external.ProjectID{1}, nil)
	if err != nil {
		t.Fatalf("Current after assignee change: %v", err)
	}
	if len(current) != 1 || !reflect.DeepEqual(current[0].Recipients, []session.SessionID{1, 3, 10}) {
		t.Errorf("Current after assignee change = %+v, want recipients [1 3 10]", current)
	}

	wait.EndedAt = now.Add(time.Minute)
	wait.EndedHow = "service"
	f.led.putWaits(wait)
	later := now.Add(2 * time.Minute)
	req.Now = later
	if checkErr := f.svc.check(t.Context(), req); checkErr != nil {
		t.Fatalf("second check: %v", checkErr)
	}
	after := loadCheckAnomalies(t, f.db)
	if len(after) != 1 || after[0].ID != row.ID || after[0].ClearedAt == nil || !after[0].ClearedAt.Equal(later) {
		t.Errorf("anomaly after wait ended = %+v, want original cleared at %v", after, later)
	}
	current, err = f.svc.Current(f.db, []external.ProjectID{1}, nil)
	if err != nil {
		t.Fatalf("Current after wait ended: %v", err)
	}
	if len(current) != 0 {
		t.Errorf("Current after wait ended = %+v, want none", current)
	}
	if got := len(loadStandInNotices(t, f.db)); got != 1 {
		t.Errorf("notices after wait ended = %d, want original 1", got)
	}
}

// TestCheckWaitConflictEndedWorkItemParent checks a conflict wait against a work
// item whose unit ended raises wait-conflict-ended. The work item stays
// unfinished so the conflict text names the parent unit, which also raises
// unit-work-items-open.
func TestCheckWaitConflictEndedWorkItemParent(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 20 * time.Minute})
	f.addProject(1, "example/app")
	f.led.putItem(ledger.Item{ID: 15, Project: 1, Kind: ledger.KindUnit, Issue: 45, Title: "Import from CSV", Status: ledger.EventCreated, Owner: 1, Assignee: 2})
	f.led.putItem(ledger.Item{ID: 16, Project: 1, Kind: ledger.KindUnit, Issue: 41, Title: "Landing work", Status: ledger.EventLanded, Ended: true, EndedAt: now.Add(-time.Hour), Owner: 5, Assignee: 6})
	f.led.putItem(ledger.Item{ID: 17, Parent: 16, Project: 1, Kind: ledger.KindWorkItem, Issue: 60, Title: "Work item", Status: ledger.EventStarted, Owner: 5})
	f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
	f.led.putWaits(ledger.Wait{
		ID: 10, Project: 1, Item: 15, Kind: ledger.WaitConflict, WaitedItem: 17,
		StartedAt: now.Add(-time.Hour), StartedBy: 3,
	})

	req := checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)}
	if err := f.svc.check(t.Context(), req); err != nil {
		t.Fatalf("check: %v", err)
	}
	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 2 {
		t.Fatalf("anomalies = %d, want 2: %+v", len(rows), rows)
	}
	row := waitCheckRowByKey(t, rows, KindWaitConflictEnded, "wait/10")
	want := "Wait 10 (Unit example/app#45, Import from CSV): waiting because of a conflict with Work item example/app#60 (Work item), whose Unit example/app#41 (Landing work) has Landed"
	if row.Text != want || row.RaisedAt == nil {
		t.Errorf("anomaly = %+v, want wait-conflict-ended raised with text %q", row, want)
	}
	open := waitCheckRowByKey(t, rows, KindUnitWorkItemsOpen, "item/16")
	if open.ItemID == nil || *open.ItemID != 16 {
		t.Errorf("open work items anomaly = %+v, want item 16", open)
	}
	for _, r := range rows {
		if r.Kind != KindWaitConflictEnded && r.Kind != KindUnitWorkItemsOpen {
			t.Errorf("unexpected anomaly = %+v", r)
		}
	}
}

// TestCheckWaitConflictEndedCrossProjectWorkItemParent checks gather loads the
// parent unit of a waited work item in another project and raises
// wait-conflict-ended only when that parent unit ended.
func TestCheckWaitConflictEndedCrossProjectWorkItemParent(t *testing.T) {
	t.Parallel()

	now := checkBase
	for _, tc := range []struct {
		name        string
		parentEnded bool
	}{
		{name: "parent unit ended", parentEnded: true},
		{name: "parent unit open", parentEnded: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 20 * time.Minute})
			f.addProject(1, "example/app")
			f.addProject(2, "other/app")
			f.led.putItem(ledger.Item{ID: 15, Project: 1, Kind: ledger.KindUnit, Issue: 45, Title: "Import from CSV", Status: ledger.EventCreated, Owner: 1, Assignee: 2})
			parent := ledger.Item{ID: 16, Project: 2, Kind: ledger.KindUnit, Issue: 41, Title: "Landing work", Status: ledger.EventStarted, Owner: 5, Assignee: 6}
			if tc.parentEnded {
				parent.Status = ledger.EventLanded
				parent.Ended = true
				parent.EndedAt = now.Add(-time.Hour)
			}
			f.led.putItem(parent)
			f.led.putItem(ledger.Item{ID: 17, Parent: 16, Project: 2, Kind: ledger.KindWorkItem, Issue: 60, Title: "Work item", Status: ledger.EventStarted, Owner: 5})
			f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
			f.led.putWaits(ledger.Wait{
				ID: 10, Project: 1, Item: 15, Kind: ledger.WaitConflict, WaitedItem: 17,
				Reason: "conflict", StartedAt: now.Add(-time.Hour), StartedBy: 3,
			})

			var gets []ledger.ItemID
			f.led.getFn = func(_ *gorm.DB, id ledger.ItemID) (ledger.Item, error) {
				gets = append(gets, id)
				f.led.mu.Lock()
				it, ok := f.led.items[id]
				f.led.mu.Unlock()
				if !ok {
					return ledger.Item{}, fmt.Errorf("item %d not found", id)
				}
				return it, nil
			}

			req := checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)}
			if err := f.svc.check(t.Context(), req); err != nil {
				t.Fatalf("check: %v", err)
			}
			if !slices.Contains(gets, ledger.ItemID(17)) || !slices.Contains(gets, ledger.ItemID(16)) {
				t.Errorf("ledger Get ids = %v, want waited work item 17 and its cross-project parent 16", gets)
			}
			rows := loadCheckAnomalies(t, f.db)
			if !tc.parentEnded {
				if len(rows) != 0 {
					t.Errorf("anomalies = %+v, want none while parent unit is open", rows)
				}
				return
			}
			if len(rows) != 1 {
				t.Fatalf("anomalies = %d, want 1: %+v", len(rows), rows)
			}
			row := rows[0]
			wantText := "Wait 10 (Unit example/app#45, Import from CSV): waiting because of a conflict with Work item other/app#60 (Work item), whose Unit other/app#41 (Landing work) has Landed"
			if row.Kind != KindWaitConflictEnded || row.Key != "wait/10" || row.ItemID == nil || *row.ItemID != 15 || row.Text != wantText {
				t.Errorf("anomaly = %+v, want wait-conflict-ended wait/10 item 15 text %q", row, wantText)
			}
			if row.RaisedAt == nil || !row.RaisedAt.Equal(now) || row.NotifiedAt == nil || !row.NotifiedAt.Equal(now) {
				t.Errorf("anomaly = %+v, want raised and notified at %v without grace", row, now)
			}

			notices := loadStandInNotices(t, f.db)
			if len(notices) != 1 {
				t.Fatalf("notices = %d, want 1: %+v", len(notices), notices)
			}
			if notices[0].ItemID != 15 || !reflect.DeepEqual(noticeRowRecipients(t, notices[0]), []session.SessionID{1, 2, 3}) {
				t.Errorf("notice item=%d recipients=%v, want item 15 and [1 2 3]", notices[0].ItemID, noticeRowRecipients(t, notices[0]))
			}
			current, err := f.svc.Current(f.db, []external.ProjectID{1}, nil)
			if err != nil {
				t.Fatalf("Current: %v", err)
			}
			if len(current) != 1 || !reflect.DeepEqual(current[0].Recipients, []session.SessionID{1, 2, 3}) {
				t.Errorf("Current = %+v, want one anomaly with recipients [1 2 3]", current)
			}
		})
	}
}

// TestCheckWaitLoadIdle checks load waits raised after continuous grace, shared
// InProgress calls, errors, work starting within grace, service gaps, and ended
// waits raising no wait anomalies.
func TestCheckWaitLoadIdle(t *testing.T) {
	t.Parallel()

	t.Run("grace, work starting and shared in progress", func(t *testing.T) {
		t.Parallel()
		now := checkBase
		f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 10 * time.Minute})
		f.addProject(1, "example/app")
		f.led.putItem(ledger.Item{ID: 15, Project: 1, Kind: ledger.KindUnit, Issue: 44, Title: "Export to CSV", Status: ledger.EventCreated, Owner: 1, Assignee: 2})
		f.led.putItem(ledger.Item{ID: 16, Project: 1, Kind: ledger.KindUnit, Issue: 45, Title: "Import from CSV", Status: ledger.EventCreated, Owner: 1, Assignee: 2})
		f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
		f.led.putWaits(
			ledger.Wait{ID: 1, Project: 1, Item: 15, Kind: ledger.WaitLoad, StartedAt: now.Add(-time.Hour), StartedBy: 3},
			ledger.Wait{ID: 2, Project: 1, Item: 16, Kind: ledger.WaitLoad, StartedAt: now.Add(-time.Hour), StartedBy: 3},
		)
		f.led.putInProgress(false)

		req := checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)}
		f.led.calls = nil
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("first check: %v", err)
		}
		if got := len(gatherCallsByMethod(f.led.calls, "Waits")); got != 1 {
			t.Errorf("Waits calls = %d, want 1", got)
		}
		if got := len(gatherCallsByMethod(f.led.calls, "InProgress")); got != 1 {
			t.Errorf("InProgress calls = %d, want 1 shared by both load waits", got)
		}
		since := now
		rows := loadCheckAnomalies(t, f.db)
		if len(rows) != 2 {
			t.Fatalf("watching rows = %d, want 2: %+v", len(rows), rows)
		}
		for _, row := range rows {
			if row.Kind != KindWaitLoadIdle || row.RaisedAt != nil || row.NotifiedAt != nil || !row.Since.Equal(since) {
				t.Errorf("watching row = %+v, want wait-load-idle watching since %v", row, since)
			}
		}
		if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
			t.Fatalf("notices during grace = %+v, want none", notices)
		}

		f.led.putInProgress(true)
		req.Now = now.Add(5 * time.Minute)
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("check with work in progress: %v", err)
		}
		if remaining := loadCheckAnomalies(t, f.db); len(remaining) != 0 {
			t.Errorf("rows after work started = %+v, want none", remaining)
		}

		f.led.putInProgress(false)
		req.Now = now.Add(6 * time.Minute)
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("check after work stopped: %v", err)
		}
		rows = loadCheckAnomalies(t, f.db)
		if len(rows) != 2 {
			t.Fatalf("rows after new idle period = %d, want 2: %+v", len(rows), rows)
		}
		for _, row := range rows {
			if !row.Since.Equal(req.Now) || row.RaisedAt != nil {
				t.Errorf("new watching row = %+v, want since %v", row, req.Now)
			}
		}

		req.Now = now.Add(15 * time.Minute)
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("check before grace elapsed: %v", err)
		}
		if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
			t.Fatalf("notices nine minutes after new watch = %+v, want none", notices)
		}

		f.led.calls = nil
		req.Now = now.Add(16 * time.Minute)
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("check at grace: %v", err)
		}
		if got := len(gatherCallsByMethod(f.led.calls, "Waits")); got != 1 {
			t.Errorf("Waits calls on raising check = %d, want 1", got)
		}
		if got := len(gatherCallsByMethod(f.led.calls, "InProgress")); got != 1 {
			t.Errorf("InProgress calls on raising check = %d, want 1", got)
		}
		rows = loadCheckAnomalies(t, f.db)
		if len(rows) != 2 {
			t.Fatalf("raised rows = %d, want 2: %+v", len(rows), rows)
		}
		for _, row := range rows {
			if row.RaisedAt == nil || !row.RaisedAt.Equal(req.Now) || row.NotifiedAt == nil || !row.NotifiedAt.Equal(req.Now) {
				t.Errorf("raised row = %+v, want raised and notified at %v", row, req.Now)
			}
		}
		notices := loadStandInNotices(t, f.db)
		if len(notices) != 1 {
			t.Fatalf("notices = %d, want one merged notice: %+v", len(notices), notices)
		}
		if notices[0].ItemID != 0 || !reflect.DeepEqual(noticeRowRecipients(t, notices[0]), []session.SessionID{1, 2, 3}) {
			t.Errorf("notice item=%d recipients=%v, want item 0 and [1 2 3]", notices[0].ItemID, noticeRowRecipients(t, notices[0]))
		}
		if ids := noticeRowDataIDs(t, notices[0]); len(ids) != 2 {
			t.Errorf("notice data ids = %v, want two", ids)
		}
	})

	t.Run("service gap restarts grace", func(t *testing.T) {
		t.Parallel()
		now := checkBase
		f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 10 * time.Minute})
		f.addProject(1, "example/app")
		f.led.putItem(ledger.Item{ID: 15, Project: 1, Kind: ledger.KindUnit, Issue: 44, Title: "Export to CSV", Status: ledger.EventCreated, Owner: 1, Assignee: 2})
		f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
		f.led.putWaits(ledger.Wait{ID: 3, Project: 1, Item: 15, Kind: ledger.WaitLoad, StartedAt: now.Add(-time.Hour), StartedBy: 3})
		f.led.putInProgress(false)

		req := checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)}
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("first check: %v", err)
		}
		gap := gapRow{From: now.Add(5 * time.Minute), To: now.Add(30 * time.Minute)}
		if err := f.db.Create(&gap).Error; err != nil {
			t.Fatalf("insert gap: %v", err)
		}
		req.Now = now.Add(35 * time.Minute)
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("check five minutes after gap: %v", err)
		}
		rows := loadCheckAnomalies(t, f.db)
		if len(rows) != 1 || rows[0].RaisedAt != nil || !rows[0].Since.Equal(now) {
			t.Fatalf("row after gap = %+v, want still watching since %v", rows, now)
		}
		req.Now = now.Add(40 * time.Minute)
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("check ten minutes after gap: %v", err)
		}
		rows = loadCheckAnomalies(t, f.db)
		if len(rows) != 1 || rows[0].RaisedAt == nil || !rows[0].RaisedAt.Equal(req.Now) {
			t.Errorf("row ten minutes after gap = %+v, want raised at %v", rows, req.Now)
		}
	})

	t.Run("in progress error propagates", func(t *testing.T) {
		t.Parallel()
		now := checkBase
		f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 10 * time.Minute})
		f.addProject(1, "example/app")
		f.led.putItem(ledger.Item{ID: 15, Project: 1, Kind: ledger.KindUnit, Issue: 44, Title: "Export to CSV", Status: ledger.EventCreated, Owner: 1, Assignee: 2})
		f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
		f.led.putWaits(ledger.Wait{ID: 4, Project: 1, Item: 15, Kind: ledger.WaitLoad, StartedAt: now.Add(-time.Hour), StartedBy: 3})
		sentinel := errors.New("progress unavailable")
		f.led.failOn("InProgress", sentinel)

		err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)})
		if !errors.Is(err, sentinel) {
			t.Fatalf("check error = %v, want %v", err, sentinel)
		}
		if rows := loadCheckAnomalies(t, f.db); len(rows) != 0 {
			t.Errorf("anomalies after InProgress error = %+v, want none", rows)
		}
		if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
			t.Errorf("notices after InProgress error = %+v, want none", notices)
		}
	})

	t.Run("waits error propagates", func(t *testing.T) {
		t.Parallel()
		now := checkBase
		f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 10 * time.Minute})
		f.addProject(1, "example/app")
		f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
		sentinel := errors.New("waits unavailable")
		f.led.failOn("Waits", sentinel)

		err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)})
		if !errors.Is(err, sentinel) {
			t.Fatalf("check error = %v, want %v", err, sentinel)
		}
		if rows := loadCheckAnomalies(t, f.db); len(rows) != 0 {
			t.Errorf("anomalies after Waits error = %+v, want none", rows)
		}
	})

	t.Run("ended waits raise no wait anomalies", func(t *testing.T) {
		t.Parallel()
		now := checkBase
		f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 0})
		f.addProject(1, "example/app")
		f.led.putItem(ledger.Item{ID: 15, Project: 1, Kind: ledger.KindUnit, Issue: 44, Title: "Export to CSV", Status: ledger.EventCreated, Owner: 1, Assignee: 2})
		f.led.putItem(ledger.Item{ID: 16, Project: 1, Kind: ledger.KindUnit, Issue: 41, Title: "Landing work", Status: ledger.EventLanded, Ended: true, EndedAt: now.Add(-time.Hour), Owner: 5, Assignee: 6})
		f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
		f.led.putInProgress(false)
		ended := now.Add(-time.Minute)
		f.led.putWaits(
			ledger.Wait{ID: 5, Project: 1, Item: 15, Kind: ledger.WaitLoad, StartedAt: now.Add(-8 * time.Hour), StartedBy: 3, EndedAt: ended, EndedHow: "service"},
			ledger.Wait{ID: 6, Project: 1, Item: 15, Kind: ledger.WaitConflict, WaitedItem: 16, StartedAt: now.Add(-30 * time.Hour), StartedBy: 3, EndedAt: ended, EndedBy: 3, EndedHow: "self"},
			ledger.Wait{ID: 7, Project: 1, Item: 15, Kind: ledger.WaitAnswer, WaitedSession: 4, StartedAt: now.Add(-3 * time.Hour), StartedBy: 3, EndedAt: ended, EndedBy: 4, EndedHow: "other"},
		)
		r := waitCheckRules(t,
			rules.Wait{Kind: ledger.WaitAnswer, Limit: 2 * time.Hour},
			rules.Wait{Kind: ledger.WaitConflict, Limit: 24 * time.Hour},
			rules.Wait{Kind: ledger.WaitLoad, Limit: 6 * time.Hour},
		)

		f.led.calls = nil
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: r}); err != nil {
			t.Fatalf("check: %v", err)
		}
		if got := len(gatherCallsByMethod(f.led.calls, "Waits")); got != 1 {
			t.Errorf("Waits calls = %d, want 1", got)
		}
		if got := len(gatherCallsByMethod(f.led.calls, "InProgress")); got != 0 {
			t.Errorf("InProgress calls = %d, want none when the only load wait has ended", got)
		}
		for _, row := range loadCheckAnomalies(t, f.db) {
			if isWaitKind(row.Kind) {
				t.Errorf("wait anomaly for an ended wait: %+v", row)
			}
		}
	})
}

// TestCheckWaitLoadIdleThresholds checks an idle-machine sample raises
// wait-load-idle after continuous grace while work is in progress and clears
// the anomaly once the sample rises above the thresholds.
func TestCheckWaitLoadIdleThresholds(t *testing.T) {
	t.Parallel()

	now := checkBase
	sampler := &hostload.Fixed{Value: hostload.Sample{Load1: 3.20, CPUs: 128, MemAvailableRatio: 0.91}}
	f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 10 * time.Minute, HostLoad: sampler})
	f.addProject(1, "example/app")
	f.led.putItem(ledger.Item{ID: 15, Project: 1, Kind: ledger.KindUnit, Issue: 44, Title: "Export to CSV", Status: ledger.EventCreated, Owner: 1, Assignee: 2})
	f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
	f.led.putWaits(ledger.Wait{ID: 1, Project: 1, Item: 15, Kind: ledger.WaitLoad, StartedAt: now.Add(-time.Hour), StartedBy: 3})
	f.led.putInProgress(true)
	r := waitCheckRules(t, rules.Wait{Kind: ledger.WaitLoad, Limit: 6 * time.Hour, IdleLoad: 0.5, IdleMemory: 0.25})

	req := checkRequest{Project: 1, Now: now, Rules: r}
	if err := f.svc.check(t.Context(), req); err != nil {
		t.Fatalf("first check: %v", err)
	}
	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 1 {
		t.Fatalf("watching rows = %d, want 1: %+v", len(rows), rows)
	}
	if rows[0].Kind != KindWaitLoadIdle || rows[0].Key != "wait/1" || rows[0].RaisedAt != nil || rows[0].NotifiedAt != nil || !rows[0].Since.Equal(now) {
		t.Errorf("watching row = %+v, want wait-load-idle watching since %v", rows[0], now)
	}
	if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
		t.Fatalf("notices during grace = %+v, want none", notices)
	}

	req.Now = now.Add(5 * time.Minute)
	if err := f.svc.check(t.Context(), req); err != nil {
		t.Fatalf("check within grace: %v", err)
	}
	rows = loadCheckAnomalies(t, f.db)
	if len(rows) != 1 || rows[0].RaisedAt != nil || !rows[0].Since.Equal(now) {
		t.Errorf("row within grace = %+v, want still watching since %v", rows, now)
	}
	if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
		t.Fatalf("notices within grace = %+v, want none", notices)
	}

	req.Now = now.Add(10 * time.Minute)
	if err := f.svc.check(t.Context(), req); err != nil {
		t.Fatalf("check at grace: %v", err)
	}
	rows = loadCheckAnomalies(t, f.db)
	if len(rows) != 1 {
		t.Fatalf("raised rows = %d, want 1: %+v", len(rows), rows)
	}
	wantText := "Wait 1 (Unit example/app#44, Export to CSV): waiting for local load while the machine is idle: 1-minute load 3.20 on 128 CPUs, 91% of memory available"
	row := rows[0]
	if row.RaisedAt == nil || !row.RaisedAt.Equal(req.Now) || row.NotifiedAt == nil || !row.NotifiedAt.Equal(req.Now) || row.Text != wantText {
		t.Errorf("raised row = %+v, want raised and notified at %v with text %q", row, req.Now, wantText)
	}
	notices := loadStandInNotices(t, f.db)
	if len(notices) != 1 {
		t.Fatalf("notices = %d, want 1: %+v", len(notices), notices)
	}
	if notices[0].ItemID != 15 || !reflect.DeepEqual(noticeRowRecipients(t, notices[0]), []session.SessionID{1, 2, 3}) {
		t.Errorf("notice item=%d recipients=%v, want item 15 and [1 2 3]", notices[0].ItemID, noticeRowRecipients(t, notices[0]))
	}

	sampler.Value = hostload.Sample{Load1: 80, CPUs: 128, MemAvailableRatio: 0.91}
	req.Now = now.Add(11 * time.Minute)
	if err := f.svc.check(t.Context(), req); err != nil {
		t.Fatalf("check with busy machine: %v", err)
	}
	rows = loadCheckAnomalies(t, f.db)
	if len(rows) != 1 || rows[0].ID != row.ID || rows[0].ClearedAt == nil || !rows[0].ClearedAt.Equal(req.Now) {
		t.Errorf("rows after load rose = %+v, want original cleared at %v", rows, req.Now)
	}
	current, err := f.svc.Current(f.db, []external.ProjectID{1}, nil)
	if err != nil {
		t.Fatalf("Current: %v", err)
	}
	if len(current) != 0 {
		t.Errorf("Current after load rose = %+v, want none", current)
	}
	if got := len(loadStandInNotices(t, f.db)); got != 1 {
		t.Errorf("notices after load rose = %d, want original 1", got)
	}
}

// TestCheckWaitLoadIdleUnsupportedSampler checks that an unsupported sampler
// keeps the in-progress condition and deletes the watching row instead of
// freezing it.
func TestCheckWaitLoadIdleUnsupportedSampler(t *testing.T) {
	t.Parallel()

	now := checkBase
	sampler := &hostload.Fixed{Value: hostload.Sample{Load1: 3.20, CPUs: 128, MemAvailableRatio: 0.91}}
	f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 10 * time.Minute, HostLoad: sampler})
	f.addProject(1, "example/app")
	f.led.putItem(ledger.Item{ID: 15, Project: 1, Kind: ledger.KindUnit, Issue: 44, Title: "Export to CSV", Status: ledger.EventCreated, Owner: 1, Assignee: 2})
	f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
	f.led.putWaits(ledger.Wait{ID: 1, Project: 1, Item: 15, Kind: ledger.WaitLoad, StartedAt: now.Add(-time.Hour), StartedBy: 3})
	f.led.putInProgress(true)
	r := waitCheckRules(t, rules.Wait{Kind: ledger.WaitLoad, Limit: 6 * time.Hour, IdleLoad: 0.5, IdleMemory: 0.25})

	req := checkRequest{Project: 1, Now: now, Rules: r}
	if err := f.svc.check(t.Context(), req); err != nil {
		t.Fatalf("first check: %v", err)
	}
	if rows := loadCheckAnomalies(t, f.db); len(rows) != 1 {
		t.Fatalf("watching rows = %d, want 1: %+v", len(rows), rows)
	}

	sampler.Err = hostload.ErrUnsupported
	req.Now = now.Add(time.Minute)
	if err := f.svc.check(t.Context(), req); err != nil {
		t.Fatalf("check with unsupported sampler: %v", err)
	}
	if rows := loadCheckAnomalies(t, f.db); len(rows) != 0 {
		t.Errorf("rows with unsupported sampler = %+v, want the watching row deleted", rows)
	}
	if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
		t.Errorf("notices with unsupported sampler = %+v, want none", notices)
	}
}

// TestCheckWaitOverdue checks wait limits, recipients, item-less answer waits,
// dismissal restarts and starting time vs occurred time and service gaps.
func TestCheckWaitOverdue(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 20 * time.Minute})
	f.addProject(1, "example/app")
	f.led.putItem(ledger.Item{ID: 15, Project: 1, Kind: ledger.KindUnit, Issue: 44, Title: "Export to CSV", Status: ledger.EventCreated, Owner: 1, Assignee: 2})
	f.led.putItem(ledger.Item{ID: 16, Project: 1, Kind: ledger.KindUnit, Issue: 45, Title: "Import from CSV", Status: ledger.EventCreated, Owner: 1, Assignee: 2})
	f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
	f.led.putInProgress(true)
	r := waitCheckRules(t,
		rules.Wait{Kind: ledger.WaitAnswer, Limit: 2 * time.Hour},
		rules.Wait{Kind: ledger.WaitConflict, Limit: 24 * time.Hour},
		rules.Wait{Kind: ledger.WaitLoad, Limit: 6 * time.Hour},
	)
	f.led.putWaits(
		ledger.Wait{ID: 8, Project: 1, Kind: ledger.WaitAnswer, WaitedSession: 5, StartedAt: now.Add(-2*time.Hour - 5*time.Minute), StartedBy: 3},
		ledger.Wait{ID: 9, Project: 1, Item: 15, Kind: ledger.WaitAnswer, WaitedSession: 4, StartedAt: now.Add(-2*time.Hour - time.Minute), StartOccurredAt: now.Add(-10 * time.Minute), StartedBy: 3},
		ledger.Wait{ID: 10, Project: 1, Item: 16, Kind: ledger.WaitConflict, WaitedItem: 15, StartedAt: now.Add(-time.Hour), StartedBy: 3},
		ledger.Wait{ID: 11, Project: 1, Item: 16, Kind: ledger.WaitLoad, StartedAt: now.Add(-6*time.Hour - time.Minute), StartedBy: 3},
		ledger.Wait{ID: 12, Project: 1, Item: 16, Kind: ledger.WaitExternal, StartedAt: now.Add(-10 * time.Hour), StartedBy: 3},
		ledger.Wait{ID: 13, Project: 1, Item: 15, Kind: ledger.WaitLoad, StartedAt: now.Add(-time.Minute), StartOccurredAt: now.Add(-10 * time.Hour), StartedBy: 3},
		ledger.Wait{ID: 14, Project: 1, Item: 15, Kind: ledger.WaitAnswer, WaitedSession: 4, StartedAt: now.Add(-3 * time.Hour), StartedBy: 3, EndedAt: now.Add(-time.Hour), EndedBy: 3, EndedHow: "self"},
	)

	req := checkRequest{Project: 1, Now: now, Rules: r}
	f.led.calls = nil
	if err := f.svc.check(t.Context(), req); err != nil {
		t.Fatalf("check: %v", err)
	}
	if got := len(gatherCallsByMethod(f.led.calls, "Waits")); got != 1 {
		t.Errorf("Waits calls = %d, want 1", got)
	}
	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 3 {
		t.Fatalf("anomalies = %d, want 3: %+v", len(rows), rows)
	}
	row8 := waitCheckRowByKey(t, rows, KindWaitOverdue, "wait/8")
	if row8.ItemID != nil || row8.Text != "Wait 8: waiting for an answer for 2 hours 5 minutes; limit 2 hours" || row8.RaisedAt == nil || !row8.RaisedAt.Equal(now) {
		t.Errorf("item-less answer row = %+v, want project-only raised now", row8)
	}
	row9 := waitCheckRowByKey(t, rows, KindWaitOverdue, "wait/9")
	want9 := "Wait 9 (Unit example/app#44, Export to CSV): waiting for an answer for 2 hours 1 minute; limit 2 hours"
	if row9.ItemID == nil || *row9.ItemID != 15 || row9.Text != want9 || row9.RaisedAt == nil || !row9.RaisedAt.Equal(now) {
		t.Errorf("item answer row = %+v, want item 15 text %q raised now", row9, want9)
	}
	row11 := waitCheckRowByKey(t, rows, KindWaitOverdue, "wait/11")
	want11 := "Wait 11 (Unit example/app#45, Import from CSV): waiting for local load for 6 hours 1 minute; limit 6 hours"
	if row11.ItemID == nil || *row11.ItemID != 16 || row11.Text != want11 || row11.RaisedAt == nil || !row11.RaisedAt.Equal(now) {
		t.Errorf("load overdue row = %+v, want item 16 text %q", row11, want11)
	}
	for _, key := range []string{"wait/10", "wait/12", "wait/13", "wait/14"} {
		for _, row := range rows {
			if row.Key == key {
				t.Errorf("unexpected row for %s: %+v", key, row)
			}
		}
	}

	notices := loadStandInNotices(t, f.db)
	if len(notices) != 3 {
		t.Fatalf("notices = %d, want 3: %+v", len(notices), notices)
	}
	byRecipients := make(map[string]standInNoticeRow, len(notices))
	for _, notice := range notices {
		byRecipients[recipientsKey(noticeRowRecipients(t, notice))] = notice
	}
	notice8, ok := byRecipients[recipientsKey([]session.SessionID{3, 5})]
	if !ok || notice8.ItemID != 0 {
		t.Errorf("item-less notice = %+v (found=%v), want item 0 recipients [3 5]", notice8, ok)
	}
	notice9, ok := byRecipients[recipientsKey([]session.SessionID{1, 2, 3, 4})]
	if !ok || notice9.ItemID != 15 {
		t.Errorf("answer notice = %+v (found=%v), want item 15 recipients [1 2 3 4]", notice9, ok)
	}
	notice11, ok := byRecipients[recipientsKey([]session.SessionID{1, 2, 3})]
	if !ok || notice11.ItemID != 16 {
		t.Errorf("load notice = %+v (found=%v), want item 16 recipients [1 2 3]", notice11, ok)
	}

	current, err := f.svc.Current(f.db, []external.ProjectID{1}, nil)
	if err != nil {
		t.Fatalf("Current: %v", err)
	}
	if len(current) != 3 {
		t.Fatalf("Current = %d anomalies, want 3", len(current))
	}
	byID := make(map[AnomalyID]Anomaly, len(current))
	for _, anomaly := range current {
		byID[anomaly.ID] = anomaly
	}
	if got := byID[row8.ID].Recipients; !reflect.DeepEqual(got, []session.SessionID{3, 5}) {
		t.Errorf("item-less Current recipients = %v, want [3 5]", got)
	}
	if got := byID[row9.ID].Recipients; !reflect.DeepEqual(got, []session.SessionID{1, 2, 3, 4}) {
		t.Errorf("answer Current recipients = %v, want [1 2 3 4]", got)
	}

	dismissAt := now.Add(30 * time.Minute)
	waitCheckDismiss(t, f, row9.ID, dismissAt)
	f.led.putItem(ledger.Item{ID: 15, Project: 1, Kind: ledger.KindUnit, Issue: 44, Title: "Export to CSV", Status: ledger.EventCreated, Owner: 7, Assignee: 8})

	req.Now = dismissAt.Add(2 * time.Hour)
	if err := f.svc.check(t.Context(), req); err != nil {
		t.Fatalf("check at limit after dismissal: %v", err)
	}
	rows = loadCheckAnomalies(t, f.db)
	kept := waitCheckRowByKey(t, rows, KindWaitOverdue, "wait/9")
	if kept.ID != row9.ID || kept.DismissedAt == nil || kept.ClearedAt != nil {
		t.Errorf("dismissed wait/9 row at limit = %+v, want unchanged dismissed row", kept)
	}
	if got := len(loadStandInNotices(t, f.db)); got != 3 {
		t.Errorf("notices at limit after dismissal = %d, want 3", got)
	}

	f.led.calls = nil
	req.Now = dismissAt.Add(2*time.Hour + time.Minute)
	if err := f.svc.check(t.Context(), req); err != nil {
		t.Fatalf("check past limit after dismissal: %v", err)
	}
	if got := len(gatherCallsByMethod(f.led.calls, "Waits")); got != 1 {
		t.Errorf("Waits calls on re-raise check = %d, want 1", got)
	}
	rows = loadCheckAnomalies(t, f.db)
	var old *anomalyRow
	var reRaised *anomalyRow
	for i := range rows {
		row := rows[i]
		if row.ID == row9.ID {
			old = &row
			continue
		}
		if row.Kind == KindWaitOverdue && row.Key == "wait/9" && row.ClearedAt == nil {
			reRaised = &row
		}
	}
	if old == nil || old.ClearedAt == nil || !old.ClearedAt.Equal(req.Now) {
		t.Errorf("old dismissed row = %+v, want cleared at %v", old, req.Now)
	}
	if reRaised == nil {
		t.Fatalf("no re-raised wait/9 row in %+v", rows)
	}
	if reRaised.RaisedAt == nil || !reRaised.RaisedAt.Equal(req.Now) || reRaised.Text != want9 {
		t.Errorf("re-raised row = %+v, want raised at %v text %q", *reRaised, req.Now, want9)
	}
	notices = loadStandInNotices(t, f.db)
	if len(notices) != 4 {
		t.Fatalf("notices after re-raise = %d, want 4: %+v", len(notices), notices)
	}
	last := notices[len(notices)-1]
	if last.ItemID != 15 || !reflect.DeepEqual(noticeRowRecipients(t, last), []session.SessionID{3, 4, 7, 8}) {
		t.Errorf("re-raise notice item=%d recipients=%v, want item 15 and [3 4 7 8]", last.ItemID, noticeRowRecipients(t, last))
	}
	if ids := noticeRowDataIDs(t, last); !reflect.DeepEqual(ids, []int64{int64(reRaised.ID)}) {
		t.Errorf("re-raise notice data ids = %v, want [%d]", ids, reRaised.ID)
	}
}

// TestCheckWaitOverdueClearsWhenWaitEnds checks an overdue anomaly disappears
// on the next check after the wait record ends.
func TestCheckWaitOverdueClearsWhenWaitEnds(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 20 * time.Minute})
	f.addProject(1, "example/app")
	f.led.putItem(ledger.Item{ID: 15, Project: 1, Kind: ledger.KindUnit, Issue: 44, Title: "Export to CSV", Status: ledger.EventCreated, Owner: 1, Assignee: 2})
	f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
	wait := ledger.Wait{ID: 25, Project: 1, Item: 15, Kind: ledger.WaitAnswer, WaitedSession: 4, StartedAt: now.Add(-3 * time.Hour), StartedBy: 3}
	f.led.putWaits(wait)
	req := checkRequest{Project: 1, Now: now, Rules: waitCheckRules(t, rules.Wait{Kind: ledger.WaitAnswer, Limit: 2 * time.Hour})}
	if err := f.svc.check(t.Context(), req); err != nil {
		t.Fatalf("first check: %v", err)
	}
	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 1 || rows[0].Kind != KindWaitOverdue || rows[0].Key != "wait/25" {
		t.Fatalf("anomalies = %+v, want one wait-overdue wait/25", rows)
	}

	wait.EndedAt = now.Add(time.Minute)
	wait.EndedHow = "service"
	f.led.putWaits(wait)
	later := now.Add(2 * time.Minute)
	req.Now = later
	if err := f.svc.check(t.Context(), req); err != nil {
		t.Fatalf("second check: %v", err)
	}
	after := loadCheckAnomalies(t, f.db)
	if len(after) != 1 || after[0].ID != rows[0].ID || after[0].ClearedAt == nil || !after[0].ClearedAt.Equal(later) {
		t.Errorf("anomaly after wait ended = %+v, want original cleared at %v", after, later)
	}
	current, err := f.svc.Current(f.db, []external.ProjectID{1}, nil)
	if err != nil {
		t.Fatalf("Current: %v", err)
	}
	if len(current) != 0 {
		t.Errorf("Current after wait ended = %+v, want none", current)
	}
}

// TestCheckWaitOverdueGapsAndOccurredTime checks gaps are subtracted and the
// recorded start time, not start_occurred_at, starts the limit.
func TestCheckWaitOverdueGapsAndOccurredTime(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := newCheckFixture(t, now, Options{Interval: 0, Grace: 20 * time.Minute})
	f.addProject(1, "example/app")
	f.led.putItem(ledger.Item{ID: 15, Project: 1, Kind: ledger.KindUnit, Issue: 44, Title: "Export to CSV", Status: ledger.EventCreated, Owner: 1, Assignee: 2})
	f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
	f.led.putInProgress(true)
	f.led.putWaits(
		ledger.Wait{ID: 20, Project: 1, Item: 15, Kind: ledger.WaitAnswer, WaitedSession: 4, StartedAt: now.Add(-4 * time.Hour), StartOccurredAt: now.Add(-5 * time.Hour), StartedBy: 3},
		ledger.Wait{ID: 21, Project: 1, Item: 15, Kind: ledger.WaitAnswer, WaitedSession: 4, StartedAt: now.Add(-time.Hour), StartOccurredAt: now.Add(-10 * time.Hour), StartedBy: 3},
	)
	gap := gapRow{From: now.Add(-3 * time.Hour), To: now.Add(-150 * time.Minute)}
	if err := f.db.Create(&gap).Error; err != nil {
		t.Fatalf("insert gap: %v", err)
	}

	req := checkRequest{Project: 1, Now: now, Rules: waitCheckRules(t, rules.Wait{Kind: ledger.WaitAnswer, Limit: 2 * time.Hour})}
	if err := f.svc.check(t.Context(), req); err != nil {
		t.Fatalf("check: %v", err)
	}
	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 1 {
		t.Fatalf("anomalies = %d, want 1: %+v", len(rows), rows)
	}
	want := "Wait 20 (Unit example/app#44, Export to CSV): waiting for an answer for 3 hours 30 minutes; limit 2 hours"
	if rows[0].Key != "wait/20" || rows[0].Text != want {
		t.Errorf("anomaly = %+v, want key wait/20 text %q", rows[0], want)
	}
}

// TestCheckWaitDismissalsNeverRepeat checks conflict-ended and load-idle
// anomalies are not raised again after dismissal for the same wait record,
// while a new wait record is checked.
func TestCheckWaitDismissalsNeverRepeat(t *testing.T) {
	t.Parallel()

	t.Run("conflict ended", func(t *testing.T) {
		t.Parallel()
		now := checkBase
		f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 20 * time.Minute})
		f.addProject(1, "example/app")
		f.led.putItem(ledger.Item{ID: 15, Project: 1, Kind: ledger.KindUnit, Issue: 44, Title: "Export to CSV", Status: ledger.EventCreated, Owner: 1, Assignee: 2})
		f.led.putItem(ledger.Item{ID: 16, Project: 1, Kind: ledger.KindUnit, Issue: 41, Title: "Landing work", Status: ledger.EventLanded, Ended: true, EndedAt: now.Add(-time.Hour), Owner: 5, Assignee: 6})
		f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
		first := ledger.Wait{ID: 9, Project: 1, Item: 15, Kind: ledger.WaitConflict, WaitedItem: 16, StartedAt: now.Add(-time.Hour), StartedBy: 3}
		f.led.putWaits(first)
		req := checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)}
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("first check: %v", err)
		}
		rows := loadCheckAnomalies(t, f.db)
		waitCheckRowByKey(t, rows, KindWaitConflictEnded, "wait/9")
		waitCheckDismiss(t, f, rows[0].ID, now)

		req.Now = now.Add(time.Minute)
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("check after dismissal: %v", err)
		}
		rows = loadCheckAnomalies(t, f.db)
		if len(rows) != 1 || rows[0].DismissedAt == nil || rows[0].ClearedAt != nil {
			t.Fatalf("rows after dismissal = %+v, want one dismissed row", rows)
		}
		if got := len(loadStandInNotices(t, f.db)); got != 1 {
			t.Errorf("notices after dismissal = %d, want 1", got)
		}

		second := ledger.Wait{ID: 10, Project: 1, Item: 15, Kind: ledger.WaitConflict, WaitedItem: 16, StartedAt: now.Add(-time.Hour), StartedBy: 3}
		f.led.putWaits(first, second)
		req.Now = now.Add(2 * time.Minute)
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("check with new wait: %v", err)
		}
		rows = loadCheckAnomalies(t, f.db)
		if len(rows) != 2 {
			t.Fatalf("rows with new wait = %d, want 2: %+v", len(rows), rows)
		}
		newRow := waitCheckRowByKey(t, rows, KindWaitConflictEnded, "wait/10")
		if newRow.RaisedAt == nil || !newRow.RaisedAt.Equal(req.Now) || newRow.DismissedAt != nil {
			t.Errorf("new wait row = %+v, want raised at %v", newRow, req.Now)
		}
		if got := len(loadStandInNotices(t, f.db)); got != 2 {
			t.Errorf("notices after new wait = %d, want 2", got)
		}
	})

	t.Run("load idle", func(t *testing.T) {
		t.Parallel()
		now := checkBase
		f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 5 * time.Minute})
		f.addProject(1, "example/app")
		f.led.putItem(ledger.Item{ID: 15, Project: 1, Kind: ledger.KindUnit, Issue: 44, Title: "Export to CSV", Status: ledger.EventCreated, Owner: 1, Assignee: 2})
		f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
		f.led.putInProgress(false)
		first := ledger.Wait{ID: 1, Project: 1, Item: 15, Kind: ledger.WaitLoad, StartedAt: now.Add(-time.Hour), StartedBy: 3}
		f.led.putWaits(first)
		req := checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)}
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("watching check: %v", err)
		}
		req.Now = now.Add(5 * time.Minute)
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("raising check: %v", err)
		}
		rows := loadCheckAnomalies(t, f.db)
		if len(rows) != 1 {
			t.Fatalf("rows = %+v, want one", rows)
		}
		raisedAt := req.Now
		waitCheckDismiss(t, f, rows[0].ID, raisedAt)

		req.Now = now.Add(6 * time.Minute)
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("check after dismissal: %v", err)
		}
		rows = loadCheckAnomalies(t, f.db)
		if len(rows) != 1 || rows[0].DismissedAt == nil || rows[0].ClearedAt != nil {
			t.Fatalf("rows after dismissal = %+v, want one dismissed row", rows)
		}

		second := ledger.Wait{ID: 2, Project: 1, Item: 15, Kind: ledger.WaitLoad, StartedAt: now.Add(-time.Hour), StartedBy: 3}
		f.led.putWaits(first, second)
		req.Now = now.Add(7 * time.Minute)
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("check with second wait: %v", err)
		}
		req.Now = now.Add(12 * time.Minute)
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("check second wait grace: %v", err)
		}
		rows = loadCheckAnomalies(t, f.db)
		if len(rows) != 2 {
			t.Fatalf("rows = %d, want 2: %+v", len(rows), rows)
		}
		newRow := waitCheckRowByKey(t, rows, KindWaitLoadIdle, "wait/2")
		if newRow.RaisedAt == nil || !newRow.RaisedAt.Equal(now.Add(12*time.Minute)) {
			t.Errorf("second wait row = %+v, want raised at %v", newRow, now.Add(12*time.Minute))
		}
		old := waitCheckRowByKey(t, rows, KindWaitLoadIdle, "wait/1")
		if old.DismissedAt == nil || old.ClearedAt != nil {
			t.Errorf("first wait row = %+v, want still dismissed", old)
		}
	})
}

// TestCheckWaitInvalidRulesAndMissingWaits checks invalid rules freeze only
// wait-overdue while conflict-ended and load-idle run, and valid rules without
// waits do not check overdue waits.
func TestCheckWaitInvalidRulesAndMissingWaits(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 0})
	f.addProject(1, "example/app")
	f.led.putItem(ledger.Item{ID: 15, Project: 1, Kind: ledger.KindUnit, Issue: 44, Title: "Export to CSV", Status: ledger.EventCreated, Owner: 1, Assignee: 2})
	f.led.putItem(ledger.Item{ID: 16, Project: 1, Kind: ledger.KindUnit, Issue: 41, Title: "Landing work", Status: ledger.EventLanded, Ended: true, EndedAt: now.Add(-time.Hour), Owner: 5, Assignee: 6})
	f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
	f.led.putInProgress(false)
	overdueStart := now.Add(-3 * time.Hour)
	f.led.putWaits(
		ledger.Wait{ID: 8, Project: 1, Kind: ledger.WaitAnswer, WaitedSession: 5, StartedAt: overdueStart, StartedBy: 3},
		ledger.Wait{ID: 9, Project: 1, Item: 15, Kind: ledger.WaitLoad, StartedAt: now.Add(-time.Hour), StartedBy: 3},
		ledger.Wait{ID: 10, Project: 1, Item: 15, Kind: ledger.WaitConflict, WaitedItem: 16, StartedAt: now.Add(-time.Hour), StartedBy: 3},
	)
	raisedAt := now.Add(-2 * time.Hour)
	notifiedAt := now.Add(-time.Hour - 59*time.Minute)
	existing := anomalyRow{
		ProjectID: 1, Kind: KindWaitOverdue, Key: "wait/8", Since: now.Add(-2 * time.Hour), Text: "old overdue",
		Tell: listTestTell(t), Basis: listTestBasis(t, "from:"+overdueStart.UTC().Format(time.RFC3339Nano)),
		RaisedAt: &raisedAt, NotifiedAt: &notifiedAt,
	}
	if err := f.db.Create(&existing).Error; err != nil {
		t.Fatalf("insert existing wait-overdue row: %v", err)
	}

	problem := "rules.yaml line 1: invalid"
	req := checkRequest{Project: 1, Now: now, Rules: nil, RulesProblem: problem}
	if err := f.svc.check(t.Context(), req); err != nil {
		t.Fatalf("check with invalid rules: %v", err)
	}
	rows := loadCheckAnomalies(t, f.db)
	kept := waitCheckRowByKey(t, rows, KindWaitOverdue, "wait/8")
	if kept.ID != existing.ID || kept.ClearedAt != nil || kept.Text != existing.Text || kept.Basis != existing.Basis || kept.RaisedAt == nil || !kept.RaisedAt.Equal(raisedAt) {
		t.Errorf("frozen wait-overdue row = %+v, want unchanged %+v", kept, existing)
	}
	waitCheckRowByKey(t, rows, KindWaitConflictEnded, "wait/10")
	waitCheckRowByKey(t, rows, KindWaitLoadIdle, "wait/9")
	waitCheckRowByKey(t, rows, KindRulesInvalid, "file")
	for _, row := range rows {
		if row.Kind == KindWaitOverdue && row.Key != "wait/8" {
			t.Errorf("wait-overdue created while rules invalid: %+v", row)
		}
	}

	later := now.Add(time.Minute)
	req.Now = later
	req.Rules = checkEmptyRules(t)
	req.RulesProblem = ""
	if err := f.svc.check(t.Context(), req); err != nil {
		t.Fatalf("check with valid rules without waits: %v", err)
	}
	rows = loadCheckAnomalies(t, f.db)
	cleared := waitCheckRowByKey(t, rows, KindWaitOverdue, "wait/8")
	if cleared.ID != existing.ID || cleared.ClearedAt == nil || !cleared.ClearedAt.Equal(later) {
		t.Errorf("wait-overdue row without waits = %+v, want cleared at %v", cleared, later)
	}
	for _, row := range rows {
		if row.Kind == KindWaitOverdue && row.ClearedAt == nil {
			t.Errorf("active wait-overdue without waits: %+v", row)
		}
	}
	waitCheckRowByKey(t, rows, KindWaitConflictEnded, "wait/10")
	waitCheckRowByKey(t, rows, KindWaitLoadIdle, "wait/9")
}

func waitCheckAt(t *testing.T, f *checkFixture, now time.Time, rs *rules.Rules) {
	t.Helper()
	f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now)})
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: rs}); err != nil {
		t.Fatalf("check at %v: %v", now, err)
	}
}

func waitCheckLive(rows []anomalyRow, kind Kind, key string) []anomalyRow {
	var live []anomalyRow
	for _, row := range rows {
		if row.Kind == kind && row.Key == key && row.ClearedAt == nil && row.DismissedAt == nil {
			live = append(live, row)
		}
	}
	return live
}

func waitCheckBasis(t *testing.T, row anomalyRow) string {
	t.Helper()
	decoded, err := decodeBasis(row.Basis)
	if err != nil {
		t.Fatalf("decode basis %q: %v", row.Basis, err)
	}
	return decoded.Basis
}

func waitCheckStartRule() rules.Within {
	return rules.Within{
		After:  string(ledger.EventDispatched),
		Kind:   ledger.KindUnit,
		Expect: []string{string(ledger.EventStarted)},
		Limit:  rules.Limit{Fixed: 5 * time.Minute},
		Tell:   []rules.Role{rules.RoleOwner, rules.RoleAssignee},
	}
}

func waitCheckDispatchedUnit(id ledger.ItemID, issue int, title string, at time.Time) ledger.Item {
	return ledger.Item{
		ID: id, Project: 1, Kind: ledger.KindUnit, Issue: issue, Title: title,
		Status: ledger.EventDispatched, StatusAt: at, StepStartedAt: at, Owner: 1, Assignee: 2,
	}
}

// TestCheckWaitPausesItemTiming checks an open wait on a unit pauses the
// unit's start limit, the count resumes after the wait ends, and the wait's
// own limit is still checked.
func TestCheckWaitPausesItemTiming(t *testing.T) {
	t.Parallel()

	start := checkBase
	f := newCheckFixture(t, start, Options{Interval: time.Minute, Grace: 20 * time.Minute})
	f.addProject(1, "example/app")
	f.led.putItem(waitCheckDispatchedUnit(15, 44, "Export to CSV", start))
	wait := ledger.Wait{ID: 59, Project: 1, Item: 15, Kind: ledger.WaitExternal, Reason: "upstream release", StartedAt: start.Add(3 * time.Minute), StartedBy: 2}
	f.led.putWaits(wait)
	rule := waitCheckStartRule()
	r := waitCheckRules(t, rules.Wait{Kind: ledger.WaitExternal, Limit: 20 * time.Minute})
	r.Within = []rules.Within{rule}
	key := timingKey(rule, 15)

	waitCheckAt(t, f, start.Add(15*time.Minute), r)
	if live := waitCheckLive(loadCheckAnomalies(t, f.db), KindOverdue, key); len(live) != 0 {
		t.Fatalf("overdue at T+15m = %+v, want none while wait 59 is open", live)
	}

	at30 := start.Add(30 * time.Minute)
	waitCheckAt(t, f, at30, r)
	rows := loadCheckAnomalies(t, f.db)
	if live := waitCheckLive(rows, KindOverdue, key); len(live) != 0 {
		t.Fatalf("overdue at T+30m = %+v, want none while wait 59 is open", live)
	}
	waitOverdue := waitCheckRowByKey(t, rows, KindWaitOverdue, "wait/59")
	if waitOverdue.RaisedAt == nil || !waitOverdue.RaisedAt.Equal(at30) || waitOverdue.ClearedAt != nil {
		t.Errorf("wait-overdue at T+30m = %+v, want raised at %v", waitOverdue, at30)
	}

	wait.EndedAt = at30
	wait.EndedBy = 2
	wait.EndedHow = "self"
	f.led.putWaits(wait)
	at31 := start.Add(31 * time.Minute)
	waitCheckAt(t, f, at31, r)
	rows = loadCheckAnomalies(t, f.db)
	if live := waitCheckLive(rows, KindOverdue, key); len(live) != 0 {
		t.Fatalf("overdue at T+31m = %+v, want none with 4 minutes counted", live)
	}
	cleared := waitCheckRowByKey(t, rows, KindWaitOverdue, "wait/59")
	if cleared.ID != waitOverdue.ID || cleared.ClearedAt == nil || !cleared.ClearedAt.Equal(at31) {
		t.Errorf("wait-overdue after the wait ended = %+v, want original cleared at %v", cleared, at31)
	}

	at33 := start.Add(33 * time.Minute)
	waitCheckAt(t, f, at33, r)
	overdue := waitCheckRowByKey(t, loadCheckAnomalies(t, f.db), KindOverdue, key)
	wantText := "Unit example/app#44 (Export to CSV): 6 minutes passed since Dispatched without reaching start; limit 5 minutes"
	if overdue.RaisedAt == nil || !overdue.RaisedAt.Equal(at33) || overdue.ItemID == nil || *overdue.ItemID != 15 || overdue.Text != wantText {
		t.Errorf("overdue at T+33m = %+v, want item 15 raised at %v with text %q", overdue, at33, wantText)
	}
	if basis, want := waitCheckBasis(t, overdue), "from:"+start.UTC().Format(time.RFC3339Nano); basis != want {
		t.Errorf("overdue basis = %q, want %q", basis, want)
	}
}

// TestCheckWaitRecomputesRaisedOverdue checks a raised overdue is cleared by a
// wait recorded before the limit, and kept by one recorded after the limit,
// staying quiet after a dismissal until that wait ends.
func TestCheckWaitRecomputesRaisedOverdue(t *testing.T) {
	t.Parallel()

	start := checkBase
	rule := waitCheckStartRule()

	t.Run("wait before the limit clears the raised overdue", func(t *testing.T) {
		t.Parallel()
		f := newCheckFixture(t, start, Options{Interval: time.Minute, Grace: 20 * time.Minute})
		f.addProject(1, "example/app")
		f.led.putItem(waitCheckDispatchedUnit(15, 44, "Export to CSV", start))
		f.led.putWaits(ledger.Wait{ID: 60, Project: 1, Item: 15, Kind: ledger.WaitExternal, StartedAt: start.Add(4 * time.Minute), StartedBy: 2})
		r := checkEmptyRules(t)
		r.Within = []rules.Within{rule}

		raisedAt := start.Add(6 * time.Minute)
		item := int64(15)
		existing := anomalyRow{
			ProjectID: 1, Kind: KindOverdue, Key: timingKey(rule, 15), ItemID: &item, Since: raisedAt,
			Text:     "Unit example/app#44 (Export to CSV): 6 minutes passed since Dispatched without reaching start; limit 5 minutes",
			Tell:     listTestTell(t, rules.RoleOwner, rules.RoleAssignee),
			Basis:    listTestBasis(t, "from:"+start.UTC().Format(time.RFC3339Nano)),
			RaisedAt: &raisedAt, NotifiedAt: &raisedAt,
		}
		if err := f.db.Create(&existing).Error; err != nil {
			t.Fatalf("insert existing overdue row: %v", err)
		}

		at10 := start.Add(10 * time.Minute)
		waitCheckAt(t, f, at10, r)
		rows := loadCheckAnomalies(t, f.db)
		cleared := waitCheckRowByKey(t, rows, KindOverdue, existing.Key)
		if cleared.ID != existing.ID || cleared.ClearedAt == nil || !cleared.ClearedAt.Equal(at10) {
			t.Errorf("existing overdue row = %+v, want cleared at %v", cleared, at10)
		}
		for _, row := range rows {
			if row.Kind == KindOverdue && row.ItemID != nil && *row.ItemID == 15 && row.ClearedAt == nil {
				t.Errorf("active overdue for item 15 after the check: %+v", row)
			}
		}
	})

	t.Run("wait after the limit keeps the raised overdue", func(t *testing.T) {
		t.Parallel()
		f := newCheckFixture(t, start, Options{Interval: time.Minute, Grace: 20 * time.Minute})
		f.addProject(1, "example/app")
		f.led.putItem(waitCheckDispatchedUnit(16, 45, "Import from CSV", start))
		r := checkEmptyRules(t)
		r.Within = []rules.Within{rule}
		key := timingKey(rule, 16)

		at6 := start.Add(6 * time.Minute)
		waitCheckAt(t, f, at6, r)
		raised := waitCheckRowByKey(t, loadCheckAnomalies(t, f.db), KindOverdue, key)
		if raised.RaisedAt == nil || !raised.RaisedAt.Equal(at6) {
			t.Fatalf("overdue at T+6m = %+v, want raised at %v", raised, at6)
		}

		wait := ledger.Wait{ID: 61, Project: 1, Item: 16, Kind: ledger.WaitExternal, StartedAt: start.Add(7 * time.Minute), StartedBy: 2}
		f.led.putWaits(wait)
		at10 := start.Add(10 * time.Minute)
		waitCheckAt(t, f, at10, r)
		kept := waitCheckRowByKey(t, loadCheckAnomalies(t, f.db), KindOverdue, key)
		wantKept := "Unit example/app#45 (Import from CSV): 7 minutes passed since Dispatched without reaching start; limit 5 minutes"
		if kept.ID != raised.ID || kept.ClearedAt != nil || kept.Text != wantKept {
			t.Fatalf("overdue at T+10m = %+v, want row %d kept with text %q", kept, raised.ID, wantKept)
		}

		waitCheckDismiss(t, f, kept.ID, at10)
		notices := len(loadStandInNotices(t, f.db))
		for _, at := range []time.Time{start.Add(20 * time.Minute), start.Add(40 * time.Minute)} {
			waitCheckAt(t, f, at, r)
			if live := waitCheckLive(loadCheckAnomalies(t, f.db), KindOverdue, key); len(live) != 0 {
				t.Fatalf("overdue at %v = %+v, want none while wait 61 is open after the dismissal", at, live)
			}
		}

		wait.EndedAt = start.Add(40 * time.Minute)
		wait.EndedBy = 2
		wait.EndedHow = "self"
		f.led.putWaits(wait)
		waitCheckAt(t, f, start.Add(45*time.Minute), r)
		if live := waitCheckLive(loadCheckAnomalies(t, f.db), KindOverdue, key); len(live) != 0 {
			t.Fatalf("overdue at T+45m = %+v, want none with 5 minutes counted", live)
		}

		at46 := start.Add(46 * time.Minute)
		waitCheckAt(t, f, at46, r)
		live := waitCheckLive(loadCheckAnomalies(t, f.db), KindOverdue, key)
		wantText := "Unit example/app#45 (Import from CSV): 6 minutes passed since Dispatched without reaching start; limit 5 minutes"
		if len(live) != 1 || live[0].ID == raised.ID || live[0].RaisedAt == nil || !live[0].RaisedAt.Equal(at46) || live[0].Text != wantText {
			t.Fatalf("overdue at T+46m = %+v, want a new row raised at %v with text %q", live, at46, wantText)
		}
		if basis, want := waitCheckBasis(t, live[0]), "from:"+at10.UTC().Format(time.RFC3339Nano); basis != want {
			t.Errorf("re-raised basis = %q, want %q", basis, want)
		}
		if got := len(loadStandInNotices(t, f.db)); got != notices+1 {
			t.Errorf("notices after re-raise = %d, want %d", got, notices+1)
		}
	})
}
