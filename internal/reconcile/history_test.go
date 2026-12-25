package reconcile

import (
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

var histBase = time.Date(2026, 4, 5, 6, 7, 8, 0, time.UTC)

func histTimePtr(at time.Time) *time.Time {
	return &at
}

func histStringPtr(value string) *string {
	return &value
}

func histDecisionPtr(id ledger.DecisionID) *ledger.DecisionID {
	return &id
}

func histInsert(t *testing.T, db *gorm.DB, row anomalyRow) anomalyRow {
	t.Helper()
	if row.Kind == "" {
		row.Kind = KindOverdue
	}
	if row.Key == "" {
		t.Fatalf("histInsert: empty key")
	}
	if row.Since.IsZero() {
		row.Since = histBase
	}
	if row.Text == "" {
		row.Text = "text"
	}
	if row.Tell == "" {
		row.Tell = `["owner"]`
	}
	if row.Basis == "" {
		row.Basis = `{"basis":"","tips":[]}`
	}
	if err := db.Create(&row).Error; err != nil {
		t.Fatalf("insert anomaly %q: %v", row.Key, err)
	}
	if row.ID == 0 {
		t.Fatalf("insert anomaly %q: ID is zero", row.Key)
	}
	return row
}

func histInsertWithID(t *testing.T, db *gorm.DB, id AnomalyID, row anomalyRow) anomalyRow {
	t.Helper()
	row.ID = id
	return histInsert(t, db, row)
}

func histInsertGap(t *testing.T, db *gorm.DB, from, to time.Time) gapRow {
	t.Helper()
	row := gapRow{From: from, To: to}
	if err := db.Create(&row).Error; err != nil {
		t.Fatalf("insert gap [%v, %v): %v", from, to, err)
	}
	return row
}

func histInsertGapWithID(t *testing.T, db *gorm.DB, id int64, from, to time.Time) gapRow {
	t.Helper()
	row := gapRow{ID: id, From: from, To: to}
	if err := db.Create(&row).Error; err != nil {
		t.Fatalf("insert gap %d [%v, %v): %v", id, from, to, err)
	}
	return row
}

func histReadHistory(t *testing.T, db *gorm.DB, svc *service, project external.ProjectID, from, to time.Time) []AnomalyRecord {
	t.Helper()
	var got []AnomalyRecord
	err := dbtx.Read(t.Context(), db, func(tx *gorm.DB) error {
		// Reverse unordered SELECT output so missing secondary sort keys fail.
		if pragmaErr := tx.Exec("PRAGMA reverse_unordered_selects = ON").Error; pragmaErr != nil {
			return pragmaErr
		}
		var readErr error
		got, readErr = svc.History(tx, project, from, to)
		return readErr
	})
	if err != nil {
		t.Fatalf("History(project %d, %v, %v): %v", project, from, to, err)
	}
	return got
}

func histReadGaps(t *testing.T, db *gorm.DB, svc *service, from, to time.Time) []ledger.Span {
	t.Helper()
	var got []ledger.Span
	err := dbtx.Read(t.Context(), db, func(tx *gorm.DB) error {
		// Reverse unordered SELECT output so missing secondary sort keys fail.
		if pragmaErr := tx.Exec("PRAGMA reverse_unordered_selects = ON").Error; pragmaErr != nil {
			return pragmaErr
		}
		var readErr error
		got, readErr = svc.Gaps(tx, from, to)
		return readErr
	})
	if err != nil {
		t.Fatalf("Gaps(%v, %v): %v", from, to, err)
	}
	return got
}

func histRecordByID(t *testing.T, records []AnomalyRecord, id AnomalyID) AnomalyRecord {
	t.Helper()
	for _, record := range records {
		if record.ID == id {
			return record
		}
	}
	t.Fatalf("no history record with ID %d", id)
	return AnomalyRecord{}
}

func histAssertIDs(t *testing.T, got []AnomalyRecord, want []AnomalyID) {
	t.Helper()
	if got == nil {
		t.Fatalf("History returned a nil slice")
	}
	ids := make([]AnomalyID, len(got))
	for i, record := range got {
		ids[i] = record.ID
	}
	if !slices.Equal(ids, want) {
		t.Fatalf("History IDs = %v, want %v", ids, want)
	}
}

func histAssertSpans(t *testing.T, got, want []ledger.Span) {
	t.Helper()
	if got == nil {
		t.Fatalf("Gaps returned a nil slice")
	}
	if len(got) != len(want) {
		t.Fatalf("Gaps = %v, want %v", got, want)
	}
	for i := range want {
		if !got[i].From.Equal(want[i].From) || !got[i].To.Equal(want[i].To) {
			t.Errorf("gap[%d] = {%v, %v}, want {%v, %v}", i, got[i].From, got[i].To, want[i].From, want[i].To)
		}
	}
}

// TestHistoryWindowSelection checks the [from, to) window, boundaries, watching
// rows, dismissals that remain present, and nullable output fields.
func TestHistoryWindowSelection(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}))
	svc := newService(db, newFakeExternal(), newFakeLedger(), newFakeSessions(), Options{})
	from := histBase
	to := histBase.Add(20 * time.Minute)

	histInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindOverdue, Key: "watching",
		Since: from.Add(time.Minute), Text: "still inside grace",
	})
	raisedIn := histInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindOverdue, Key: "raised-in",
		Since: from.Add(9 * time.Minute), Text: "raised inside",
		RaisedAt: histTimePtr(from.Add(10 * time.Minute)),
	})
	histInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindOverdue, Key: "raised-at-to",
		Since: to, Text: "raised at to",
		RaisedAt: histTimePtr(to),
	})
	histInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindOverdue, Key: "cleared-before",
		Since: from.Add(-11 * time.Minute), Text: "cleared before from",
		RaisedAt:  histTimePtr(from.Add(-4 * time.Minute)),
		ClearedAt: histTimePtr(from.Add(-time.Nanosecond)),
	})
	dismissedBeforeOpen := histInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindOverdue, Key: "dismissed-before-open",
		Since: from.Add(-12 * time.Minute), Text: "dismissed before window",
		RaisedAt:        histTimePtr(from.Add(-7 * time.Minute)),
		DismissedAt:     histTimePtr(from.Add(-time.Minute)),
		DismissReason:   histStringPtr("old reason"),
		DismissDecision: histDecisionPtr(6),
	})
	clearedAtFrom := histInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindOverdue, Key: "cleared-at-from",
		Since: from.Add(-9 * time.Minute), Text: "cleared at from",
		RaisedAt:  histTimePtr(from.Add(-5 * time.Minute)),
		ClearedAt: histTimePtr(from),
	})
	openBefore := histInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindOverdue, Key: "open-before",
		Since: from.Add(-12 * time.Minute), Text: "open before window",
		RaisedAt: histTimePtr(from.Add(-10 * time.Minute)),
	})
	neverNotified := histInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindOverdue, Key: "never-notified",
		Since: from.Add(14 * time.Minute), Text: "raised without notification",
		RaisedAt: histTimePtr(from.Add(15 * time.Minute)),
	})
	clearedInWindow := histInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindOverdue, Key: "cleared-in-window",
		Since: from.Add(-8 * time.Minute), Text: "cleared inside window",
		RaisedAt:  histTimePtr(from.Add(-6 * time.Minute)),
		ClearedAt: histTimePtr(from.Add(5 * time.Minute)),
	})
	dismissedInWindow := histInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindOverdue, Key: "dismissed-in-window",
		Since: from.Add(-10 * time.Minute), Text: "dismissed inside window",
		RaisedAt:        histTimePtr(from.Add(-8 * time.Minute)),
		DismissedAt:     histTimePtr(from.Add(2 * time.Minute)),
		DismissReason:   histStringPtr("known"),
		DismissDecision: histDecisionPtr(7),
	})
	raisedAtFrom := histInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindOverdue, Key: "raised-at-from",
		Since: from, Text: "raised at from",
		RaisedAt: histTimePtr(from),
	})
	histInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindOverdue, Key: "raised-after-to",
		Since: to.Add(time.Minute), Text: "raised after to",
		RaisedAt: histTimePtr(to.Add(time.Minute)),
	})
	clearedAfterTo := histInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindOverdue, Key: "cleared-after-to",
		Since: from.Add(-5 * time.Minute), Text: "cleared after window",
		RaisedAt:  histTimePtr(from.Add(-3 * time.Minute)),
		ClearedAt: histTimePtr(to.Add(time.Minute)),
	})

	got := histReadHistory(t, db, svc, 1, from, to)
	histAssertIDs(t, got, []AnomalyID{
		openBefore.ID,
		dismissedInWindow.ID,
		dismissedBeforeOpen.ID,
		clearedInWindow.ID,
		clearedAtFrom.ID,
		clearedAfterTo.ID,
		raisedAtFrom.ID,
		raisedIn.ID,
		neverNotified.ID,
	})

	dismissed := histRecordByID(t, got, dismissedInWindow.ID)
	if !dismissed.RaisedAt.Equal(from.Add(-8*time.Minute)) ||
		!dismissed.DismissedAt.Equal(from.Add(2*time.Minute)) ||
		dismissed.DismissReason != "known" || dismissed.DismissDecision != 7 ||
		!dismissed.ClearedAt.IsZero() {
		t.Errorf("dismissed record = %+v, want reason known, decision 7, dismissed inside window", dismissed)
	}
	dismissedEarlier := histRecordByID(t, got, dismissedBeforeOpen.ID)
	if !dismissedEarlier.DismissedAt.Equal(from.Add(-time.Minute)) ||
		dismissedEarlier.DismissReason != "old reason" || dismissedEarlier.DismissDecision != 6 {
		t.Errorf("dismissed-before-window record = %+v, want present with old dismissal", dismissedEarlier)
	}
	cleared := histRecordByID(t, got, clearedAtFrom.ID)
	if !cleared.ClearedAt.Equal(from) {
		t.Errorf("cleared-at-from.ClearedAt = %v, want %v", cleared.ClearedAt, from)
	}
	open := histRecordByID(t, got, openBefore.ID)
	if !open.DismissedAt.IsZero() || !open.ClearedAt.IsZero() ||
		open.DismissReason != "" || open.DismissDecision != 0 {
		t.Errorf("open record = %+v, want zero dismissal and clear fields", open)
	}
	if clearedLater := histRecordByID(t, got, clearedAfterTo.ID); !clearedLater.ClearedAt.Equal(to.Add(time.Minute)) {
		t.Errorf("cleared-after-to.ClearedAt = %v, want %v", clearedLater.ClearedAt, to.Add(time.Minute))
	}
}

