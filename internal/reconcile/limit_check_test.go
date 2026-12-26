package reconcile

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/reconcile/rules"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

const (
	limitAllRulesYAML = `status-labels: []
within: []
previous: []
issue-state: []
limits:
  - {limit: plan-work-items, max: 7}
  - {limit: plan-code-lines, max: 3000}
  - {limit: submitted-code-lines, max: 3000}
`

	limitWorkItemsRulesYAML = `status-labels: []
within: []
previous: []
issue-state: []
limits:
  - {limit: plan-work-items, max: 7}
`
)

var limitReadLedgerMethods = map[string]bool{
	"List":               true,
	"Get":                true,
	"Events":             true,
	"EventsSince":        true,
	"ContentSnapshot":    true,
	"WorkItemCounts":     true,
	"Dependencies":       true,
	"PendingSpans":       true,
	"Blocked":            true,
	"BlockedMany":        true,
	"BlockedSpans":       true,
	"Waits":              true,
	"InProgress":         true,
	"SizeOf":             true,
	"SizeOfMany":         true,
	"ChangeOfMany":       true,
	"SizeFingerprint":    true,
	"SizeFingerprints":   true,
	"Usual":              true,
	"UsualCI":            true,
	"RegisteredBranches": true,
	"AgentLinks":         true,
	"UnitOf":             true,
	"Changes":            true,
	"LastSeq":            true,
	"Owners":             true,
	"OriginsFrom":        true,
}

type limitLedgerSnapshot struct {
	items  map[ledger.ItemID]ledger.Item
	events map[ledger.ItemID][]ledger.EventRecord
	sizes  map[ledger.EventID]ledger.Size
}

func limitOptions() Options {
	return Options{Interval: time.Minute, Grace: 20 * time.Minute}
}

func limitParseRules(t *testing.T, yaml string) *rules.Rules {
	t.Helper()
	parsed, err := rules.Parse([]byte(yaml))
	if err != nil {
		t.Fatalf("parse rules: %v", err)
	}
	return parsed
}

func newLimitCheckFixture(t *testing.T, now time.Time, opts Options) *checkFixture {
	t.Helper()
	db := dbtest.Open(t, Module(Options{}), runnerTablesModule(t))
	return newCheckFixtureOnDB(t, db, now, opts)
}

func limitAddProject(f *checkFixture, id external.ProjectID, name string, owner session.SessionID) {
	f.addProject(id, name)
	f.ext.putFacts(id, external.Facts{ReadAt: checkReadAt(f.now.Add(-time.Minute))})
	if owner != 0 {
		f.led.putOwners(id, owner)
	}
}

func limitSetBaseline(t *testing.T, db *gorm.DB, seq ledger.EventID) {
	t.Helper()
	if err := db.Create(&positionRow{Name: positionNameLimits, ProjectID: 0, Seq: int64(seq)}).Error; err != nil {
		t.Fatalf("insert limits position: %v", err)
	}
}

func limitUnit(id ledger.ItemID, project external.ProjectID, issue int, title string, owner session.SessionID) ledger.Item {
	return ledger.Item{
		ID:      id,
		Project: project,
		Kind:    ledger.KindUnit,
		Title:   title,
		Issue:   issue,
		Owner:   owner,
		Status:  ledger.EventDispatched,
	}
}

func limitEvent(id ledger.EventID, item ledger.ItemID, event ledger.Event, at time.Time, metrics map[string]float64) ledger.EventRecord {
	return ledger.EventRecord{
		ID:            id,
		Item:          item,
		Event:         event,
		ChangesStatus: true,
		At:            at,
		Metrics:       metrics,
	}
}

func limitMetric(name string, value float64) map[string]float64 {
	return map[string]float64{name: value}
}

func limitReady(added, deleted int) ledger.Size {
	return ledger.Size{
		State: ledger.SizeReady,
		Code:  external.Lines{Added: added, Deleted: deleted},
	}
}

func limitUpdateItem(t *testing.T, led *fakeLedger, id ledger.ItemID, mutate func(*ledger.Item)) {
	t.Helper()
	led.mu.Lock()
	it, ok := led.items[id]
	if !ok {
		led.mu.Unlock()
		t.Fatalf("item %d is not in the fake ledger", id)
	}
	mutate(&it)
	led.items[id] = it
	led.mu.Unlock()
}

func limitEndUnit(t *testing.T, f *checkFixture, id ledger.ItemID, eventID ledger.EventID, event ledger.Event, at time.Time) {
	t.Helper()
	limitUpdateItem(t, f.led, id, func(it *ledger.Item) {
		it.Status = event
		it.Ended = true
		it.EndedAt = at
	})
	cpAppendEvents(f.led, id, limitEvent(eventID, id, event, at, nil))
}

func limitRestartUnit(t *testing.T, f *checkFixture, id ledger.ItemID, reopenID, dispatchID ledger.EventID, at time.Time, metrics map[string]float64) {
	t.Helper()
	limitUpdateItem(t, f.led, id, func(it *ledger.Item) {
		it.Status = ledger.EventDispatched
		it.Ended = false
		it.EndedAt = time.Time{}
	})
	cpAppendEvents(f.led, id,
		limitEvent(reopenID, id, ledger.EventReopened, at, nil),
		limitEvent(dispatchID, id, ledger.EventDispatched, at, metrics),
	)
}

func limitCopyJudgeFixture(t *testing.T, led *fakeLedger, jf *judgeFixture, owners map[ledger.ItemID]session.SessionID) {
	t.Helper()
	for _, it := range jf.in.Items {
		if owner, ok := owners[it.ID]; ok {
			it.Owner = owner
		}
		led.putItem(it)
	}
	for id, events := range jf.in.Events {
		led.putEvents(id, events...)
	}
	for id, size := range jf.in.Sizes {
		led.putSize(id, size)
	}
}

func limitRowsByKey(t *testing.T, db *gorm.DB, key string) []anomalyRow {
	t.Helper()
	rows := loadCheckAnomalies(t, db)
	out := make([]anomalyRow, 0)
	for _, row := range rows {
		if row.Kind == KindOverLimit && row.Key == key {
			out = append(out, row)
		}
	}
	return out
}

func limitDecodeBasis(t *testing.T, raw string) storedBasis {
	t.Helper()
	basis, err := decodeBasis(raw)
	if err != nil {
		t.Fatalf("decode basis %q: %v", raw, err)
	}
	return basis
}

func limitCheckRaised(t *testing.T, row anomalyRow, item ledger.ItemID, text string, at time.Time) {
	t.Helper()
	if row.Kind != KindOverLimit {
		t.Errorf("anomaly kind = %q, want %q", row.Kind, KindOverLimit)
	}
	if row.ItemID == nil || ledger.ItemID(*row.ItemID) != item {
		t.Errorf("anomaly item = %v, want %d", row.ItemID, item)
	}
	if row.Text != text {
		t.Errorf("anomaly text = %q, want %q", row.Text, text)
	}
	if !row.Since.Equal(at) {
		t.Errorf("anomaly since = %v, want %v", row.Since, at)
	}
	if row.RaisedAt == nil || !row.RaisedAt.Equal(at) {
		t.Errorf("anomaly raised_at = %v, want %v", row.RaisedAt, at)
	}
	if row.NotifiedAt == nil || !row.NotifiedAt.Equal(at) {
		t.Errorf("anomaly notified_at = %v, want %v", row.NotifiedAt, at)
	}
	if row.ClearedAt != nil || row.DismissedAt != nil {
		t.Errorf("anomaly cleared_at=%v dismissed_at=%v, want both nil", row.ClearedAt, row.DismissedAt)
	}
	tell, err := decodeTell(row.Tell)
	if err != nil {
		t.Fatalf("decode tell %q: %v", row.Tell, err)
	}
	if !slices.Equal(tell, []rules.Role{rules.RoleOwner}) {
		t.Errorf("anomaly tell = %v, want owner", tell)
	}
	basis := limitDecodeBasis(t, row.Basis)
	if basis.Basis != "" || len(basis.Tips) != 0 {
		t.Errorf("anomaly basis = %+v, want empty", basis)
	}
}

func limitNoticeLine(row anomalyRow) string {
	return fmt.Sprintf("%d  %s", row.ID, row.Text)
}

func limitLedgerSnapshotOf(t *testing.T, led *fakeLedger) limitLedgerSnapshot {
	t.Helper()
	led.mu.Lock()
	defer led.mu.Unlock()
	snap := limitLedgerSnapshot{
		items:  make(map[ledger.ItemID]ledger.Item, len(led.items)),
		events: make(map[ledger.ItemID][]ledger.EventRecord, len(led.events)),
		sizes:  make(map[ledger.EventID]ledger.Size, len(led.sizes)),
	}
	for id, it := range led.items {
		snap.items[id] = it
	}
	for id, events := range led.events {
		copied := make([]ledger.EventRecord, len(events))
		for i, event := range events {
			copied[i] = event
			if event.Causes != nil {
				copied[i].Causes = append([]ledger.Cause(nil), event.Causes...)
			}
			if event.Metrics != nil {
				metrics := make(map[string]float64, len(event.Metrics))
				for name, value := range event.Metrics {
					metrics[name] = value
				}
				copied[i].Metrics = metrics
			}
		}
		snap.events[id] = copied
	}
	for id, size := range led.sizes {
		snap.sizes[id] = size
	}
	return snap
}

func limitLedgerCalls(t *testing.T, led *fakeLedger) (calls []ledgerStandInCall, decisions int) {
	t.Helper()
	led.mu.Lock()
	defer led.mu.Unlock()
	return slices.Clone(led.calls), led.decisionCalls
}

