package reconcile

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
	"github.com/wangzw/devflow/internal/session"
)

func rbfFixture(t *testing.T, now time.Time) *checkFixture {
	t.Helper()
	f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 0})
	f.addProject(1, "example/app")
	f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
	f.led.putOwners(1, 7)
	if err := f.db.Create(&positionRow{Name: positionNameContent, ProjectID: 0, Seq: 0}).Error; err != nil {
		t.Fatalf("insert content baseline: %v", err)
	}
	return f
}

func rbfCheck(t *testing.T, f *checkFixture, now time.Time) {
	t.Helper()
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: loadRulesFile(t)}); err != nil {
		t.Fatalf("check at %v: %v", now, err)
	}
}

func rbfRowByKey(t *testing.T, rows []anomalyRow, kind Kind, key string) anomalyRow {
	t.Helper()
	for _, row := range rows {
		if row.Kind == kind && row.Key == key {
			return row
		}
	}
	t.Fatalf("no %s anomaly with key %q in %+v", kind, key, rows)
	return anomalyRow{}
}

func rbfActiveRows(rows []anomalyRow) []anomalyRow {
	out := make([]anomalyRow, 0, len(rows))
	for _, row := range rows {
		if row.ClearedAt == nil {
			out = append(out, row)
		}
	}
	return out
}

func rbfCurrent(t *testing.T, f *checkFixture) map[AnomalyID]Anomaly {
	t.Helper()
	anomalies, err := f.svc.Current(f.db, []external.ProjectID{1}, nil)
	if err != nil {
		t.Fatalf("Current: %v", err)
	}
	out := make(map[AnomalyID]Anomaly, len(anomalies))
	for _, anomaly := range anomalies {
		out[anomaly.ID] = anomaly
	}
	return out
}

func rbfAssertRaised(t *testing.T, row anomalyRow, wantRecipients []session.SessionID, now time.Time, current map[AnomalyID]Anomaly) {
	t.Helper()
	if row.RaisedAt == nil || !row.RaisedAt.Equal(now) {
		t.Errorf("%s %s raised_at = %v, want %v", row.Kind, row.Key, row.RaisedAt, now)
	}
	if row.NotifiedAt == nil || !row.NotifiedAt.Equal(now) {
		t.Errorf("%s %s notified_at = %v, want %v", row.Kind, row.Key, row.NotifiedAt, now)
	}
	if row.RaisedTo == nil {
		t.Errorf("%s %s raised_to is nil, want %v", row.Kind, row.Key, wantRecipients)
	} else if got, err := decodeRaisedTo(*row.RaisedTo); err != nil {
		t.Errorf("%s %s decode raised_to: %v", row.Kind, row.Key, err)
	} else if !slices.Equal(got, wantRecipients) {
		t.Errorf("%s %s raised_to = %v, want %v", row.Kind, row.Key, got, wantRecipients)
	}
	anomaly, ok := current[row.ID]
	if !ok {
		t.Errorf("%s %s missing from Current", row.Kind, row.Key)
		return
	}
	if !slices.Equal(anomaly.Recipients, wantRecipients) {
		t.Errorf("%s %s Current recipients = %v, want %v", row.Kind, row.Key, anomaly.Recipients, wantRecipients)
	}
}

func rbfAssertTell(t *testing.T, row anomalyRow, want ...rules.Role) {
	t.Helper()
	got, err := decodeTell(row.Tell)
	if err != nil {
		t.Fatalf("%s %s decode tell: %v", row.Kind, row.Key, err)
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s %s tell = %v, want %v", row.Kind, row.Key, got, want)
	}
}

func rbfSortedIDs(ids []int64) []int64 {
	out := slices.Clone(ids)
	slices.Sort(out)
	return out
}