// TestHistoryOrderingAndProjectFilter checks ordering by RaisedAt then ID,
// project filtering, and empty results.
func TestHistoryOrderingAndProjectFilter(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}))
	svc := newService(db, newFakeExternal(), newFakeLedger(), newFakeSessions(), Options{})
	from := histBase
	to := from.Add(time.Hour)

	late := histInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindOverdue, Key: "late", Text: "zzz",
		Since: from, RaisedAt: histTimePtr(from.Add(20 * time.Minute)),
	})
	early := histInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindOverdue, Key: "early", Text: "mmm",
		Since: from, RaisedAt: histTimePtr(from.Add(5 * time.Minute)),
	})
	tieHigh := histInsertWithID(t, db, 500, anomalyRow{
		ProjectID: 1, Kind: KindOverdue, Key: "tie-high", Text: "zzz",
		Since: from, RaisedAt: histTimePtr(from.Add(10 * time.Minute)),
	})
	tieLow := histInsertWithID(t, db, 100, anomalyRow{
		ProjectID: 1, Kind: KindOverdue, Key: "tie-low", Text: "aaa",
		Since: from, RaisedAt: histTimePtr(from.Add(10 * time.Minute)),
	})
	other := histInsert(t, db, anomalyRow{
		ProjectID: 2, Kind: KindOverdue, Key: "other", Text: "other project",
		Since: from, RaisedAt: histTimePtr(from.Add(6 * time.Minute)),
	})

	got := histReadHistory(t, db, svc, 1, from, to)
	histAssertIDs(t, got, []AnomalyID{early.ID, tieLow.ID, tieHigh.ID, late.ID})

	gotOther := histReadHistory(t, db, svc, 2, from, to)
	histAssertIDs(t, gotOther, []AnomalyID{other.ID})

	gotNone := histReadHistory(t, db, svc, 3, from, to)
	histAssertIDs(t, gotNone, []AnomalyID{})
}