// TestCheckLimitRaisedNotifiedCleared checks over-limit anomalies are raised and notified immediately and disappear when the unit withdraws.
func TestCheckLimitRaisedNotifiedCleared(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := newLimitCheckFixture(t, now, limitOptions())
	limitAddProject(f, 1, "example/app", 101)
	limitSetBaseline(t, f.db, 0)

	f.led.putItem(limitUnit(15, 1, 44, "Export to CSV", 101))
	f.led.putEvents(15,
		limitEvent(300, 15, ledger.EventCreated, now.Add(-20*time.Minute), nil),
		limitEvent(312, 15, ledger.EventDispatched, now.Add(-15*time.Minute), limitMetric(rules.LimitPlanWorkItems, 10)),
	)
	f.led.putItem(limitUnit(16, 1, 45, "Import from CSV", 101))
	f.led.putEvents(16,
		limitEvent(310, 16, ledger.EventCreated, now.Add(-20*time.Minute), nil),
		limitEvent(320, 16, ledger.EventDispatched, now.Add(-15*time.Minute), nil),
		limitEvent(330, 16, ledger.EventSubmitted, now.Add(-10*time.Minute), nil),
	)
	f.led.putSize(330, limitReady(4000, 200))

	r := limitParseRules(t, limitAllRulesYAML)
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: r}); err != nil {
		t.Fatalf("check: %v", err)
	}

	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 2 {
		t.Fatalf("anomalies = %d, want 2: %+v", len(rows), rows)
	}
	byKey := make(map[string]anomalyRow, len(rows))
	for _, row := range rows {
		byKey[row.Key] = row
	}
	planKey := "item/15/limit/plan-work-items"
	planRow, ok := byKey[planKey]
	if !ok {
		t.Fatalf("missing plan-work-items anomaly for unit 15; got %+v", rows)
	}
	limitCheckRaised(t, planRow, 15,
		"Unit 15 (example/app#44 Export to CSV): plan has 10 work items; limit 7 (dispatched, event 312)", now)
	submittedKey := "item/16/limit/submitted-code-lines"
	submittedRow, ok := byKey[submittedKey]
	if !ok {
		t.Fatalf("missing submitted-code-lines anomaly for unit 16; got %+v", rows)
	}
	limitCheckRaised(t, submittedRow, 16,
		"Unit 16 (example/app#45 Import from CSV): submission changed 4200 lines of code; limit 3000 (submitted, event 330)", now)

	notices := loadStandInNotices(t, f.db)
	if len(notices) != 1 {
		t.Fatalf("notices = %d, want 1 merged notice: %+v", len(notices), notices)
	}
	notice := notices[0]
	if notice.ProjectID != 1 || notice.ItemID != 0 || notice.Event != notify.EventAnomaly || !notice.At.Equal(now) {
		t.Errorf("notice project=%d item=%d event=%q at=%v, want project 1, no item, anomaly event at %v",
			notice.ProjectID, notice.ItemID, notice.Event, notice.At, now)
	}
	if !slices.Equal(noticeRowRecipients(t, notice), []session.SessionID{101}) {
		t.Errorf("notice recipients = %v, want [101]", noticeRowRecipients(t, notice))
	}
	if want := limitNoticeLine(planRow) + "\n" + limitNoticeLine(submittedRow); notice.Text != want {
		t.Errorf("notice text = %q, want %q", notice.Text, want)
	}
	if ids := noticeRowDataIDs(t, notice); !slices.Equal(ids, []int64{int64(planRow.ID), int64(submittedRow.ID)}) {
		t.Errorf("notice data ids = %v, want [%d %d]", ids, planRow.ID, submittedRow.ID)
	}

	current, err := f.svc.Current(f.db, []external.ProjectID{1}, nil)
	if err != nil {
		t.Fatalf("Current: %v", err)
	}
	if len(current) != 2 || current[0].ID != planRow.ID || current[1].ID != submittedRow.ID {
		t.Fatalf("Current = %+v, want anomalies %d and %d", current, planRow.ID, submittedRow.ID)
	}
	for _, anomaly := range current {
		if !slices.Equal(anomaly.Recipients, []session.SessionID{101}) {
			t.Errorf("Current anomaly %d recipients = %v, want [101]", anomaly.ID, anomaly.Recipients)
		}
	}

	later := now.Add(time.Minute)
	limitEndUnit(t, f, 15, 350, ledger.EventWithdrawn, later)
	if checkErr := f.svc.check(t.Context(), checkRequest{Project: 1, Now: later, Rules: r}); checkErr != nil {
		t.Fatalf("check after withdrawal: %v", checkErr)
	}
	planRows := limitRowsByKey(t, f.db, planKey)
	if len(planRows) != 1 || planRows[0].ID != planRow.ID || planRows[0].ClearedAt == nil || !planRows[0].ClearedAt.Equal(later) {
		t.Errorf("plan-work-items row after withdrawal = %+v, want row %d cleared at %v", planRows, planRow.ID, later)
	}
	submittedRows := limitRowsByKey(t, f.db, submittedKey)
	if len(submittedRows) != 1 || submittedRows[0].ID != submittedRow.ID || submittedRows[0].ClearedAt != nil {
		t.Errorf("submitted-code-lines row after withdrawal = %+v, want row %d still live", submittedRows, submittedRow.ID)
	}
	if current, err = f.svc.Current(f.db, []external.ProjectID{1}, nil); err != nil {
		t.Fatalf("Current after withdrawal: %v", err)
	}
	if len(current) != 1 || current[0].ID != submittedRow.ID {
		t.Errorf("Current after withdrawal = %+v, want only row %d", current, submittedRow.ID)
	}
	if notices := loadStandInNotices(t, f.db); len(notices) != 1 {
		t.Errorf("notices after withdrawal = %d, want 1", len(notices))
	}
}

// TestCheckLimitChangesAndReappearance checks a value change updates the text without a notice, and a later exceedance creates a new row and notice.
func TestCheckLimitChangesAndReappearance(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := newLimitCheckFixture(t, now, limitOptions())
	limitAddProject(f, 1, "example/app", 101)
	limitSetBaseline(t, f.db, 0)
	unitKey := "item/17/limit/plan-work-items"
	f.led.putItem(limitUnit(17, 1, 46, "Split search", 101))
	f.led.putEvents(17,
		limitEvent(300, 17, ledger.EventCreated, now.Add(-20*time.Minute), nil),
		limitEvent(312, 17, ledger.EventDispatched, now.Add(-15*time.Minute), limitMetric(rules.LimitPlanWorkItems, 9)),
	)
	r := limitParseRules(t, limitWorkItemsRulesYAML)
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: r}); err != nil {
		t.Fatalf("first check: %v", err)
	}
	rows := limitRowsByKey(t, f.db, unitKey)
	if len(rows) != 1 {
		t.Fatalf("rows after dispatch = %+v, want one", rows)
	}
	first := rows[0]
	limitCheckRaised(t, first, 17,
		"Unit 17 (example/app#46 Split search): plan has 9 work items; limit 7 (dispatched, event 312)", now)
	if notices := loadStandInNotices(t, f.db); len(notices) != 1 {
		t.Fatalf("notices after dispatch = %d, want 1", len(notices))
	}

	t1 := now.Add(time.Minute)
	cpAppendEvents(f.led, 17, limitEvent(320, 17, ledger.EventReplanned, t1, limitMetric(rules.LimitPlanWorkItems, 11)))
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: t1, Rules: r}); err != nil {
		t.Fatalf("check at 11 work items: %v", err)
	}
	rows = limitRowsByKey(t, f.db, unitKey)
	if len(rows) != 1 || rows[0].ID != first.ID {
		t.Fatalf("rows at 11 work items = %+v, want unchanged row %d", rows, first.ID)
	}
	if rows[0].ClearedAt != nil || rows[0].Text != "Unit 17 (example/app#46 Split search): plan has 11 work items; limit 7 (replanned, event 320)" {
		t.Errorf("row at 11 work items = %+v, want updated text and live", rows[0])
	}
	if rows[0].RaisedAt == nil || !rows[0].RaisedAt.Equal(now) || rows[0].NotifiedAt == nil || !rows[0].NotifiedAt.Equal(now) {
		t.Errorf("row at 11 work items raised_at=%v notified_at=%v, want unchanged %v", rows[0].RaisedAt, rows[0].NotifiedAt, now)
	}
	if notices := loadStandInNotices(t, f.db); len(notices) != 1 {
		t.Errorf("notices at 11 work items = %d, want still 1", len(notices))
	}

	t2 := now.Add(2 * time.Minute)
	cpAppendEvents(f.led, 17, limitEvent(330, 17, ledger.EventReplanned, t2, limitMetric(rules.LimitPlanWorkItems, 6)))
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: t2, Rules: r}); err != nil {
		t.Fatalf("check at 6 work items: %v", err)
	}
	rows = limitRowsByKey(t, f.db, unitKey)
	if len(rows) != 1 || rows[0].ID != first.ID || rows[0].ClearedAt == nil || !rows[0].ClearedAt.Equal(t2) {
		t.Fatalf("row at 6 work items = %+v, want row %d cleared at %v", rows, first.ID, t2)
	}
	if current, err := f.svc.Current(f.db, []external.ProjectID{1}, nil); err != nil || len(current) != 0 {
		t.Fatalf("Current at 6 work items = %+v, %v; want empty", current, err)
	}

	t3 := now.Add(3 * time.Minute)
	cpAppendEvents(f.led, 17, limitEvent(340, 17, ledger.EventReplanned, t3, limitMetric(rules.LimitPlanWorkItems, 8)))
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: t3, Rules: r}); err != nil {
		t.Fatalf("check at 8 work items: %v", err)
	}
	rows = limitRowsByKey(t, f.db, unitKey)
	if len(rows) != 2 {
		t.Fatalf("rows at 8 work items = %d, want old cleared row and new live row: %+v", len(rows), rows)
	}
	if rows[0].ID != first.ID || rows[0].ClearedAt == nil || !rows[0].ClearedAt.Equal(t2) {
		t.Errorf("old row at 8 work items = %+v, want row %d cleared at %v", rows[0], first.ID, t2)
	}
	second := rows[1]
	if second.ID == first.ID {
		t.Errorf("new row reused ID %d", first.ID)
	}
	limitCheckRaised(t, second, 17,
		"Unit 17 (example/app#46 Split search): plan has 8 work items; limit 7 (replanned, event 340)", t3)

	notices := loadStandInNotices(t, f.db)
	if len(notices) != 2 {
		t.Fatalf("notices at 8 work items = %d, want 2: %+v", len(notices), notices)
	}
	secondNotice := notices[1]
	if secondNotice.ProjectID != 1 || secondNotice.ItemID != 17 || !secondNotice.At.Equal(t3) {
		t.Errorf("second notice project=%d item=%d at=%v, want 1, 17, %v",
			secondNotice.ProjectID, secondNotice.ItemID, secondNotice.At, t3)
	}
	if !slices.Equal(noticeRowRecipients(t, secondNotice), []session.SessionID{101}) {
		t.Errorf("second notice recipients = %v, want [101]", noticeRowRecipients(t, secondNotice))
	}
	if want := limitNoticeLine(second); secondNotice.Text != want {
		t.Errorf("second notice text = %q, want %q", secondNotice.Text, want)
	}
	if ids := noticeRowDataIDs(t, secondNotice); !slices.Equal(ids, []int64{int64(second.ID)}) {
		t.Errorf("second notice data ids = %v, want [%d]", ids, second.ID)
	}
	current, err := f.svc.Current(f.db, []external.ProjectID{1}, nil)
	if err != nil {
		t.Fatalf("Current at 8 work items: %v", err)
	}
	if len(current) != 1 || current[0].ID != second.ID {
		t.Errorf("Current at 8 work items = %+v, want only row %d", current, second.ID)
	}
}