// TestRecipientFallbackCreatedUnit checks a pre-dispatch created unit without an
// assignee sends both overdue rules to its owner.
func TestRecipientFallbackCreatedUnit(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := rbfFixture(t, now)
	created := now.Add(-2 * time.Hour)
	f.led.putItem(ledger.Item{
		ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "unit ten",
		Owner: 7, Status: ledger.EventCreated, StatusAt: created, StepStartedAt: created,
	})
	f.led.putEvents(10, ledger.EventRecord{
		ID: 10, Item: 10, Position: 1, At: created, Event: ledger.EventCreated, ChangesStatus: true,
	})

	rbfCheck(t, f, now)

	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 2 {
		t.Fatalf("anomalies = %d, want 2: %+v", len(rows), rows)
	}
	ownerRow := rbfRowByKey(t, rows, KindOverdue, "created/unit/dispatched/owner/item/10")
	assigneeRow := rbfRowByKey(t, rows, KindOverdue, "created/unit/dispatched/assignee/item/10")
	current := rbfCurrent(t, f)
	rbfAssertRaised(t, ownerRow, []session.SessionID{7}, now, current)
	rbfAssertRaised(t, assigneeRow, []session.SessionID{7}, now, current)
	rbfAssertTell(t, assigneeRow, rules.RoleAssignee)

	notices := loadStandInNotices(t, f.db)
	if len(notices) != 1 {
		t.Fatalf("notices = %d, want 1: %+v", len(notices), notices)
	}
	if got := noticeRowRecipients(t, notices[0]); !slices.Equal(got, []session.SessionID{7}) {
		t.Errorf("notice recipients = %v, want [7]", got)
	}
	wantIDs := []int64{int64(ownerRow.ID), int64(assigneeRow.ID)}
	if got := rbfSortedIDs(noticeRowDataIDs(t, notices[0])); !slices.Equal(got, rbfSortedIDs(wantIDs)) {
		t.Errorf("notice anomaly IDs = %v, want %v", got, rbfSortedIDs(wantIDs))
	}
}

// TestRecipientFallbackReopenedUnit checks reopened units without and with an
// assignee route the owner and assignee overdue rules to the right sessions.
func TestRecipientFallbackReopenedUnit(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name          string
		assignee      session.SessionID
		ownerRecips   []session.SessionID
		assigneeRecip []session.SessionID
	}{
		{name: "without assignee", assignee: 0, ownerRecips: []session.SessionID{7}, assigneeRecip: []session.SessionID{7}},
		{name: "keeping assignee", assignee: 9, ownerRecips: []session.SessionID{7}, assigneeRecip: []session.SessionID{9}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			now := checkBase
			f := rbfFixture(t, now)
			created := now.Add(-4 * time.Hour)
			reopened := now.Add(-2 * time.Hour)
			f.led.putItem(ledger.Item{
				ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "unit ten",
				Owner: 7, Assignee: tc.assignee, Status: ledger.EventReopened,
				StatusAt: reopened, StepStartedAt: reopened, Dispatched: tc.assignee != 0,
			})
			f.led.putEvents(10,
				ledger.EventRecord{ID: 10, Item: 10, Position: 1, At: created, Event: ledger.EventCreated, ChangesStatus: true},
				ledger.EventRecord{ID: 11, Item: 10, Position: 2, At: reopened, Event: ledger.EventReopened, ChangesStatus: true},
			)

			rbfCheck(t, f, now)

			rows := loadCheckAnomalies(t, f.db)
			if len(rows) != 2 {
				t.Fatalf("anomalies = %d, want 2: %+v", len(rows), rows)
			}
			ownerRow := rbfRowByKey(t, rows, KindOverdue, "reopened/unit/dispatched/owner/item/10")
			assigneeRow := rbfRowByKey(t, rows, KindOverdue, "reopened/unit/dispatched/assignee/item/10")
			current := rbfCurrent(t, f)
			rbfAssertRaised(t, ownerRow, tc.ownerRecips, now, current)
			rbfAssertRaised(t, assigneeRow, tc.assigneeRecip, now, current)

			wantByRecipients := map[string][]int64{
				fmt.Sprint(tc.ownerRecips): {int64(ownerRow.ID)},
			}
			assigneeKey := fmt.Sprint(tc.assigneeRecip)
			wantByRecipients[assigneeKey] = append(wantByRecipients[assigneeKey], int64(assigneeRow.ID))

			notices := loadStandInNotices(t, f.db)
			if len(notices) != len(wantByRecipients) {
				t.Fatalf("notices = %d, want %d: %+v", len(notices), len(wantByRecipients), notices)
			}
			byRecipients := make(map[string]standInNoticeRow, len(notices))
			for _, notice := range notices {
				byRecipients[fmt.Sprint(noticeRowRecipients(t, notice))] = notice
			}
			for recipients, wantIDs := range wantByRecipients {
				notice, ok := byRecipients[recipients]
				if !ok {
					t.Fatalf("no notice for recipients %s in %+v", recipients, notices)
				}
				if got := rbfSortedIDs(noticeRowDataIDs(t, notice)); !slices.Equal(got, rbfSortedIDs(wantIDs)) {
					t.Errorf("notice for %s anomaly IDs = %v, want %v", recipients, got, rbfSortedIDs(wantIDs))
				}
			}
		})
	}
}