// TestHistoryRecipientsAndNullableFields checks that recipients come only from
// raised_to, not from current item owners, and that NULL columns read as empty.
func TestHistoryRecipientsAndNullableFields(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}))
	led := newFakeLedger()
	led.putItem(ledger.Item{ID: 10, Project: 1, Owner: 5, Assignee: 6})
	led.putOwners(1, 5, 6)
	svc := newService(db, newFakeExternal(), led, newFakeSessions(), Options{})
	from := histBase
	to := from.Add(20 * time.Minute)

	raised := histInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindIssueClosedEarly, Key: "raised-to",
		ItemID: itemIDPointer(10), Since: from, Text: "item 10 mismatch",
		Tell: `["owner","assignee"]`, Basis: `{"basis":"basis","tips":[]}`,
		RaisedAt:        histTimePtr(from.Add(2 * time.Minute)),
		RaisedTo:        histStringPtr("[3,7]"),
		DismissedAt:     histTimePtr(from.Add(8 * time.Minute)),
		DismissReason:   histStringPtr("known"),
		DismissDecision: histDecisionPtr(42),
	})
	old := histInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindOverdue, Key: "old",
		Since: from, Text: "old row",
		RaisedAt:  histTimePtr(from.Add(time.Minute)),
		ClearedAt: histTimePtr(from.Add(9 * time.Minute)),
	})
	emptyList := histInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindOverdue, Key: "empty-raised-to",
		Since: from, Text: "empty recipient list",
		RaisedAt: histTimePtr(from.Add(3 * time.Minute)),
		RaisedTo: histStringPtr("[]"),
	})

	got := histReadHistory(t, db, svc, 1, from, to)
	histAssertIDs(t, got, []AnomalyID{old.ID, raised.ID, emptyList.ID})

	raisedRecord := histRecordByID(t, got, raised.ID)
	if !slices.Equal(raisedRecord.Recipients, []session.SessionID{3, 7}) || raisedRecord.Recipients == nil {
		t.Errorf("raised.Recipients = %v, want [3 7]", raisedRecord.Recipients)
	}
	if raisedRecord.Kind != KindIssueClosedEarly || raisedRecord.Text != "item 10 mismatch" {
		t.Errorf("raised record kind/text = %s/%q, want issue-closed-early/item 10 mismatch", raisedRecord.Kind, raisedRecord.Text)
	}
	if raisedRecord.Item == nil || *raisedRecord.Item != 10 {
		t.Errorf("raised.Item = %v, want 10", raisedRecord.Item)
	}
	if !raisedRecord.RaisedAt.Equal(from.Add(2*time.Minute)) ||
		!raisedRecord.DismissedAt.Equal(from.Add(8*time.Minute)) ||
		raisedRecord.DismissReason != "known" || raisedRecord.DismissDecision != 42 ||
		!raisedRecord.ClearedAt.IsZero() {
		t.Errorf("raised record = %+v, want raised/dismissed fields from columns", raisedRecord)
	}

	oldRecord := histRecordByID(t, got, old.ID)
	if oldRecord.Recipients == nil || len(oldRecord.Recipients) != 0 {
		t.Errorf("old.Recipients = %v, want non-nil empty slice", oldRecord.Recipients)
	}
	if oldRecord.Item != nil {
		t.Errorf("old.Item = %d, want nil", *oldRecord.Item)
	}
	if oldRecord.DismissReason != "" || oldRecord.DismissDecision != 0 ||
		!oldRecord.DismissedAt.IsZero() || !oldRecord.ClearedAt.Equal(from.Add(9*time.Minute)) {
		t.Errorf("old record = %+v, want empty dismissal fields and cleared at %v", oldRecord, from.Add(9*time.Minute))
	}

	emptyRecord := histRecordByID(t, got, emptyList.ID)
	if emptyRecord.Recipients == nil || len(emptyRecord.Recipients) != 0 {
		t.Errorf("emptyList.Recipients = %v, want non-nil empty slice", emptyRecord.Recipients)
	}
}