// TestCheckLimitDismissedAndOtherLimit checks a dismissed limit stays dismissed across value changes while another limit raises normally.
func TestCheckLimitDismissedAndOtherLimit(t *testing.T) {
	t.Parallel()

	t.Run("dismissed plan stays dismissed and submission raises", func(t *testing.T) {
		t.Parallel()

		now := checkBase
		f := newLimitCheckFixture(t, now, limitOptions())
		limitAddProject(f, 1, "example/app", 101)
		limitSetBaseline(t, f.db, 0)
		planKey := "item/15/limit/plan-work-items"
		submittedKey := "item/15/limit/submitted-code-lines"
		f.led.putItem(limitUnit(15, 1, 44, "Export to CSV", 101))
		f.led.putEvents(15,
			limitEvent(300, 15, ledger.EventCreated, now.Add(-20*time.Minute), nil),
			limitEvent(312, 15, ledger.EventDispatched, now.Add(-15*time.Minute), limitMetric(rules.LimitPlanWorkItems, 10)),
		)
		r := limitParseRules(t, limitAllRulesYAML)
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: r}); err != nil {
			t.Fatalf("first check: %v", err)
		}
		rows := limitRowsByKey(t, f.db, planKey)
		if len(rows) != 1 {
			t.Fatalf("plan rows = %+v, want one", rows)
		}
		planRow := rows[0]

		dismissAt := now.Add(30 * time.Second)
		dismissed, gone, err := runDismissTest(t, f.db, f.svc, 101, []AnomalyID{planRow.ID}, "keep as is", dismissAt)
		if err != nil {
			t.Fatalf("dismiss: %v", err)
		}
		if !slices.Equal(dismissed, []AnomalyID{planRow.ID}) || len(gone) != 0 {
			t.Errorf("dismiss returned dismissed=%v gone=%v, want [%d] []", dismissed, gone, planRow.ID)
		}
		decisions := dismissTestDecisions(t, f.db)
		if len(decisions) != 1 {
			t.Fatalf("decisions = %d, want 1: %+v", len(decisions), decisions)
		}
		assertDismissTestDecision(t, decisions[0], 1, 15, fmt.Sprintf("anomaly %d: %s", planRow.ID, planRow.Text), "keep as is", 101, dismissAt)

		t1 := now.Add(time.Minute)
		cpAppendEvents(f.led, 15, limitEvent(320, 15, ledger.EventReplanned, t1, limitMetric(rules.LimitPlanWorkItems, 12)))
		if checkErr := f.svc.check(t.Context(), checkRequest{Project: 1, Now: t1, Rules: r}); checkErr != nil {
			t.Fatalf("check at 12 work items: %v", checkErr)
		}
		rows = limitRowsByKey(t, f.db, planKey)
		if len(rows) != 1 || rows[0].ID != planRow.ID || rows[0].DismissedAt == nil || !rows[0].DismissedAt.Equal(dismissAt) ||
			rows[0].ClearedAt != nil || rows[0].Text != planRow.Text {
			t.Fatalf("dismissed plan row after replan to 12 = %+v, want unchanged row %d", rows, planRow.ID)
		}

		t1b := t1.Add(30 * time.Second)
		cpAppendEvents(f.led, 15, limitEvent(325, 15, ledger.EventReplanned, t1b, limitMetric(rules.LimitPlanWorkItems, 6)))
		if checkErr := f.svc.check(t.Context(), checkRequest{Project: 1, Now: t1b, Rules: r}); checkErr != nil {
			t.Fatalf("check at 6 work items: %v", checkErr)
		}
		rows = limitRowsByKey(t, f.db, planKey)
		if len(rows) != 1 || rows[0].ID != planRow.ID || rows[0].DismissedAt == nil || rows[0].ClearedAt != nil {
			t.Fatalf("dismissed plan row after replan to 6 = %+v, want unchanged dismissed row %d", rows, planRow.ID)
		}

		t1c := t1b.Add(30 * time.Second)
		cpAppendEvents(f.led, 15, limitEvent(326, 15, ledger.EventReplanned, t1c, limitMetric(rules.LimitPlanWorkItems, 12)))
		if checkErr := f.svc.check(t.Context(), checkRequest{Project: 1, Now: t1c, Rules: r}); checkErr != nil {
			t.Fatalf("check after replan back to 12: %v", checkErr)
		}
		rows = limitRowsByKey(t, f.db, planKey)
		if len(rows) != 1 || rows[0].ID != planRow.ID || rows[0].DismissedAt == nil || rows[0].ClearedAt != nil {
			t.Fatalf("dismissed plan row after replan back to 12 = %+v, want unchanged dismissed row %d", rows, planRow.ID)
		}
		if notices := loadStandInNotices(t, f.db); len(notices) != 1 {
			t.Errorf("notices while plan row dismissed = %d, want 1", len(notices))
		}

		t2 := t1c.Add(time.Minute)
		cpAppendEvents(f.led, 15, limitEvent(330, 15, ledger.EventSubmitted, t2, nil))
		f.led.putSize(330, limitReady(3500, 0))
		if checkErr := f.svc.check(t.Context(), checkRequest{Project: 1, Now: t2, Rules: r}); checkErr != nil {
			t.Fatalf("check after submission: %v", checkErr)
		}
		planRows := limitRowsByKey(t, f.db, planKey)
		if len(planRows) != 1 || planRows[0].ID != planRow.ID || planRows[0].DismissedAt == nil || planRows[0].ClearedAt != nil {
			t.Errorf("dismissed plan row after submission = %+v, want still dismissed row %d", planRows, planRow.ID)
		}
		submittedRows := limitRowsByKey(t, f.db, submittedKey)
		if len(submittedRows) != 1 {
			t.Fatalf("submitted rows = %+v, want one", submittedRows)
		}
		limitCheckRaised(t, submittedRows[0], 15,
			"Unit 15 (example/app#44 Export to CSV): submission changed 3500 lines of code; limit 3000 (submitted, event 330)", t2)
		notices := loadStandInNotices(t, f.db)
		if len(notices) != 2 {
			t.Fatalf("notices after submission = %d, want 2: %+v", len(notices), notices)
		}
		submittedNotice := notices[1]
		if submittedNotice.ItemID != 15 || !submittedNotice.At.Equal(t2) {
			t.Errorf("submitted notice item=%d at=%v, want 15 and %v", submittedNotice.ItemID, submittedNotice.At, t2)
		}
		if want := limitNoticeLine(submittedRows[0]); submittedNotice.Text != want {
			t.Errorf("submitted notice text = %q, want %q", submittedNotice.Text, want)
		}
		current, err := f.svc.Current(f.db, []external.ProjectID{1}, nil)
		if err != nil {
			t.Fatalf("Current after submission: %v", err)
		}
		if len(current) != 1 || current[0].ID != submittedRows[0].ID {
			t.Errorf("Current after submission = %+v, want only submission row %d", current, submittedRows[0].ID)
		}
	})

	t.Run("replan within limit clears plan anomaly", func(t *testing.T) {
		t.Parallel()

		now := checkBase
		f := newLimitCheckFixture(t, now, limitOptions())
		limitAddProject(f, 1, "example/app", 101)
		limitSetBaseline(t, f.db, 0)
		planKey := "item/17/limit/plan-work-items"
		f.led.putItem(limitUnit(17, 1, 46, "Split search", 101))
		f.led.putEvents(17,
			limitEvent(300, 17, ledger.EventCreated, now.Add(-20*time.Minute), nil),
			limitEvent(312, 17, ledger.EventDispatched, now.Add(-15*time.Minute), limitMetric(rules.LimitPlanWorkItems, 10)),
		)
		r := limitParseRules(t, limitWorkItemsRulesYAML)
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: r}); err != nil {
			t.Fatalf("first check: %v", err)
		}
		rows := limitRowsByKey(t, f.db, planKey)
		if len(rows) != 1 {
			t.Fatalf("rows = %+v, want one", rows)
		}
		rowID := rows[0].ID
		later := now.Add(time.Minute)
		cpAppendEvents(f.led, 17, limitEvent(320, 17, ledger.EventReplanned, later, limitMetric(rules.LimitPlanWorkItems, 6)))
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: later, Rules: r}); err != nil {
			t.Fatalf("check after split: %v", err)
		}
		rows = limitRowsByKey(t, f.db, planKey)
		if len(rows) != 1 || rows[0].ID != rowID || rows[0].ClearedAt == nil || !rows[0].ClearedAt.Equal(later) {
			t.Errorf("row after split = %+v, want row %d cleared at %v", rows, rowID, later)
		}
		current, err := f.svc.Current(f.db, []external.ProjectID{1}, nil)
		if err != nil || len(current) != 0 {
			t.Errorf("Current after split = %+v, %v; want empty", current, err)
		}
		if notices := loadStandInNotices(t, f.db); len(notices) != 1 {
			t.Errorf("notices after split = %d, want 1", len(notices))
		}
	})
}