// TestRecipientFallbackDispatchAndStarted checks dispatch clears the
// pre-dispatch anomalies and a later started unit notifies only its assignee.
func TestRecipientFallbackDispatchAndStarted(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := rbfFixture(t, now)
	created := now.Add(-2 * time.Hour)
	createdEvent := ledger.EventRecord{
		ID: 10, Item: 10, Position: 1, At: created, Event: ledger.EventCreated, ChangesStatus: true,
	}
	f.led.putItem(ledger.Item{
		ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "unit ten",
		Owner: 7, Status: ledger.EventCreated, StatusAt: created, StepStartedAt: created,
	})
	f.led.putEvents(10, createdEvent)
	rbfCheck(t, f, now)
	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 2 {
		t.Fatalf("pre-dispatch anomalies = %d, want 2: %+v", len(rows), rows)
	}

	dispatchedEvent := ledger.EventRecord{
		ID: 11, Item: 10, Position: 2, At: now, Event: ledger.EventDispatched, Assignee: 8, ChangesStatus: true,
	}
	f.led.putItem(ledger.Item{
		ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "unit ten",
		Owner: 7, Assignee: 8, Status: ledger.EventDispatched, StatusAt: now,
		StepStartedAt: now, Dispatched: true,
	})
	f.led.putEvents(10, createdEvent, dispatchedEvent)
	rbfCheck(t, f, now)
	rows = loadCheckAnomalies(t, f.db)
	if len(rows) != 2 {
		t.Fatalf("anomalies after dispatch = %d, want 2 cleared: %+v", len(rows), rows)
	}
	for _, row := range rows {
		if row.ClearedAt == nil || !row.ClearedAt.Equal(now) {
			t.Errorf("%s %s cleared_at = %v, want %v", row.Kind, row.Key, row.ClearedAt, now)
		}
	}
	if got := len(loadStandInNotices(t, f.db)); got != 1 {
		t.Fatalf("notices after dispatch = %d, want original 1", got)
	}

	startedEvent := ledger.EventRecord{
		ID: 12, Item: 10, Position: 3, At: now, Event: ledger.EventStarted, ChangesStatus: true,
	}
	f.led.putItem(ledger.Item{
		ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "unit ten",
		Owner: 7, Assignee: 8, Status: ledger.EventStarted, StatusAt: now,
		StepStartedAt: now, Dispatched: true,
	})
	f.led.putEvents(10, createdEvent, dispatchedEvent, startedEvent)
	later := now.Add(3 * time.Hour)
	rbfCheck(t, f, later)

	rows = loadCheckAnomalies(t, f.db)
	active := rbfActiveRows(rows)
	if len(active) != 1 {
		t.Fatalf("active anomalies after start = %+v, want one assignee rule", active)
	}
	row := active[0]
	if row.Kind != KindOverdue || row.Key != "started/unit/submitted/assignee/item/10" {
		t.Fatalf("active anomaly = %s %s, want started->submitted assignee rule", row.Kind, row.Key)
	}
	for _, other := range rows {
		if other.Kind == KindOverdue && other.Key == "started/unit/submitted/owner/item/10" {
			t.Errorf("owner 6x rule raised too early: %+v", other)
		}
	}
	current := rbfCurrent(t, f)
	rbfAssertRaised(t, row, []session.SessionID{8}, later, current)

	notices := loadStandInNotices(t, f.db)
	if len(notices) != 2 {
		t.Fatalf("notices after start = %d, want 2: %+v", len(notices), notices)
	}
	if got := noticeRowRecipients(t, notices[1]); !slices.Equal(got, []session.SessionID{8}) {
		t.Errorf("started notice recipients = %v, want [8]", got)
	}
	if got := noticeRowDataIDs(t, notices[1]); !slices.Equal(got, []int64{int64(row.ID)}) {
		t.Errorf("started notice anomaly IDs = %v, want [%d]", got, row.ID)
	}
}