// TestGapsOverlapAndOrdering checks that Gaps returns only overlapping stored
// spans, including spans across either boundary, ordered by start then ID.
func TestGapsOverlapAndOrdering(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}))
	svc := newService(db, newFakeExternal(), newFakeLedger(), newFakeSessions(), Options{})
	from := histBase
	to := from.Add(time.Hour)

	inside := histInsertGap(t, db, from.Add(20*time.Minute), from.Add(30*time.Minute))
	_ = histInsertGap(t, db, from.Add(-20*time.Minute), from)
	_ = histInsertGap(t, db, to, to.Add(10*time.Minute))
	_ = histInsertGap(t, db, from.Add(-30*time.Minute), from.Add(-10*time.Minute))
	_ = histInsertGap(t, db, to.Add(5*time.Minute), to.Add(15*time.Minute))
	spanningRight := histInsertGap(t, db, from.Add(50*time.Minute), to.Add(10*time.Minute))
	sameStartHigh := histInsertGapWithID(t, db, 500, from.Add(5*time.Minute), from.Add(8*time.Minute))
	sameStartLow := histInsertGapWithID(t, db, 100, from.Add(5*time.Minute), from.Add(12*time.Minute))
	spanningLeft := histInsertGap(t, db, from.Add(-10*time.Minute), from.Add(5*time.Minute))
	enclosing := histInsertGap(t, db, from.Add(-5*time.Minute), to.Add(5*time.Minute))

	got := histReadGaps(t, db, svc, from, to)
	histAssertSpans(t, got, []ledger.Span{
		spanningLeft.span(),
		enclosing.span(),
		sameStartLow.span(),
		sameStartHigh.span(),
		inside.span(),
		spanningRight.span(),
	})
}