// TestCheckLimitPending checks pending size freezes only that limit and unavailable or no-commits submissions do not stay raised.
func TestCheckLimitPending(t *testing.T) {
	t.Parallel()

	t.Run("pending keeps current row without freezing other units", func(t *testing.T) {
		t.Parallel()

		now := checkBase
		f := newLimitCheckFixture(t, now, limitOptions())
		limitAddProject(f, 1, "example/app", 101)
		f.led.putOwners(1, 101, 102, 103, 104, 105, 106)
		limitSetBaseline(t, f.db, 0)
		r := limitParseRules(t, limitAllRulesYAML)

		unit18Key := "item/18/limit/submitted-code-lines"
		f.led.putItem(limitUnit(18, 1, 48, "Pending unit", 101))
		f.led.putEvents(18,
			limitEvent(300, 18, ledger.EventCreated, now.Add(-20*time.Minute), nil),
			limitEvent(400, 18, ledger.EventSubmitted, now.Add(-10*time.Minute), nil),
		)
		f.led.putSize(400, limitReady(3500, 0))
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: r}); err != nil {
			t.Fatalf("first check: %v", err)
		}
		rows := limitRowsByKey(t, f.db, unit18Key)
		if len(rows) != 1 {
			t.Fatalf("unit 18 rows = %+v, want one", rows)
		}
		row18 := rows[0]
		limitCheckRaised(t, row18, 18,
			"Unit 18 (example/app#48 Pending unit): submission changed 3500 lines of code; limit 3000 (submitted, event 400)", now)
		if notices := loadStandInNotices(t, f.db); len(notices) != 1 {
			t.Fatalf("notices after first check = %d, want 1", len(notices))
		}

		t1 := now.Add(time.Minute)
		cpAppendEvents(f.led, 18, limitEvent(500, 18, ledger.EventSubmitted, t1, nil))
		f.led.putSize(500, ledger.Size{State: ledger.SizePending})

		unit24Key := "item/24/limit/submitted-code-lines"
		f.led.putItem(limitUnit(24, 1, 49, "Ready other", 102))
		f.led.putEvents(24,
			limitEvent(502, 24, ledger.EventCreated, t1, nil),
			limitEvent(510, 24, ledger.EventSubmitted, t1, nil),
		)
		f.led.putSize(510, limitReady(3500, 0))

		f.led.putItem(limitUnit(19, 1, 46, "No commits", 103))
		f.led.putEvents(19,
			limitEvent(503, 19, ledger.EventCreated, t1, nil),
			limitEvent(540, 19, ledger.EventSubmitted, t1, nil),
		)
		f.led.putSize(540, ledger.Size{State: ledger.SizeNoCommits})

		f.led.putItem(limitUnit(25, 1, 47, "Unavailable", 104))
		f.led.putEvents(25,
			limitEvent(504, 25, ledger.EventCreated, t1, nil),
			limitEvent(550, 25, ledger.EventSubmitted, t1, nil),
		)
		f.led.putSize(550, ledger.Size{State: ledger.SizeUnavailable})

		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: t1, Rules: r}); err != nil {
			t.Fatalf("check with pending submission: %v", err)
		}
		rows = limitRowsByKey(t, f.db, unit18Key)
		if len(rows) != 1 || rows[0].ID != row18.ID || rows[0].ClearedAt != nil || rows[0].Text != row18.Text ||
			rows[0].RaisedAt == nil || !rows[0].RaisedAt.Equal(now) || rows[0].NotifiedAt == nil || !rows[0].NotifiedAt.Equal(now) {
			t.Fatalf("unit 18 pending row = %+v, want unchanged row %d live", rows, row18.ID)
		}
		unit24Rows := limitRowsByKey(t, f.db, unit24Key)
		if len(unit24Rows) != 1 {
			t.Fatalf("unit 24 rows while unit 18 pending = %+v, want one", unit24Rows)
		}
		limitCheckRaised(t, unit24Rows[0], 24,
			"Unit 24 (example/app#49 Ready other): submission changed 3500 lines of code; limit 3000 (submitted, event 510)", t1)
		row24 := unit24Rows[0]
		if len(limitRowsByKey(t, f.db, "item/19/limit/submitted-code-lines")) != 0 {
			t.Errorf("unit 19 with no-commits raised an anomaly")
		}
		if len(limitRowsByKey(t, f.db, "item/25/limit/submitted-code-lines")) != 0 {
			t.Errorf("unit 25 with unavailable size raised an anomaly")
		}
		notices := loadStandInNotices(t, f.db)
		if len(notices) != 2 {
			t.Fatalf("notices after pending check = %d, want 2: %+v", len(notices), notices)
		}

		t2 := now.Add(2 * time.Minute)
		f.led.putSize(500, limitReady(3500, 0))
		f.led.putItem(limitUnit(26, 1, 50, "Missing size", 105))
		f.led.putEvents(26,
			limitEvent(555, 26, ledger.EventCreated, t2, nil),
			limitEvent(560, 26, ledger.EventSubmitted, t2, nil),
		)
		f.led.putItem(limitUnit(27, 1, 51, "Empty size", 106))
		f.led.putEvents(27,
			limitEvent(565, 27, ledger.EventCreated, t2, nil),
			limitEvent(570, 27, ledger.EventSubmitted, t2, nil),
		)
		f.led.putSize(570, ledger.Size{})
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: t2, Rules: r}); err != nil {
			t.Fatalf("check after pending size became ready: %v", err)
		}
		rows = limitRowsByKey(t, f.db, unit18Key)
		if len(rows) != 1 || rows[0].ID != row18.ID {
			t.Fatalf("unit 18 rows after ready size = %+v, want row %d", rows, row18.ID)
		}
		if rows[0].Text != "Unit 18 (example/app#48 Pending unit): submission changed 3500 lines of code; limit 3000 (submitted, event 500)" {
			t.Errorf("unit 18 text after ready size = %q, want updated event 500 text", rows[0].Text)
		}
		if rows[0].NotifiedAt == nil || !rows[0].NotifiedAt.Equal(now) {
			t.Errorf("unit 18 notified_at after ready size = %v, want unchanged %v", rows[0].NotifiedAt, now)
		}
		if len(limitRowsByKey(t, f.db, "item/26/limit/submitted-code-lines")) != 0 {
			t.Errorf("unit 26 with missing size raised an anomaly")
		}
		if len(limitRowsByKey(t, f.db, "item/27/limit/submitted-code-lines")) != 0 {
			t.Errorf("unit 27 with empty size raised an anomaly")
		}
		if readyNotices := loadStandInNotices(t, f.db); len(readyNotices) != 2 {
			t.Errorf("notices after ready size = %d, want still 2", len(readyNotices))
		}

		t3 := now.Add(3 * time.Minute)
		cpAppendEvents(f.led, 18, limitEvent(520, 18, ledger.EventSubmitted, t3, nil))
		f.led.putSize(520, ledger.Size{State: ledger.SizeUnavailable})
		f.led.putSize(560, limitReady(3500, 0))
		f.led.putSize(570, limitReady(3500, 0))
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: t3, Rules: r}); err != nil {
			t.Fatalf("check after unavailable submission: %v", err)
		}
		rows = limitRowsByKey(t, f.db, unit18Key)
		if len(rows) != 1 || rows[0].ID != row18.ID || rows[0].ClearedAt == nil || !rows[0].ClearedAt.Equal(t3) {
			t.Errorf("unit 18 row after unavailable submission = %+v, want row %d cleared at %v", rows, row18.ID, t3)
		}
		unit26Rows := limitRowsByKey(t, f.db, "item/26/limit/submitted-code-lines")
		if len(unit26Rows) != 1 {
			t.Fatalf("unit 26 rows after ready size = %+v, want one", unit26Rows)
		}
		limitCheckRaised(t, unit26Rows[0], 26,
			"Unit 26 (example/app#50 Missing size): submission changed 3500 lines of code; limit 3000 (submitted, event 560)", t3)
		unit27Rows := limitRowsByKey(t, f.db, "item/27/limit/submitted-code-lines")
		if len(unit27Rows) != 1 {
			t.Fatalf("unit 27 rows after ready size = %+v, want one", unit27Rows)
		}
		limitCheckRaised(t, unit27Rows[0], 27,
			"Unit 27 (example/app#51 Empty size): submission changed 3500 lines of code; limit 3000 (submitted, event 570)", t3)
		notices = loadStandInNotices(t, f.db)
		if len(notices) != 4 {
			t.Fatalf("notices after units 26 and 27 raise = %d, want 4: %+v", len(notices), notices)
		}

		t4 := now.Add(4 * time.Minute)
		cpAppendEvents(f.led, 24, limitEvent(530, 24, ledger.EventSubmitted, t4, nil))
		f.led.putSize(530, ledger.Size{State: ledger.SizeNoCommits})
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: t4, Rules: r}); err != nil {
			t.Fatalf("check after no-commits submission: %v", err)
		}
		unit24Rows = limitRowsByKey(t, f.db, unit24Key)
		if len(unit24Rows) != 1 || unit24Rows[0].ID != row24.ID || unit24Rows[0].ClearedAt == nil || !unit24Rows[0].ClearedAt.Equal(t4) {
			t.Errorf("unit 24 row after no-commits = %+v, want row %d cleared at %v", unit24Rows, row24.ID, t4)
		}
		if notices := loadStandInNotices(t, f.db); len(notices) != 4 {
			t.Errorf("notices after no-commits = %d, want still 4", len(notices))
		}
	})

	t.Run("missing or empty size freezes until ready", func(t *testing.T) {
		t.Parallel()

		now := checkBase
		f := newLimitCheckFixture(t, now, limitOptions())
		limitAddProject(f, 1, "example/app", 101)
		limitSetBaseline(t, f.db, 0)
		key := "item/28/limit/submitted-code-lines"
		f.led.putItem(limitUnit(28, 1, 52, "Later size", 101))
		f.led.putEvents(28,
			limitEvent(300, 28, ledger.EventCreated, now.Add(-20*time.Minute), nil),
			limitEvent(400, 28, ledger.EventSubmitted, now.Add(-10*time.Minute), nil),
		)
		r := limitParseRules(t, limitAllRulesYAML)
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: r}); err != nil {
			t.Fatalf("first check: %v", err)
		}
		if rows := limitRowsByKey(t, f.db, key); len(rows) != 0 {
			t.Fatalf("rows with missing size = %+v, want none", rows)
		}

		t1 := now.Add(time.Minute)
		f.led.putSize(400, ledger.Size{State: ledger.SizePending})
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: t1, Rules: r}); err != nil {
			t.Fatalf("check with pending size: %v", err)
		}
		if rows := limitRowsByKey(t, f.db, key); len(rows) != 0 {
			t.Fatalf("rows with pending size = %+v, want none", rows)
		}

		t2 := now.Add(2 * time.Minute)
		f.led.putSize(400, limitReady(3500, 0))
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: t2, Rules: r}); err != nil {
			t.Fatalf("check with ready size: %v", err)
		}
		rows := limitRowsByKey(t, f.db, key)
		if len(rows) != 1 {
			t.Fatalf("rows with ready size = %+v, want one", rows)
		}
		row := rows[0]
		limitCheckRaised(t, row, 28,
			"Unit 28 (example/app#52 Later size): submission changed 3500 lines of code; limit 3000 (submitted, event 400)", t2)

		t3 := now.Add(3 * time.Minute)
		cpAppendEvents(f.led, 28, limitEvent(500, 28, ledger.EventSubmitted, t3, nil))
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: t3, Rules: r}); err != nil {
			t.Fatalf("check with missing new size: %v", err)
		}
		rows = limitRowsByKey(t, f.db, key)
		if len(rows) != 1 || rows[0].ID != row.ID || rows[0].ClearedAt != nil || rows[0].Text != row.Text {
			t.Fatalf("row with missing new size = %+v, want unchanged row %d", rows, row.ID)
		}

		t4 := now.Add(4 * time.Minute)
		f.led.putSize(500, ledger.Size{})
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: t4, Rules: r}); err != nil {
			t.Fatalf("check with empty new size: %v", err)
		}
		rows = limitRowsByKey(t, f.db, key)
		if len(rows) != 1 || rows[0].ID != row.ID || rows[0].ClearedAt != nil || rows[0].Text != row.Text {
			t.Fatalf("row with empty new size = %+v, want unchanged row %d", rows, row.ID)
		}

		t5 := now.Add(5 * time.Minute)
		f.led.putSize(500, limitReady(3600, 0))
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: t5, Rules: r}); err != nil {
			t.Fatalf("check after new size ready: %v", err)
		}
		rows = limitRowsByKey(t, f.db, key)
		if len(rows) != 1 || rows[0].ID != row.ID || rows[0].ClearedAt != nil {
			t.Fatalf("row after new size ready = %+v, want row %d live", rows, row.ID)
		}
		if rows[0].Text != "Unit 28 (example/app#52 Later size): submission changed 3600 lines of code; limit 3000 (submitted, event 500)" {
			t.Errorf("row text after new size ready = %q, want event 500 text", rows[0].Text)
		}
		if notices := loadStandInNotices(t, f.db); len(notices) != 1 {
			t.Errorf("notices after new size ready = %d, want 1", len(notices))
		}
	})
}

// TestCheckLimitBaselineUpgrade checks events recorded before limits started are not checked until a newer plan change arrives.
func TestCheckLimitBaselineUpgrade(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := newLimitCheckFixture(t, now, limitOptions())
	limitAddProject(f, 1, "example/app", 101)
	f.led.putItem(limitUnit(20, 1, 53, "Upgraded unit", 101))
	f.led.putEvents(20,
		limitEvent(100, 20, ledger.EventCreated, now.Add(-2*time.Hour), nil),
		limitEvent(110, 20, ledger.EventDispatched, now.Add(-time.Hour), limitMetric(rules.LimitPlanWorkItems, 9)),
	)
	r := limitParseRules(t, limitWorkItemsRulesYAML)
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: r}); err != nil {
		t.Fatalf("first check after upgrade: %v", err)
	}
	if rows := limitRowsByKey(t, f.db, "item/20/limit/plan-work-items"); len(rows) != 0 {
		t.Fatalf("rows after upgrade with pre-existing dispatch = %+v, want none", rows)
	}
	pos, ok := lpBaselinePosition(t, f.db)
	if !ok || pos.Seq != 110 {
		t.Fatalf("limits baseline = %+v (present=%v), want seq 110", pos, ok)
	}
	if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
		t.Errorf("notices after upgrade check = %+v, want none", notices)
	}

	later := now.Add(time.Minute)
	cpAppendEvents(f.led, 20, limitEvent(120, 20, ledger.EventReplanned, later, limitMetric(rules.LimitPlanWorkItems, 9)))
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: later, Rules: r}); err != nil {
		t.Fatalf("check after plan change: %v", err)
	}
	rows := limitRowsByKey(t, f.db, "item/20/limit/plan-work-items")
	if len(rows) != 1 {
		t.Fatalf("rows after plan change = %+v, want one", rows)
	}
	limitCheckRaised(t, rows[0], 20,
		"Unit 20 (example/app#53 Upgraded unit): plan has 9 work items; limit 7 (replanned, event 120)", later)
	if pos, ok := lpBaselinePosition(t, f.db); !ok || pos.Seq != 110 {
		t.Errorf("limits baseline after plan change = %+v (present=%v), want seq 110", pos, ok)
	}
	notices := loadStandInNotices(t, f.db)
	if len(notices) != 1 {
		t.Fatalf("notices after plan change = %d, want 1", len(notices))
	}
}