// TestRecipientFallbackOutOfOrderStarted checks an out-of-order started unit
// without an assignee routes assignee-only timing and content rules to its owner.
func TestRecipientFallbackOutOfOrderStarted(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := rbfFixture(t, now)
	created := now.Add(-5 * time.Hour)
	submitted := now.Add(-4 * time.Hour)
	started := now.Add(-3 * time.Hour)
	f.led.putItem(ledger.Item{
		ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "unit ten",
		Owner: 7, Status: ledger.EventStarted, StatusAt: started, StepStartedAt: started,
	})
	f.led.putEvents(10,
		ledger.EventRecord{ID: 10, Item: 10, Position: 1, At: created, Event: ledger.EventCreated, ChangesStatus: true},
		ledger.EventRecord{ID: 11, Item: 10, Position: 2, At: submitted, Event: ledger.EventSubmitted, By: 5, ChangesStatus: true},
		ledger.EventRecord{ID: 12, Item: 10, Position: 3, At: started, Event: ledger.EventStarted, ChangesStatus: true},
	)

	rbfCheck(t, f, now)

	rows := loadCheckAnomalies(t, f.db)
	active := rbfActiveRows(rows)
	if len(active) != 3 {
		t.Fatalf("active anomalies = %d, want 3: %+v", len(active), active)
	}
	overdue := rbfRowByKey(t, rows, KindOverdue, "started/unit/submitted/assignee/item/10")
	content := rbfRowByKey(t, rows, KindContentIncorrect, "event/11")
	mismatch := rbfRowByKey(t, rows, KindPreviousMismatch, "event/11")
	for _, row := range rows {
		if row.Kind == KindOverdue && row.Key == "started/unit/submitted/owner/item/10" {
			t.Errorf("owner 6x rule raised too early: %+v", row)
		}
	}
	current := rbfCurrent(t, f)
	rbfAssertRaised(t, overdue, []session.SessionID{7}, now, current)
	rbfAssertRaised(t, content, []session.SessionID{5, 7}, now, current)
	rbfAssertRaised(t, mismatch, []session.SessionID{7}, now, current)
	rbfAssertTell(t, overdue, rules.RoleAssignee)
	rbfAssertTell(t, content, rules.RoleAssignee)

	notices := loadStandInNotices(t, f.db)
	if len(notices) != 3 {
		t.Fatalf("notices = %d, want 3: %+v", len(notices), notices)
	}
	byAnomaly := make(map[int64]standInNoticeRow, 3)
	for _, notice := range notices {
		for _, id := range noticeRowDataIDs(t, notice) {
			byAnomaly[id] = notice
		}
	}
	for _, want := range []struct {
		row        anomalyRow
		recipients []session.SessionID
	}{
		{row: overdue, recipients: []session.SessionID{7}},
		{row: content, recipients: []session.SessionID{5, 7}},
		{row: mismatch, recipients: []session.SessionID{7}},
	} {
		notice, ok := byAnomaly[int64(want.row.ID)]
		if !ok {
			t.Errorf("%s %s missing from notices: %+v", want.row.Kind, want.row.Key, notices)
			continue
		}
		if got := noticeRowRecipients(t, notice); !slices.Equal(got, want.recipients) {
			t.Errorf("%s %s notice recipients = %v, want %v", want.row.Kind, want.row.Key, got, want.recipients)
		}
	}
}