// TestGapsEmpty checks that Gaps returns a non-nil empty slice when there are
// no matching stored outages.
func TestGapsEmpty(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}))
	svc := newService(db, newFakeExternal(), newFakeLedger(), newFakeSessions(), Options{})
	got := histReadGaps(t, db, svc, histBase, histBase.Add(time.Hour))
	histAssertSpans(t, got, []ledger.Span{})
}

type histClock struct {
	now time.Time
}

func (c *histClock) Now() time.Time {
	return c.now
}

func (c *histClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	if d <= 0 {
		ch <- c.now
	}
	return ch
}

// TestGapsFromBeat checks that gaps written by beat are read as stored and that
// an outage after the last beat is not synthesized.
func TestGapsFromBeat(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}))
	clk := &histClock{now: histBase}
	svc := newService(db, newFakeExternal(), newFakeLedger(), newFakeSessions(), Options{
		Clock: clk, Interval: time.Minute, Grace: time.Minute,
	})
	ctx := t.Context()

	if _, err := svc.beat(ctx); err != nil {
		t.Fatalf("first beat: %v", err)
	}
	clk.now = histBase.Add(3*time.Minute + 5*time.Second)
	got, err := svc.beat(ctx)
	if err != nil {
		t.Fatalf("second beat: %v", err)
	}
	if !got.Equal(clk.now) {
		t.Fatalf("second beat time = %v, want %v", got, clk.now)
	}
	firstGap := ledger.Span{From: histBase, To: clk.now}
	histAssertSpans(t, histReadGaps(t, db, svc, histBase.Add(-time.Minute), histBase.Add(30*time.Minute)),
		[]ledger.Span{firstGap})

	aliveAt := clk.now
	clk.now = aliveAt.Add(10 * time.Minute)
	histAssertSpans(t, histReadGaps(t, db, svc, aliveAt, histBase.Add(30*time.Minute)),
		[]ledger.Span{})

	got, err = svc.beat(ctx)
	if err != nil {
		t.Fatalf("third beat: %v", err)
	}
	if !got.Equal(clk.now) {
		t.Fatalf("third beat time = %v, want %v", got, clk.now)
	}
	histAssertSpans(t, histReadGaps(t, db, svc, histBase.Add(-time.Minute), histBase.Add(30*time.Minute)),
		[]ledger.Span{
			firstGap,
			{From: aliveAt, To: clk.now},
		})
}