// TestLimitRulesFiltering checks unconfigured limits are ignored, removing limits clears rows, and invalid rules freeze rows.
func TestLimitRulesFiltering(t *testing.T) {
	t.Parallel()

	t.Run("unconfigured submission limit is ignored and removing limits clears rows", func(t *testing.T) {
		t.Parallel()

		now := checkBase
		f := newLimitCheckFixture(t, now, limitOptions())
		limitAddProject(f, 1, "example/app", 101)
		limitSetBaseline(t, f.db, 0)
		planKey := "item/30/limit/plan-work-items"
		f.led.putItem(limitUnit(30, 1, 54, "Work items only", 101))
		f.led.putEvents(30,
			limitEvent(300, 30, ledger.EventCreated, now.Add(-20*time.Minute), nil),
			limitEvent(312, 30, ledger.EventDispatched, now.Add(-15*time.Minute), limitMetric(rules.LimitPlanWorkItems, 10)),
		)
		f.led.putItem(limitUnit(31, 1, 55, "Large submission", 101))
		f.led.putEvents(31,
			limitEvent(310, 31, ledger.EventCreated, now.Add(-20*time.Minute), nil),
			limitEvent(330, 31, ledger.EventSubmitted, now.Add(-10*time.Minute), nil),
		)
		f.led.putSize(330, limitReady(9000, 0))
		r := limitParseRules(t, limitWorkItemsRulesYAML)
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: r}); err != nil {
			t.Fatalf("check with plan-work-items rule only: %v", err)
		}
		rows := limitRowsByKey(t, f.db, planKey)
		if len(rows) != 1 {
			t.Fatalf("plan-work-items rows = %+v, want one", rows)
		}
		if len(limitRowsByKey(t, f.db, "item/31/limit/submitted-code-lines")) != 0 {
			t.Errorf("submitted-code-lines was checked without a configured submitted limit")
		}
		if calls := gatherCallsByMethod(f.led.calls, "SizeOfMany"); len(calls) != 0 {
			t.Errorf("SizeOfMany calls = %+v, want none without submitted limit", calls)
		}
		if notices := loadStandInNotices(t, f.db); len(notices) != 1 {
			t.Fatalf("notices = %d, want 1", len(notices))
		}

		later := now.Add(time.Minute)
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: later, Rules: checkEmptyRules(t)}); err != nil {
			t.Fatalf("check after removing limits: %v", err)
		}
		rows = limitRowsByKey(t, f.db, planKey)
		if len(rows) != 1 || rows[0].ClearedAt == nil || !rows[0].ClearedAt.Equal(later) {
			t.Errorf("rows after removing limits = %+v, want cleared at %v", rows, later)
		}
		current, err := f.svc.Current(f.db, []external.ProjectID{1}, nil)
		if err != nil || len(current) != 0 {
			t.Errorf("Current after removing limits = %+v, %v; want empty", current, err)
		}
		if notices := loadStandInNotices(t, f.db); len(notices) != 1 {
			t.Errorf("notices after removing limits = %d, want 1", len(notices))
		}
	})

	t.Run("nil rules keep rows and raise rules-invalid", func(t *testing.T) {
		t.Parallel()

		now := checkBase
		f := newLimitCheckFixture(t, now, limitOptions())
		limitAddProject(f, 1, "example/app", 101)
		limitSetBaseline(t, f.db, 0)
		key := "item/32/limit/plan-work-items"
		f.led.putItem(limitUnit(32, 1, 56, "Valid rules unit", 101))
		f.led.putEvents(32,
			limitEvent(300, 32, ledger.EventCreated, now.Add(-20*time.Minute), nil),
			limitEvent(312, 32, ledger.EventDispatched, now.Add(-15*time.Minute), limitMetric(rules.LimitPlanWorkItems, 10)),
		)
		r := limitParseRules(t, limitWorkItemsRulesYAML)
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: r}); err != nil {
			t.Fatalf("first check: %v", err)
		}
		rows := limitRowsByKey(t, f.db, key)
		if len(rows) != 1 {
			t.Fatalf("rows = %+v, want one", rows)
		}
		existing := rows[0]
		if notices := loadStandInNotices(t, f.db); len(notices) != 1 {
			t.Fatalf("notices = %d, want 1", len(notices))
		}

		later := now.Add(time.Minute)
		problem := "invalid rules file"
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: later, Rules: nil, RulesProblem: problem}); err != nil {
			t.Fatalf("check with nil rules: %v", err)
		}
		rows = limitRowsByKey(t, f.db, key)
		if len(rows) != 1 || rows[0].ID != existing.ID || rows[0].Text != existing.Text ||
			rows[0].ClearedAt != nil || rows[0].RaisedAt == nil || !rows[0].RaisedAt.Equal(now) ||
			rows[0].NotifiedAt == nil || !rows[0].NotifiedAt.Equal(now) {
			t.Errorf("over-limit row after nil rules = %+v, want unchanged row %d", rows, existing.ID)
		}
		all := loadCheckAnomalies(t, f.db)
		var rulesRow anomalyRow
		found := false
		for _, row := range all {
			if row.Kind == KindRulesInvalid {
				rulesRow = row
				found = true
			}
		}
		if !found {
			t.Fatalf("no rules-invalid row after nil rules; anomalies = %+v", all)
		}
		if rulesRow.Key != "file" || rulesRow.Text != problem || rulesRow.Since != later ||
			rulesRow.RaisedAt == nil || !rulesRow.RaisedAt.Equal(later) || rulesRow.NotifiedAt == nil || !rulesRow.NotifiedAt.Equal(later) {
			t.Errorf("rules-invalid row = %+v, want key file text %q raised and notified at %v", rulesRow, problem, later)
		}
		notices := loadStandInNotices(t, f.db)
		if len(notices) != 2 {
			t.Fatalf("notices after nil rules = %d, want 2: %+v", len(notices), notices)
		}
		rulesNotice := notices[1]
		if rulesNotice.ItemID != 0 || !rulesNotice.At.Equal(later) || rulesNotice.Text != fmt.Sprintf("%d  %s", rulesRow.ID, problem) {
			t.Errorf("rules-invalid notice = %+v, want key item 0 at %v with rules message", rulesNotice, later)
		}
		if !slices.Equal(noticeRowRecipients(t, rulesNotice), []session.SessionID{101}) {
			t.Errorf("rules-invalid notice recipients = %v, want [101]", noticeRowRecipients(t, rulesNotice))
		}
		current, err := f.svc.Current(f.db, []external.ProjectID{1}, nil)
		if err != nil {
			t.Fatalf("Current after nil rules: %v", err)
		}
		if len(current) != 2 || current[0].ID != existing.ID || current[1].ID != rulesRow.ID {
			t.Errorf("Current after nil rules = %+v, want rows %d and %d", current, existing.ID, rulesRow.ID)
		}
	})

	t.Run("invalid limit rules parse as errors and raise rules-invalid", func(t *testing.T) {
		t.Parallel()

		for _, tc := range []struct {
			name string
			body string
		}{
			{name: "zero max", body: "limits:\n  - {limit: plan-work-items, max: 0}\n"},
			{name: "non integer max", body: "limits:\n  - {limit: plan-work-items, max: 3k}\n"},
			{name: "unknown limit name", body: "limits:\n  - {limit: plan-files, max: 7}\n"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				_, parseErr := rules.Parse([]byte(checkEmptyRulesYAML + tc.body))
				if parseErr == nil {
					t.Fatalf("rules.Parse accepted invalid limits %q", tc.body)
				}
				now := checkBase
				f := newLimitCheckFixture(t, now, limitOptions())
				limitAddProject(f, 1, "example/app", 101)
				if err := f.svc.check(t.Context(), checkRequest{
					Project: 1, Now: now, Rules: nil, RulesProblem: parseErr.Error(),
				}); err != nil {
					t.Fatalf("check with invalid limits: %v", err)
				}
				rows := loadCheckAnomalies(t, f.db)
				if len(rows) != 1 || rows[0].Kind != KindRulesInvalid || rows[0].Text != parseErr.Error() {
					t.Errorf("anomalies with invalid limits = %+v, want rules-invalid with parse error", rows)
				}
			})
		}
	})

	t.Run("only units are checked", func(t *testing.T) {
		t.Parallel()

		now := checkBase
		f := newLimitCheckFixture(t, now, limitOptions())
		limitAddProject(f, 1, "example/app", 101)
		limitSetBaseline(t, f.db, 0)
		r := limitParseRules(t, limitAllRulesYAML)
		task := ledger.Item{ID: 1, Project: 1, Kind: ledger.KindTask, Title: "Task", Owner: 101, Status: ledger.EventDispatched}
		f.led.putItem(task)
		f.led.putEvents(1,
			limitEvent(200, 1, ledger.EventCreated, now.Add(-20*time.Minute), nil),
			limitEvent(210, 1, ledger.EventDispatched, now.Add(-15*time.Minute), map[string]float64{
				rules.LimitPlanWorkItems: 10,
				rules.LimitPlanCodeLines: 5000,
			}),
		)
		unit := limitUnit(3, 1, 50, "Checked unit", 101)
		f.led.putItem(unit)
		f.led.putEvents(3,
			limitEvent(300, 3, ledger.EventCreated, now.Add(-20*time.Minute), nil),
			limitEvent(310, 3, ledger.EventDispatched, now.Add(-15*time.Minute), limitMetric(rules.LimitPlanWorkItems, 8)),
		)
		workItem := ledger.Item{ID: 4, Parent: 3, Project: 1, Kind: ledger.KindWorkItem, Title: "Work item", Owner: 101, Status: ledger.EventSubmitted}
		f.led.putItem(workItem)
		f.led.putEvents(4,
			limitEvent(320, 4, ledger.EventCreated, now.Add(-20*time.Minute), nil),
			limitEvent(330, 4, ledger.EventReplanned, now.Add(-15*time.Minute), limitMetric(rules.LimitPlanCodeLines, 5000)),
			limitEvent(340, 4, ledger.EventSubmitted, now.Add(-10*time.Minute), nil),
		)
		f.led.putSize(340, limitReady(9000, 0))
		ended := limitUnit(5, 1, 51, "Ended unit", 101)
		ended.Ended = true
		ended.EndedAt = now.Add(-time.Hour)
		f.led.putItem(ended)
		f.led.putEvents(5,
			limitEvent(350, 5, ledger.EventCreated, now.Add(-2*time.Hour), nil),
			limitEvent(360, 5, ledger.EventDispatched, now.Add(-90*time.Minute), limitMetric(rules.LimitPlanWorkItems, 10)),
			limitEvent(370, 5, ledger.EventLanded, now.Add(-time.Hour), nil),
		)
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: r}); err != nil {
			t.Fatalf("check: %v", err)
		}
		rows := loadCheckAnomalies(t, f.db)
		if len(rows) != 1 {
			t.Fatalf("anomalies = %d, want only the open unit's row: %+v", len(rows), rows)
		}
		limitCheckRaised(t, rows[0], 3,
			"Unit 3 (example/app#50 Checked unit): plan has 8 work items; limit 7 (dispatched, event 310)", now)
	})
}

// TestLimitNoticeMerging checks over-limit notices merge by project kind and recipients and set the item only when shared.
func TestLimitNoticeMerging(t *testing.T) {
	t.Parallel()

	t.Run("same item multiple limits name the item", func(t *testing.T) {
		t.Parallel()

		now := checkBase
		jf := newJudgeFixture(now)
		jf.in.Rules = limitParseRules(t, limitAllRulesYAML)
		unit := jf.item(ledger.KindUnit, 0, 44, "Export to CSV")
		jf.record(unit, ledger.EventRecord{
			ID:    312,
			Event: ledger.EventDispatched,
			Metrics: map[string]float64{
				rules.LimitPlanWorkItems: 10,
				rules.LimitPlanCodeLines: 4000,
			},
		})
		submitted := jf.record(unit, ledger.EventRecord{ID: 330, Event: ledger.EventSubmitted})
		jf.in.Sizes = map[ledger.EventID]ledger.Size{submitted: limitReady(4000, 200)}

		f := newLimitCheckFixture(t, now, limitOptions())
		limitAddProject(f, 1, "example/app", 101)
		limitSetBaseline(t, f.db, 0)
		limitCopyJudgeFixture(t, f.led, jf, map[ledger.ItemID]session.SessionID{unit: 101})
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: jf.in.Rules}); err != nil {
			t.Fatalf("check: %v", err)
		}
		rows := loadCheckAnomalies(t, f.db)
		if len(rows) != 3 {
			t.Fatalf("anomalies = %d, want 3: %+v", len(rows), rows)
		}
		byKey := make(map[string]anomalyRow, len(rows))
		for _, row := range rows {
			byKey[row.Key] = row
		}
		limitCheckRaised(t, byKey["item/1/limit/plan-work-items"], 1,
			"Unit 1 (example/app#44 Export to CSV): plan has 10 work items; limit 7 (dispatched, event 312)", now)
		limitCheckRaised(t, byKey["item/1/limit/plan-code-lines"], 1,
			"Unit 1 (example/app#44 Export to CSV): plan estimates 4000 lines of code; limit 3000 (dispatched, event 312)", now)
		limitCheckRaised(t, byKey["item/1/limit/submitted-code-lines"], 1,
			"Unit 1 (example/app#44 Export to CSV): submission changed 4200 lines of code; limit 3000 (submitted, event 330)", now)

		notices := loadStandInNotices(t, f.db)
		if len(notices) != 1 {
			t.Fatalf("notices = %d, want 1: %+v", len(notices), notices)
		}
		notice := notices[0]
		if notice.ProjectID != 1 || notice.ItemID != 1 {
			t.Errorf("notice project=%d item=%d, want 1 and 1", notice.ProjectID, notice.ItemID)
		}
		if !slices.Equal(noticeRowRecipients(t, notice), []session.SessionID{101}) {
			t.Errorf("notice recipients = %v, want [101]", noticeRowRecipients(t, notice))
		}
		wantLines := make([]string, len(rows))
		wantIDs := make([]int64, len(rows))
		for i, row := range rows {
			wantLines[i] = limitNoticeLine(row)
			wantIDs[i] = int64(row.ID)
		}
		if want := strings.Join(wantLines, "\n"); notice.Text != want {
			t.Errorf("notice text = %q, want %q", notice.Text, want)
		}
		if ids := noticeRowDataIDs(t, notice); !slices.Equal(ids, wantIDs) {
			t.Errorf("notice data ids = %v, want %v", ids, wantIDs)
		}
	})

	t.Run("different items with same owner merge without an item", func(t *testing.T) {
		t.Parallel()

		now := checkBase
		f := newLimitCheckFixture(t, now, limitOptions())
		limitAddProject(f, 1, "example/app", 101)
		limitSetBaseline(t, f.db, 0)
		for _, unit := range []struct {
			id    ledger.ItemID
			issue int
			title string
		}{{15, 44, "First unit"}, {16, 45, "Second unit"}} {
			f.led.putItem(limitUnit(unit.id, 1, unit.issue, unit.title, 101))
			f.led.putEvents(unit.id,
				limitEvent(ledger.EventID(unit.id*10), unit.id, ledger.EventCreated, now.Add(-20*time.Minute), nil),
				limitEvent(ledger.EventID(unit.id*10+1), unit.id, ledger.EventDispatched, now.Add(-15*time.Minute), limitMetric(rules.LimitPlanWorkItems, 10)),
			)
		}
		r := limitParseRules(t, limitWorkItemsRulesYAML)
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: r}); err != nil {
			t.Fatalf("check: %v", err)
		}
		rows := loadCheckAnomalies(t, f.db)
		if len(rows) != 2 {
			t.Fatalf("anomalies = %d, want 2: %+v", len(rows), rows)
		}
		notices := loadStandInNotices(t, f.db)
		if len(notices) != 1 {
			t.Fatalf("notices = %d, want 1: %+v", len(notices), notices)
		}
		notice := notices[0]
		if notice.ItemID != 0 {
			t.Errorf("notice item = %d, want 0 for different items", notice.ItemID)
		}
		if want := limitNoticeLine(rows[0]) + "\n" + limitNoticeLine(rows[1]); notice.Text != want {
			t.Errorf("notice text = %q, want %q", notice.Text, want)
		}
		if ids := noticeRowDataIDs(t, notice); !slices.Equal(ids, []int64{int64(rows[0].ID), int64(rows[1].ID)}) {
			t.Errorf("notice data ids = %v, want [%d %d]", ids, rows[0].ID, rows[1].ID)
		}
	})

	t.Run("different owners split notices", func(t *testing.T) {
		t.Parallel()

		now := checkBase
		f := newLimitCheckFixture(t, now, limitOptions())
		limitAddProject(f, 1, "example/app", 101)
		limitSetBaseline(t, f.db, 0)
		f.led.putOwners(1, 101, 102)
		f.led.putItem(limitUnit(15, 1, 44, "Owner one", 101))
		f.led.putEvents(15,
			limitEvent(300, 15, ledger.EventCreated, now.Add(-20*time.Minute), nil),
			limitEvent(310, 15, ledger.EventDispatched, now.Add(-15*time.Minute), limitMetric(rules.LimitPlanWorkItems, 10)),
		)
		f.led.putItem(limitUnit(16, 1, 45, "Owner two", 102))
		f.led.putEvents(16,
			limitEvent(320, 16, ledger.EventCreated, now.Add(-20*time.Minute), nil),
			limitEvent(330, 16, ledger.EventDispatched, now.Add(-15*time.Minute), limitMetric(rules.LimitPlanWorkItems, 10)),
		)
		r := limitParseRules(t, limitWorkItemsRulesYAML)
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: r}); err != nil {
			t.Fatalf("check: %v", err)
		}
		rows := limitRowsByKey(t, f.db, "item/15/limit/plan-work-items")
		if len(rows) != 1 {
			t.Fatalf("unit 15 rows = %+v, want one", rows)
		}
		row15 := rows[0]
		rows = limitRowsByKey(t, f.db, "item/16/limit/plan-work-items")
		if len(rows) != 1 {
			t.Fatalf("unit 16 rows = %+v, want one", rows)
		}
		row16 := rows[0]
		notices := loadStandInNotices(t, f.db)
		if len(notices) != 2 {
			t.Fatalf("notices = %d, want 2: %+v", len(notices), notices)
		}
		if notices[0].ItemID != 15 || notices[0].Text != limitNoticeLine(row15) || !slices.Equal(noticeRowRecipients(t, notices[0]), []session.SessionID{101}) {
			t.Errorf("notice 0 = %+v, want unit 15 to owner 101: %q", notices[0], limitNoticeLine(row15))
		}
		if notices[1].ItemID != 16 || notices[1].Text != limitNoticeLine(row16) || !slices.Equal(noticeRowRecipients(t, notices[1]), []session.SessionID{102}) {
			t.Errorf("notice 1 = %+v, want unit 16 to owner 102: %q", notices[1], limitNoticeLine(row16))
		}
	})
}

// TestLimitDismissDecisionsAndRecipients checks dismiss decisions group by project and item and Current recipients follow owner changes.
func TestLimitDismissDecisionsAndRecipients(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := newLimitCheckFixture(t, now, limitOptions())
	limitAddProject(f, 1, "example/app", 101)
	limitAddProject(f, 2, "example/other", 201)
	limitSetBaseline(t, f.db, 0)
	r := limitParseRules(t, limitAllRulesYAML)

	f.led.putItem(limitUnit(15, 1, 44, "Export to CSV", 101))
	f.led.putEvents(15,
		limitEvent(300, 15, ledger.EventCreated, now.Add(-20*time.Minute), nil),
		limitEvent(310, 15, ledger.EventDispatched, now.Add(-15*time.Minute), map[string]float64{
			rules.LimitPlanWorkItems: 10,
			rules.LimitPlanCodeLines: 4000,
		}),
	)
	f.led.putItem(limitUnit(20, 2, 45, "Other export", 201))
	f.led.putEvents(20,
		limitEvent(320, 20, ledger.EventCreated, now.Add(-20*time.Minute), nil),
		limitEvent(330, 20, ledger.EventDispatched, now.Add(-15*time.Minute), limitMetric(rules.LimitPlanWorkItems, 10)),
	)

	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: r}); err != nil {
		t.Fatalf("check project 1: %v", err)
	}
	current, err := f.svc.Current(f.db, []external.ProjectID{1}, nil)
	if err != nil {
		t.Fatalf("Current project 1: %v", err)
	}
	if len(current) != 2 {
		t.Fatalf("Current project 1 = %d anomalies, want 2: %+v", len(current), current)
	}
	for _, anomaly := range current {
		if !slices.Equal(anomaly.Recipients, []session.SessionID{101}) {
			t.Errorf("Current project 1 before owner change: anomaly %d recipients = %v, want [101]", anomaly.ID, anomaly.Recipients)
		}
	}
	limitUpdateItem(t, f.led, 15, func(it *ledger.Item) { it.Owner = 102 })
	current, err = f.svc.Current(f.db, []external.ProjectID{1}, nil)
	if err != nil {
		t.Fatalf("Current project 1 after owner change: %v", err)
	}
	for _, anomaly := range current {
		if !slices.Equal(anomaly.Recipients, []session.SessionID{102}) {
			t.Errorf("Current project 1 after owner change: anomaly %d recipients = %v, want [102]", anomaly.ID, anomaly.Recipients)
		}
	}

	if checkErr := f.svc.check(t.Context(), checkRequest{Project: 2, Now: now, Rules: r}); checkErr != nil {
		t.Fatalf("check project 2: %v", checkErr)
	}
	currentOther, err := f.svc.Current(f.db, []external.ProjectID{2}, nil)
	if err != nil {
		t.Fatalf("Current project 2: %v", err)
	}
	if len(currentOther) != 1 || !slices.Equal(currentOther[0].Recipients, []session.SessionID{201}) {
		t.Fatalf("Current project 2 = %+v, want one anomaly for owner 201", currentOther)
	}

	project1Rows := make([]anomalyRow, 0, 2)
	var project2Row anomalyRow
	for _, row := range loadCheckAnomalies(t, f.db) {
		switch row.ProjectID {
		case 1:
			project1Rows = append(project1Rows, row)
		case 2:
			project2Row = row
		}
	}
	if len(project1Rows) != 2 || project2Row.ID == 0 {
		t.Fatalf("loaded rows project1=%+v project2=%+v, want two and one", project1Rows, project2Row)
	}
	slices.SortFunc(project1Rows, func(a, b anomalyRow) int {
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})

	notices := loadStandInNotices(t, f.db)
	if len(notices) != 2 {
		t.Fatalf("notices = %d, want 2: %+v", len(notices), notices)
	}
	if notices[0].ProjectID != 1 || notices[0].ItemID != 15 ||
		notices[0].Text != limitNoticeLine(project1Rows[0])+"\n"+limitNoticeLine(project1Rows[1]) ||
		!slices.Equal(noticeRowRecipients(t, notices[0]), []session.SessionID{101}) {
		t.Errorf("project 1 notice = %+v, want item 15 to owner 101 with both lines", notices[0])
	}
	if notices[1].ProjectID != 2 || notices[1].ItemID != 20 ||
		notices[1].Text != limitNoticeLine(project2Row) ||
		!slices.Equal(noticeRowRecipients(t, notices[1]), []session.SessionID{201}) {
		t.Errorf("project 2 notice = %+v, want item 20 to owner 201", notices[1])
	}

	later := now.Add(time.Minute)
	ids := []AnomalyID{project1Rows[0].ID, project1Rows[1].ID, project2Row.ID}
	dismissed, gone, err := runDismissTest(t, f.db, f.svc, 77, ids, "keep both", later)
	if err != nil {
		t.Fatalf("dismiss: %v", err)
	}
	if !slices.Equal(dismissed, ids) || len(gone) != 0 {
		t.Errorf("dismiss returned dismissed=%v gone=%v, want %v []", dismissed, gone, ids)
	}
	decisions := dismissTestDecisions(t, f.db)
	if len(decisions) != 2 {
		t.Fatalf("decisions = %d, want 2: %+v", len(decisions), decisions)
	}
	question1 := fmt.Sprintf("anomaly %d: %s\nanomaly %d: %s", project1Rows[0].ID, project1Rows[0].Text, project1Rows[1].ID, project1Rows[1].Text)
	assertDismissTestDecision(t, decisions[0], 1, 15, question1, "keep both", 77, later)
	assertDismissTestDecision(t, decisions[1], 2, 20, fmt.Sprintf("anomaly %d: %s", project2Row.ID, project2Row.Text), "keep both", 77, later)
	if _, decisionCalls := limitLedgerCalls(t, f.led); decisionCalls != 2 {
		t.Errorf("AddDecision calls = %d, want 2 grouped decisions", decisionCalls)
	}
	if current, err := f.svc.Current(f.db, []external.ProjectID{1, 2}, nil); err != nil || len(current) != 0 {
		t.Errorf("Current after dismiss = %+v, %v; want empty", current, err)
	}
}

// TestCheckLimitLedgerUnchanged checks a check with over-limit dispatch, replan and submission writes only reconcile records.
func TestCheckLimitLedgerUnchanged(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := newLimitCheckFixture(t, now, limitOptions())
	limitAddProject(f, 1, "example/app", 101)
	limitSetBaseline(t, f.db, 0)
	f.led.putItem(limitUnit(15, 1, 44, "Large unit", 101))
	f.led.putEvents(15,
		limitEvent(300, 15, ledger.EventCreated, now.Add(-20*time.Minute), nil),
		limitEvent(312, 15, ledger.EventDispatched, now.Add(-15*time.Minute), limitMetric(rules.LimitPlanWorkItems, 10)),
		limitEvent(320, 15, ledger.EventReplanned, now.Add(-12*time.Minute), limitMetric(rules.LimitPlanCodeLines, 5000)),
		limitEvent(330, 15, ledger.EventSubmitted, now.Add(-10*time.Minute), nil),
	)
	f.led.putSize(330, limitReady(4000, 200))
	before := limitLedgerSnapshotOf(t, f.led)

	r := limitParseRules(t, limitAllRulesYAML)
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: r}); err != nil {
		t.Fatalf("check: %v", err)
	}
	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 3 {
		t.Fatalf("anomalies = %d, want 3: %+v", len(rows), rows)
	}
	byKey := make(map[string]anomalyRow, len(rows))
	for _, row := range rows {
		byKey[row.Key] = row
	}
	limitCheckRaised(t, byKey["item/15/limit/plan-work-items"], 15,
		"Unit 15 (example/app#44 Large unit): plan has 10 work items; limit 7 (dispatched, event 312)", now)
	limitCheckRaised(t, byKey["item/15/limit/plan-code-lines"], 15,
		"Unit 15 (example/app#44 Large unit): plan estimates 5000 lines of code; limit 3000 (replanned, event 320)", now)
	limitCheckRaised(t, byKey["item/15/limit/submitted-code-lines"], 15,
		"Unit 15 (example/app#44 Large unit): submission changed 4200 lines of code; limit 3000 (submitted, event 330)", now)
	if notices := loadStandInNotices(t, f.db); len(notices) != 1 || notices[0].ItemID != 15 {
		t.Errorf("notices = %+v, want one merged notice for unit 15", notices)
	}

	after := limitLedgerSnapshotOf(t, f.led)
	if !reflect.DeepEqual(before, after) {
		t.Errorf("ledger snapshot changed during check:\nbefore: %+v\nafter:  %+v", before, after)
	}
	calls, decisions := limitLedgerCalls(t, f.led)
	if decisions != 0 {
		t.Errorf("AddDecision calls = %d, want 0 during a check", decisions)
	}
	if len(calls) == 0 {
		t.Fatal("check made no ledger calls, cannot verify read-only access")
	}
	for _, call := range calls {
		if !limitReadLedgerMethods[call.Method] {
			t.Errorf("check called non-read ledger method %q", call.Method)
		}
	}
}

// TestCheckLimitImmediateScope checks an immediate check only processes over-limit rows inside its task scope.
func TestCheckLimitImmediateScope(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := newLimitCheckFixture(t, now, limitOptions())
	limitAddProject(f, 1, "example/app", 101)
	limitSetBaseline(t, f.db, 0)
	r := limitParseRules(t, limitWorkItemsRulesYAML)

	f.led.putItem(ledger.Item{ID: 1, Project: 1, Kind: ledger.KindTask, Title: "Completed task", Owner: 101, Status: ledger.EventCompleted, Ended: true, EndedAt: now.Add(-time.Hour)})
	f.led.putEvents(1, limitEvent(200, 1, ledger.EventCreated, now.Add(-2*time.Hour), nil))
	f.led.putItem(ledger.Item{ID: 10, Parent: 1, Project: 1, Kind: ledger.KindUnit, Title: "In scope unit", Issue: 44, Owner: 101, Status: ledger.EventDispatched})
	f.led.putEvents(10,
		limitEvent(300, 10, ledger.EventCreated, now.Add(-20*time.Minute), nil),
		limitEvent(310, 10, ledger.EventDispatched, now.Add(-15*time.Minute), limitMetric(rules.LimitPlanWorkItems, 10)),
	)
	f.led.putItem(ledger.Item{ID: 2, Project: 1, Kind: ledger.KindTask, Title: "Other task", Owner: 101, Status: ledger.EventStarted})
	f.led.putItem(ledger.Item{ID: 20, Parent: 2, Project: 1, Kind: ledger.KindUnit, Title: "Out of scope unit", Issue: 45, Owner: 101, Status: ledger.EventDispatched})
	f.led.putEvents(20,
		limitEvent(320, 20, ledger.EventCreated, now.Add(-20*time.Minute), nil),
		limitEvent(330, 20, ledger.EventDispatched, now.Add(-15*time.Minute), limitMetric(rules.LimitPlanWorkItems, 10)),
	)
	f.led.putItem(ledger.Item{ID: 21, Parent: 2, Project: 1, Kind: ledger.KindUnit, Title: "Out of scope over", Issue: 46, Owner: 101, Status: ledger.EventDispatched})
	f.led.putEvents(21,
		limitEvent(340, 21, ledger.EventCreated, now.Add(-20*time.Minute), nil),
		limitEvent(350, 21, ledger.EventDispatched, now.Add(-15*time.Minute), limitMetric(rules.LimitPlanWorkItems, 10)),
	)

	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: r}); err != nil {
		t.Fatalf("scheduled check: %v", err)
	}
	key10 := "item/10/limit/plan-work-items"
	key20 := "item/20/limit/plan-work-items"
	key21 := "item/21/limit/plan-work-items"
	rows10 := limitRowsByKey(t, f.db, key10)
	rows20 := limitRowsByKey(t, f.db, key20)
	rows21 := limitRowsByKey(t, f.db, key21)
	if len(rows10) != 1 || len(rows20) != 1 || len(rows21) != 1 {
		t.Fatalf("rows after scheduled check: unit10=%+v unit20=%+v unit21=%+v, want one each", rows10, rows20, rows21)
	}
	row10, row20, row21 := rows10[0], rows20[0], rows21[0]
	noticesBefore := len(loadStandInNotices(t, f.db))
	if noticesBefore != 1 {
		t.Fatalf("notices before immediate check = %d, want 1", noticesBefore)
	}

	later := now.Add(time.Minute)
	cpAppendEvents(f.led, 10, limitEvent(360, 10, ledger.EventReplanned, later, limitMetric(rules.LimitPlanWorkItems, 6)))
	cpAppendEvents(f.led, 20, limitEvent(370, 20, ledger.EventReplanned, later, limitMetric(rules.LimitPlanWorkItems, 6)))
	f.led.putItem(ledger.Item{ID: 22, Parent: 2, Project: 1, Kind: ledger.KindUnit, Title: "New out of scope", Issue: 47, Owner: 101, Status: ledger.EventDispatched})
	f.led.putEvents(22,
		limitEvent(380, 22, ledger.EventCreated, later, nil),
		limitEvent(390, 22, ledger.EventDispatched, later, limitMetric(rules.LimitPlanWorkItems, 9)),
	)

	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: later, Rules: r, Task: 1}); err != nil {
		t.Fatalf("immediate check: %v", err)
	}

	rows10 = limitRowsByKey(t, f.db, key10)
	if len(rows10) != 1 || rows10[0].ID != row10.ID || rows10[0].ClearedAt == nil || !rows10[0].ClearedAt.Equal(later) {
		t.Errorf("in-scope row after immediate check = %+v, want row %d cleared at %v", rows10, row10.ID, later)
	}
	rows20 = limitRowsByKey(t, f.db, key20)
	if len(rows20) != 1 || !reflect.DeepEqual(rows20[0], row20) {
		t.Errorf("out-of-scope row 20 after immediate check = %+v, want unchanged %+v", rows20, row20)
	}
	rows21 = limitRowsByKey(t, f.db, key21)
	if len(rows21) != 1 || !reflect.DeepEqual(rows21[0], row21) {
		t.Errorf("out-of-scope row 21 after immediate check = %+v, want unchanged %+v", rows21, row21)
	}
	if rows := limitRowsByKey(t, f.db, "item/22/limit/plan-work-items"); len(rows) != 0 {
		t.Errorf("out-of-scope unit 22 raised rows during immediate check: %+v", rows)
	}
	current, err := f.svc.Current(f.db, []external.ProjectID{1}, nil)
	if err != nil {
		t.Fatalf("Current after immediate check: %v", err)
	}
	if len(current) != 2 || current[0].ID != row20.ID || current[1].ID != row21.ID {
		t.Errorf("Current after immediate check = %+v, want rows %d and %d", current, row20.ID, row21.ID)
	}
	for _, anomaly := range current {
		if !slices.Equal(anomaly.Recipients, []session.SessionID{101}) {
			t.Errorf("Current anomaly %d recipients = %v, want [101]", anomaly.ID, anomaly.Recipients)
		}
	}
	if notices := loadStandInNotices(t, f.db); len(notices) != noticesBefore {
		t.Errorf("notices after immediate check = %d, want unchanged %d", len(notices), noticesBefore)
	}
	if pos, ok := lpBaselinePosition(t, f.db); !ok || pos.Seq != 0 {
		t.Errorf("limits baseline after immediate check = %+v (present=%v), want seq 0", pos, ok)
	}
}

// TestCheckLimitFailures checks read and write failures leave no anomalies, notices or new limits baseline.
func TestCheckLimitFailures(t *testing.T) {
	t.Parallel()

	t.Run("input read failures write nothing", func(t *testing.T) {
		t.Parallel()

		cases := []struct {
			name         string
			withBaseline bool
			configure    func(*checkFixture, error)
		}{
			{
				name: "facts read fails",
				configure: func(f *checkFixture, err error) {
					f.ext.failOn("Facts", err)
				},
			},
			{
				name: "events read fails",
				configure: func(f *checkFixture, err error) {
					f.led.failOn("EventsSince", err)
				},
			},
			{
				name: "later read after baseline computed fails",
				configure: func(f *checkFixture, err error) {
					f.led.failOn("Dependencies", err)
				},
			},
			{
				name:         "size read fails",
				withBaseline: true,
				configure: func(f *checkFixture, err error) {
					f.led.failOn("SizeOfMany", err)
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				sentinel := errors.New("input read failed")
				now := checkBase
				f := newLimitCheckFixture(t, now, limitOptions())
				limitAddProject(f, 1, "example/app", 101)
				if tc.withBaseline {
					limitSetBaseline(t, f.db, 0)
				}
				f.led.putItem(limitUnit(15, 1, 44, "Large unit", 101))
				f.led.putEvents(15,
					limitEvent(300, 15, ledger.EventCreated, now.Add(-20*time.Minute), nil),
					limitEvent(312, 15, ledger.EventDispatched, now.Add(-15*time.Minute), limitMetric(rules.LimitPlanWorkItems, 10)),
					limitEvent(330, 15, ledger.EventSubmitted, now.Add(-10*time.Minute), nil),
				)
				f.led.putSize(330, limitReady(3500, 0))
				tc.configure(f, sentinel)
				r := limitParseRules(t, limitAllRulesYAML)
				err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: r})
				if !errors.Is(err, sentinel) {
					t.Fatalf("check error = %v, want %v", err, sentinel)
				}
				if rows := loadCheckAnomalies(t, f.db); len(rows) != 0 {
					t.Errorf("anomalies after read failure = %+v, want none", rows)
				}
				if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
					t.Errorf("notices after read failure = %+v, want none", notices)
				}
				pos, ok := lpBaselinePosition(t, f.db)
				if tc.withBaseline {
					if !ok || pos.Seq != 0 {
						t.Errorf("limits baseline after size read failure = %+v (present=%v), want preserved seq 0", pos, ok)
					}
				} else if ok {
					t.Errorf("limits baseline after read failure = %+v, want absent", pos)
				}
				if pos, ok := checkFlowPosition(t, f.db, 1); ok {
					t.Errorf("flow position after read failure = %+v, want absent", pos)
				}
			})
		}
	})

	t.Run("first check write failure leaves no baseline", func(t *testing.T) {
		t.Parallel()

		now := checkBase
		fault := dbtest.NewWriteFault()
		faultModule := core.Module{Name: "test-limit-baseline-write-fault", Resources: []any{fault.Plugin()}}
		db := dbtest.Open(t, Module(Options{}), runnerTablesModule(t), faultModule)
		f := newCheckFixtureOnDB(t, db, now, limitOptions())
		limitAddProject(f, 1, "example/app", 101)
		f.led.putItem(limitUnit(15, 1, 44, "Large unit", 101))
		f.led.putEvents(15,
			limitEvent(300, 15, ledger.EventCreated, now.Add(-20*time.Minute), nil),
			limitEvent(312, 15, ledger.EventDispatched, now.Add(-15*time.Minute), limitMetric(rules.LimitPlanWorkItems, 10)),
		)
		r := limitParseRules(t, limitWorkItemsRulesYAML)
		req := checkRequest{Project: 1, Now: now, Rules: r}

		fault.Arm(1)
		err := f.svc.check(t.Context(), req)
		if !errors.Is(err, dbtest.ErrInjected) || !fault.Fired() {
			t.Fatalf("first write check error = %v (fired=%v), want injected failure", err, fault.Fired())
		}
		if rows := loadCheckAnomalies(t, f.db); len(rows) != 0 {
			t.Errorf("anomalies after first write failure = %+v, want none", rows)
		}
		if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
			t.Errorf("notices after first write failure = %+v, want none", notices)
		}
		if pos, ok := lpBaselinePosition(t, f.db); ok {
			t.Errorf("limits baseline after first write failure = %+v, want absent", pos)
		}
		if pos, ok := checkFlowPosition(t, f.db, 1); ok {
			t.Errorf("flow position after first write failure = %+v, want absent", pos)
		}

		dbtest.FailEachWrite(t, f.db, fault, func() error {
			return f.svc.check(t.Context(), req)
		})
		if pos, ok := lpBaselinePosition(t, f.db); !ok || pos.Seq != 312 {
			t.Errorf("limits baseline after FailEachWrite = %+v (present=%v), want seq 312", pos, ok)
		}
	})

	t.Run("mid-transaction write failure leaves no anomaly or notice", func(t *testing.T) {
		t.Parallel()

		now := checkBase
		fault := dbtest.NewWriteFault()
		faultModule := core.Module{Name: "test-limit-apply-write-fault", Resources: []any{fault.Plugin()}}
		db := dbtest.Open(t, Module(Options{}), runnerTablesModule(t), faultModule)
		f := newCheckFixtureOnDB(t, db, now, limitOptions())
		limitAddProject(f, 1, "example/app", 101)
		limitSetBaseline(t, f.db, 0)
		f.led.putItem(limitUnit(15, 1, 44, "First unit", 101))
		f.led.putEvents(15,
			limitEvent(300, 15, ledger.EventCreated, now.Add(-20*time.Minute), nil),
			limitEvent(310, 15, ledger.EventDispatched, now.Add(-15*time.Minute), limitMetric(rules.LimitPlanWorkItems, 10)),
		)
		f.led.putItem(limitUnit(16, 1, 45, "Second unit", 101))
		f.led.putEvents(16,
			limitEvent(320, 16, ledger.EventCreated, now.Add(-20*time.Minute), nil),
			limitEvent(330, 16, ledger.EventDispatched, now.Add(-15*time.Minute), limitMetric(rules.LimitPlanWorkItems, 9)),
		)
		r := limitParseRules(t, limitWorkItemsRulesYAML)
		req := checkRequest{Project: 1, Now: now, Rules: r}

		fault.Arm(1)
		err := f.svc.check(t.Context(), req)
		if !errors.Is(err, dbtest.ErrInjected) || !fault.Fired() {
			t.Fatalf("armed check error = %v (fired=%v), want injected failure", err, fault.Fired())
		}
		if rows := loadCheckAnomalies(t, f.db); len(rows) != 0 {
			t.Errorf("anomalies after armed failure = %+v, want none", rows)
		}
		if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
			t.Errorf("notices after armed failure = %+v, want none", notices)
		}
		if pos, ok := lpBaselinePosition(t, f.db); !ok || pos.Seq != 0 {
			t.Errorf("limits baseline after armed failure = %+v (present=%v), want preserved seq 0", pos, ok)
		}

		fault.Arm(0)
		dbtest.FailEachWrite(t, f.db, fault, func() error {
			return f.svc.check(t.Context(), req)
		})
		rows := loadCheckAnomalies(t, f.db)
		if len(rows) != 2 {
			t.Fatalf("anomalies after FailEachWrite = %d, want 2: %+v", len(rows), rows)
		}
		for _, row := range rows {
			if row.RaisedAt == nil || !row.RaisedAt.Equal(now) || row.NotifiedAt == nil || !row.NotifiedAt.Equal(now) {
				t.Errorf("anomaly after FailEachWrite = %+v, want raised and notified at %v", row, now)
			}
		}
		notices := loadStandInNotices(t, f.db)
		if len(notices) != 1 || notices[0].ItemID != 0 {
			t.Fatalf("notices after FailEachWrite = %+v, want one merged notice without item", notices)
		}
		if !strings.Contains(notices[0].Text, limitNoticeLine(rows[0])) || !strings.Contains(notices[0].Text, limitNoticeLine(rows[1])) {
			t.Errorf("notice text = %q, want both anomaly lines", notices[0].Text)
		}
		if pos, ok := lpBaselinePosition(t, f.db); !ok || pos.Seq != 0 {
			t.Errorf("limits baseline after FailEachWrite = %+v (present=%v), want seq 0", pos, ok)
		}
	})
}

// TestCheckLimitEndAndRestart checks ending clears undismissed rows and restarting re-raises, while dismissed rows stay dismissed.
func TestCheckLimitEndAndRestart(t *testing.T) {
	t.Parallel()

	t.Run("undismissed row clears on end and raises a new row after restart", func(t *testing.T) {
		t.Parallel()

		now := checkBase
		f := newLimitCheckFixture(t, now, limitOptions())
		limitAddProject(f, 1, "example/app", 101)
		limitSetBaseline(t, f.db, 0)
		key := "item/17/limit/plan-work-items"
		f.led.putItem(limitUnit(17, 1, 46, "Restart unit", 101))
		f.led.putEvents(17,
			limitEvent(300, 17, ledger.EventCreated, now.Add(-20*time.Minute), nil),
			limitEvent(312, 17, ledger.EventDispatched, now.Add(-15*time.Minute), limitMetric(rules.LimitPlanWorkItems, 9)),
		)
		r := limitParseRules(t, limitWorkItemsRulesYAML)
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: r}); err != nil {
			t.Fatalf("first check: %v", err)
		}
		rows := limitRowsByKey(t, f.db, key)
		if len(rows) != 1 {
			t.Fatalf("rows after dispatch = %+v, want one", rows)
		}
		first := rows[0]
		limitCheckRaised(t, first, 17,
			"Unit 17 (example/app#46 Restart unit): plan has 9 work items; limit 7 (dispatched, event 312)", now)

		t1 := now.Add(time.Minute)
		limitEndUnit(t, f, 17, 320, ledger.EventLanded, t1)
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: t1, Rules: r}); err != nil {
			t.Fatalf("check after landing: %v", err)
		}
		rows = limitRowsByKey(t, f.db, key)
		if len(rows) != 1 || rows[0].ID != first.ID || rows[0].ClearedAt == nil || !rows[0].ClearedAt.Equal(t1) {
			t.Fatalf("rows after landing = %+v, want row %d cleared at %v", rows, first.ID, t1)
		}
		if current, err := f.svc.Current(f.db, []external.ProjectID{1}, nil); err != nil || len(current) != 0 {
			t.Fatalf("Current after landing = %+v, %v; want empty", current, err)
		}

		t2 := now.Add(2 * time.Minute)
		limitRestartUnit(t, f, 17, 330, 340, t2, limitMetric(rules.LimitPlanWorkItems, 9))
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: t2, Rules: r}); err != nil {
			t.Fatalf("check after restart: %v", err)
		}
		rows = limitRowsByKey(t, f.db, key)
		if len(rows) != 2 || rows[0].ID != first.ID || rows[0].ClearedAt == nil || !rows[0].ClearedAt.Equal(t1) {
			t.Fatalf("rows after restart = %+v, want old row %d cleared and a new row", rows, first.ID)
		}
		second := rows[1]
		if second.ID == first.ID {
			t.Errorf("new row reused ID %d", first.ID)
		}
		limitCheckRaised(t, second, 17,
			"Unit 17 (example/app#46 Restart unit): plan has 9 work items; limit 7 (dispatched, event 340)", t2)
		notices := loadStandInNotices(t, f.db)
		if len(notices) != 2 {
			t.Fatalf("notices after restart = %d, want 2: %+v", len(notices), notices)
		}
		if notices[1].ItemID != 17 || notices[1].Text != limitNoticeLine(second) || !notices[1].At.Equal(t2) {
			t.Errorf("second notice = %+v, want new row %d text %q at %v", notices[1], second.ID, limitNoticeLine(second), t2)
		}
	})

	t.Run("dismissed row stays dismissed across end and restart", func(t *testing.T) {
		t.Parallel()

		now := checkBase
		f := newLimitCheckFixture(t, now, limitOptions())
		limitAddProject(f, 1, "example/app", 101)
		limitSetBaseline(t, f.db, 0)
		key := "item/18/limit/plan-work-items"
		f.led.putItem(limitUnit(18, 1, 47, "Dismissed unit", 101))
		f.led.putEvents(18,
			limitEvent(300, 18, ledger.EventCreated, now.Add(-20*time.Minute), nil),
			limitEvent(312, 18, ledger.EventDispatched, now.Add(-15*time.Minute), limitMetric(rules.LimitPlanWorkItems, 10)),
		)
		r := limitParseRules(t, limitWorkItemsRulesYAML)
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: r}); err != nil {
			t.Fatalf("first check: %v", err)
		}
		rows := limitRowsByKey(t, f.db, key)
		if len(rows) != 1 {
			t.Fatalf("rows = %+v, want one", rows)
		}
		row := rows[0]
		dismissAt := now.Add(30 * time.Second)
		if _, _, err := runDismissTest(t, f.db, f.svc, 101, []AnomalyID{row.ID}, "accept as is", dismissAt); err != nil {
			t.Fatalf("dismiss: %v", err)
		}

		t1 := now.Add(time.Minute)
		limitEndUnit(t, f, 18, 320, ledger.EventWithdrawn, t1)
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: t1, Rules: r}); err != nil {
			t.Fatalf("check after withdrawal: %v", err)
		}
		rows = limitRowsByKey(t, f.db, key)
		if len(rows) != 1 || rows[0].ID != row.ID || rows[0].DismissedAt == nil || !rows[0].DismissedAt.Equal(dismissAt) || rows[0].ClearedAt != nil {
			t.Fatalf("dismissed row after withdrawal = %+v, want unchanged dismissed row %d", rows, row.ID)
		}

		t2 := now.Add(2 * time.Minute)
		limitRestartUnit(t, f, 18, 330, 340, t2, limitMetric(rules.LimitPlanWorkItems, 12))
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: t2, Rules: r}); err != nil {
			t.Fatalf("check after restart: %v", err)
		}
		rows = limitRowsByKey(t, f.db, key)
		if len(rows) != 1 || rows[0].ID != row.ID || rows[0].DismissedAt == nil || !rows[0].DismissedAt.Equal(dismissAt) ||
			rows[0].ClearedAt != nil || rows[0].Text != row.Text {
			t.Errorf("dismissed row after restart = %+v, want unchanged dismissed row %d", rows, row.ID)
		}
		if current, err := f.svc.Current(f.db, []external.ProjectID{1}, nil); err != nil || len(current) != 0 {
			t.Errorf("Current after restart = %+v, %v; want empty", current, err)
		}
		if notices := loadStandInNotices(t, f.db); len(notices) != 1 {
			t.Errorf("notices after restart = %d, want 1", len(notices))
		}
	})
}
