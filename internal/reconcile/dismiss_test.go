package reconcile

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/mdtext"
	"github.com/wangzw/devflow/internal/reconcile/rules"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

var dismissTestBaseTime = time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)

// TestDismissGroups checks that dismissing anomalies across projects and items
// records one decision per project and item and moves every anomaly out of the
// current list.
func TestDismissGroups(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}), standInDecisionTableModule(t))
	led := newFakeLedger()
	s := newService(db, newFakeExternal(), led, newFakeSessions(), Options{})
	now := dismissTestBaseTime.Add(time.Hour)
	by := session.SessionID(9)
	reason := "known issue, do not handle for now"

	r1 := insertDismissTestRow(t, db, dismissTestRow(t, 1, KindOverdue, "item:10:overdue", 10, "overdue A", "basis five minutes", "c1"))
	r2 := insertDismissTestRow(t, db, dismissTestRow(t, 1, KindPreviousMismatch, "item:10:previous", 10, "order B", "basis B", "c2"))
	r3 := insertDismissTestRow(t, db, dismissTestRow(t, 1, KindIssueUnrecorded, "issue:#1", 0, "issue is not recorded", "basis C"))
	r4 := insertDismissTestRow(t, db, dismissTestRow(t, 2, KindTargetCommitUnrecorded, "target:c4", 0, "new commit on target branch", "basis D"))
	r5 := insertDismissTestRow(t, db, dismissTestRow(t, 2, KindOverdue, "item:20:overdue", 20, "overdue C", "basis E"))
	original := []anomalyRow{r1, r2, r3, r4, r5}

	ids := []AnomalyID{r5.ID, r1.ID, r3.ID, r2.ID, r4.ID, r2.ID}
	dismissed, gone, err := runDismissTest(t, db, s, by, ids, reason, now)
	if err != nil {
		t.Fatalf("dismiss: %v", err)
	}
	wantDismissed := []AnomalyID{r5.ID, r1.ID, r3.ID, r2.ID, r4.ID}
	if !slices.Equal(dismissed, wantDismissed) {
		t.Errorf("dismissed = %v, want %v", dismissed, wantDismissed)
	}
	if gone == nil || len(gone) != 0 {
		t.Errorf("gone = %#v, want non-nil empty slice", gone)
	}

	decisions := dismissTestDecisions(t, db)
	if len(decisions) != 4 {
		t.Fatalf("got %d decisions, want 4: %+v", len(decisions), decisions)
	}
	line := func(row anomalyRow) string {
		return fmt.Sprintf("anomaly %d: %s", row.ID, row.Text)
	}
	assertDismissTestDecision(t, decisions[0], 1, 0, line(r3), reason, by, now)
	assertDismissTestDecision(t, decisions[1], 1, 10, line(r1)+"\n"+line(r2), reason, by, now)
	assertDismissTestDecision(t, decisions[2], 2, 0, line(r4), reason, by, now)
	assertDismissTestDecision(t, decisions[3], 2, 20, line(r5), reason, by, now)

	rows := loadDismissTestRows(t, db, ids...)
	for _, orig := range original {
		got, ok := rows[orig.ID]
		if !ok {
			t.Fatalf("anomaly %d not found after dismiss", orig.ID)
		}
		if got.DismissedAt == nil || !got.DismissedAt.Equal(now) {
			t.Errorf("anomaly %d dismissed_at = %v, want %v", orig.ID, got.DismissedAt, now)
		}
		if got.DismissedBasis == nil || *got.DismissedBasis != orig.Basis {
			t.Errorf("anomaly %d dismissed_basis = %v, want %q", orig.ID, got.DismissedBasis, orig.Basis)
		}
		if got.ClearedAt != nil {
			t.Errorf("anomaly %d cleared_at = %v, want nil", orig.ID, got.ClearedAt)
		}
		if got.RaisedAt == nil || !got.RaisedAt.Equal(*orig.RaisedAt) {
			t.Errorf("anomaly %d raised_at = %v, want %v", orig.ID, got.RaisedAt, orig.RaisedAt)
		}
		if got.Basis != orig.Basis || got.Text != orig.Text {
			t.Errorf("anomaly %d basis or text changed: %q %q", orig.ID, got.Basis, got.Text)
		}
	}
	if current := dismissTestCurrent(t, db); len(current) != 0 {
		t.Errorf("current anomalies after dismiss = %v, want none", current)
	}
}

// TestDismissQuestionRendersOneLinePerAnomaly checks that dismissing three
// anomalies of one item gives a decision question that renders as three lines.
func TestDismissQuestionRendersOneLinePerAnomaly(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}), standInDecisionTableModule(t))
	s := newService(db, newFakeExternal(), newFakeLedger(), newFakeSessions(), Options{})
	r1 := insertDismissTestRow(t, db, dismissTestRow(t, 1, KindOverdue, "item:10:overdue", 10, "overdue A", "basis A"))
	r2 := insertDismissTestRow(t, db, dismissTestRow(t, 1, KindPreviousMismatch, "item:10:previous", 10, "order B", "basis B"))
	r3 := insertDismissTestRow(t, db, dismissTestRow(t, 1, KindOverdue, "item:10:overdue-again", 10, "overdue <base>..<head> C", "basis C"))

	if _, _, err := runDismissTest(t, db, s, 9, []AnomalyID{r3.ID, r1.ID, r2.ID}, "known issue", dismissTestBaseTime.Add(time.Hour)); err != nil {
		t.Fatalf("dismiss: %v", err)
	}

	decisions := dismissTestDecisions(t, db)
	if len(decisions) != 1 {
		t.Fatalf("got %d decisions, want 1: %+v", len(decisions), decisions)
	}
	lines := strings.Split(mdtext.RenderInline(decisions[0].Question), "<br>\n")
	if len(lines) != 3 {
		t.Fatalf("rendered question has %d lines, want 3: %q", len(lines), mdtext.RenderInline(decisions[0].Question))
	}
	for i, row := range []anomalyRow{r1, r2, r3} {
		if want := fmt.Sprintf("anomaly %d:", row.ID); !strings.HasPrefix(lines[i], want) {
			t.Errorf("line %d = %q, want prefix %q", i+1, lines[i], want)
		}
	}
}

// TestDismissIdempotent checks that dismissing an anomaly again returns it in
// dismissed without changing its dismissal or adding a decision, including
// after a dismissed anomaly has cleared.
func TestDismissIdempotent(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}), standInDecisionTableModule(t))
	led := newFakeLedger()
	s := newService(db, newFakeExternal(), led, newFakeSessions(), Options{})
	by := session.SessionID(4)
	now1 := dismissTestBaseTime.Add(time.Hour)
	now2 := dismissTestBaseTime.Add(2 * time.Hour)
	now3 := dismissTestBaseTime.Add(3 * time.Hour)

	r1 := insertDismissTestRow(t, db, dismissTestRow(t, 1, KindCommitMismatch, "unit:10:commits", 10, "new commits after submission", "tip c1", "c1"))

	dismissed, gone, err := runDismissTest(t, db, s, by, []AnomalyID{r1.ID}, "reason one", now1)
	if err != nil {
		t.Fatalf("first dismiss: %v", err)
	}
	if !slices.Equal(dismissed, []AnomalyID{r1.ID}) || len(gone) != 0 {
		t.Fatalf("first dismiss returned dismissed=%v gone=%v, want [%d] []", dismissed, gone, r1.ID)
	}
	decisions := dismissTestDecisions(t, db)
	if len(decisions) != 1 {
		t.Fatalf("got %d decisions after first dismiss, want 1", len(decisions))
	}
	assertDismissTestDecision(t, decisions[0], 1, 10, fmt.Sprintf("anomaly %d: %s", r1.ID, r1.Text), "reason one", by, now1)

	loaded := loadDismissTestRows(t, db, r1.ID)[r1.ID]
	if loaded.DismissedAt == nil || !loaded.DismissedAt.Equal(now1) || loaded.DismissedBasis == nil || *loaded.DismissedBasis != r1.Basis {
		t.Fatalf("after first dismiss: dismissed_at=%v dismissed_basis=%v", loaded.DismissedAt, loaded.DismissedBasis)
	}

	dismissed, gone, err = runDismissTest(t, db, s, by, []AnomalyID{r1.ID}, "reason two", now2)
	if err != nil {
		t.Fatalf("second dismiss: %v", err)
	}
	if !slices.Equal(dismissed, []AnomalyID{r1.ID}) || len(gone) != 0 {
		t.Errorf("second dismiss returned dismissed=%v gone=%v, want [%d] []", dismissed, gone, r1.ID)
	}
	decisions = dismissTestDecisions(t, db)
	if len(decisions) != 1 {
		t.Fatalf("got %d decisions after second dismiss, want 1", len(decisions))
	}
	assertDismissTestDecision(t, decisions[0], 1, 10, fmt.Sprintf("anomaly %d: %s", r1.ID, r1.Text), "reason one", by, now1)
	loaded = loadDismissTestRows(t, db, r1.ID)[r1.ID]
	if loaded.DismissedAt == nil || !loaded.DismissedAt.Equal(now1) || loaded.DismissedBasis == nil || *loaded.DismissedBasis != r1.Basis {
		t.Errorf("second dismiss changed the row: dismissed_at=%v dismissed_basis=%v", loaded.DismissedAt, loaded.DismissedBasis)
	}

	r2 := insertDismissTestRow(t, db, dismissTestRow(t, 1, KindConditionUnmet, "unit:10:condition", 10, "condition not met", "condition basis", "c2"))
	dismissed, gone, err = runDismissTest(t, db, s, by, []AnomalyID{r1.ID, r2.ID}, "reason three", now3)
	if err != nil {
		t.Fatalf("mixed dismiss: %v", err)
	}
	if !slices.Equal(dismissed, []AnomalyID{r1.ID, r2.ID}) || len(gone) != 0 {
		t.Errorf("mixed dismiss returned dismissed=%v gone=%v, want [%d %d] []", dismissed, gone, r1.ID, r2.ID)
	}
	decisions = dismissTestDecisions(t, db)
	if len(decisions) != 2 {
		t.Fatalf("got %d decisions after mixed dismiss, want 2", len(decisions))
	}
	assertDismissTestDecision(t, decisions[0], 1, 10, fmt.Sprintf("anomaly %d: %s", r1.ID, r1.Text), "reason one", by, now1)
	assertDismissTestDecision(t, decisions[1], 1, 10, fmt.Sprintf("anomaly %d: %s", r2.ID, r2.Text), "reason three", by, now3)
	rows := loadDismissTestRows(t, db, r1.ID, r2.ID)
	if rows[r1.ID].DismissedAt == nil || !rows[r1.ID].DismissedAt.Equal(now1) {
		t.Errorf("r1 dismissed_at = %v, want %v", rows[r1.ID].DismissedAt, now1)
	}
	if rows[r2.ID].DismissedAt == nil || !rows[r2.ID].DismissedAt.Equal(now3) {
		t.Errorf("r2 dismissed_at = %v, want %v", rows[r2.ID].DismissedAt, now3)
	}

	clearedAt := now3.Add(time.Minute)
	if updateErr := db.Exec("UPDATE anomalies SET cleared_at = ? WHERE id = ?", clearedAt, r1.ID).Error; updateErr != nil {
		t.Fatalf("clear dismissed anomaly: %v", updateErr)
	}
	dismissed, gone, err = runDismissTest(t, db, s, by, []AnomalyID{r1.ID}, "reason four", now3.Add(2*time.Minute))
	if err != nil {
		t.Fatalf("dismiss cleared and dismissed anomaly: %v", err)
	}
	if !slices.Equal(dismissed, []AnomalyID{r1.ID}) || len(gone) != 0 {
		t.Errorf("cleared dismissed result = dismissed %v gone %v, want [%d] []", dismissed, gone, r1.ID)
	}
	if got := len(dismissTestDecisions(t, db)); got != 2 {
		t.Errorf("got %d decisions after retry, want 2", got)
	}
	row := loadDismissTestRows(t, db, r1.ID)[r1.ID]
	if row.DismissedAt == nil || !row.DismissedAt.Equal(now1) || row.ClearedAt == nil || !row.ClearedAt.Equal(clearedAt) {
		t.Errorf("cleared dismissed row changed: dismissed_at=%v cleared_at=%v", row.DismissedAt, row.ClearedAt)
	}
}

// TestDismissInvalidArguments checks that missing ids or a blank reason are
// rejected with invalid-argument naming what is missing and change nothing.
func TestDismissInvalidArguments(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}), standInDecisionTableModule(t))
	led := newFakeLedger()
	s := newService(db, newFakeExternal(), led, newFakeSessions(), Options{})
	r := insertDismissTestRow(t, db, dismissTestRow(t, 1, KindOverdue, "item:1:overdue", 1, "overdue", "basis"))
	now := dismissTestBaseTime.Add(time.Hour)

	cases := []struct {
		name       string
		ids        []AnomalyID
		reason     string
		wantDetail string
	}{
		{name: "missing ids", ids: nil, reason: "reason", wantDetail: "missing ids"},
		{name: "missing ids empty slice", ids: []AnomalyID{}, reason: "reason", wantDetail: "missing ids"},
		{name: "blank reason", ids: []AnomalyID{r.ID}, reason: " \t\n", wantDetail: "missing reason"},
		{name: "missing both", ids: nil, reason: "  ", wantDetail: "missing ids, reason"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dismissed, gone, err := runDismissTest(t, db, s, session.SessionID(1), tc.ids, tc.reason, now)
			e := requireDismissTestCode(t, err, apperr.InvalidArgument)
			if e.Detail != tc.wantDetail {
				t.Errorf("detail = %q, want %q", e.Detail, tc.wantDetail)
			}
			if len(dismissed) != 0 || len(gone) != 0 {
				t.Errorf("returned dismissed=%v gone=%v on error", dismissed, gone)
			}
			if got := len(dismissTestDecisions(t, db)); got != 0 {
				t.Fatalf("got %d decisions after invalid argument, want 0", got)
			}
			row := loadDismissTestRows(t, db, r.ID)[r.ID]
			if row.DismissedAt != nil || row.DismissedBasis != nil {
				t.Errorf("invalid argument changed row: dismissed_at=%v dismissed_basis=%v", row.DismissedAt, row.DismissedBasis)
			}
		})
	}
}

// TestDismissNotFound checks that missing and watching anomaly IDs return
// not-found listing those IDs, that not-found takes precedence over
// not-dismissible, and that no anomaly changes in the batch.
func TestDismissNotFound(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}), standInDecisionTableModule(t))
	led := newFakeLedger()
	s := newService(db, newFakeExternal(), led, newFakeSessions(), Options{})
	now := dismissTestBaseTime.Add(time.Hour)
	by := session.SessionID(2)

	valid := insertDismissTestRow(t, db, dismissTestRow(t, 1, KindOverdue, "item:1:overdue", 1, "overdue", "basis"))
	other := insertDismissTestRow(t, db, dismissTestRow(t, 1, KindOverdue, "item:2:overdue", 2, "overdue two", "basis"))
	watchingRow := dismissTestRow(t, 1, KindExternalUnreadable, "outage:watching", 0, "cannot read source", "basis")
	watchingRow.RaisedAt = nil
	watching := insertDismissTestRow(t, db, watchingRow)
	fault := insertDismissTestRow(t, db, dismissTestRow(t, 1, KindExternalUnreadable, "outage:github", 0, "cannot read github", "basis"))

	ids := []AnomalyID{valid.ID, watching.ID, 999, other.ID, 999}
	_, _, err := runDismissTest(t, db, s, by, ids, "reason", now)
	e := requireDismissTestCode(t, err, apperr.NotFound)
	wantDetail := fmt.Sprintf("unknown anomaly IDs: %d, 999", watching.ID)
	if e.Detail != wantDetail {
		t.Errorf("detail = %q, want %q", e.Detail, wantDetail)
	}

	_, _, err = runDismissTest(t, db, s, by, []AnomalyID{watching.ID}, "reason", now)
	e = requireDismissTestCode(t, err, apperr.NotFound)
	if want := fmt.Sprintf("unknown anomaly IDs: %d", watching.ID); e.Detail != want {
		t.Errorf("watching only detail = %q, want %q", e.Detail, want)
	}

	_, _, err = runDismissTest(t, db, s, by, []AnomalyID{fault.ID, 888}, "reason", now)
	e = requireDismissTestCode(t, err, apperr.NotFound)
	if want := "unknown anomaly IDs: 888"; e.Detail != want {
		t.Errorf("missing and not-dismissible detail = %q, want %q", e.Detail, want)
	}

	if got := len(dismissTestDecisions(t, db)); got != 0 {
		t.Fatalf("got %d decisions after not-found, want 0", got)
	}
	rows := loadDismissTestRows(t, db, valid.ID, other.ID, fault.ID)
	for _, id := range []AnomalyID{valid.ID, other.ID, fault.ID} {
		if rows[id].DismissedAt != nil || rows[id].DismissedBasis != nil {
			t.Errorf("anomaly %d changed after failed batch: dismissed_at=%v dismissed_basis=%v", id, rows[id].DismissedAt, rows[id].DismissedBasis)
		}
	}
}

// TestDismissNotDismissible checks that external-unreadable, rules-invalid and
// notification-shelved anomalies reject the whole batch with not-dismissible
// and write nothing.
func TestDismissNotDismissible(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}), standInDecisionTableModule(t))
	led := newFakeLedger()
	s := newService(db, newFakeExternal(), led, newFakeSessions(), Options{})
	now := dismissTestBaseTime.Add(time.Hour)
	by := session.SessionID(3)

	unreadable := insertDismissTestRow(t, db, dismissTestRow(t, 1, KindExternalUnreadable, "outage:github", 0, "cannot read github", "basis"))
	rulesInvalid := insertDismissTestRow(t, db, dismissTestRow(t, 2, KindRulesInvalid, "file", 0, "invalid rules file", "basis"))
	shelved := insertDismissTestRow(t, db, dismissTestRow(t, 3, KindNotificationShelved, "project", 0, "notification changes shelved", "basis"))
	valid := insertDismissTestRow(t, db, dismissTestRow(t, 1, KindOverdue, "item:1:overdue", 1, "overdue", "basis"))

	ids := []AnomalyID{valid.ID, unreadable.ID, rulesInvalid.ID, shelved.ID, unreadable.ID}
	dismissed, gone, err := runDismissTest(t, db, s, by, ids, "reason", now)
	e := requireDismissTestCode(t, err, apperr.NotDismissible)
	wantDetail := fmt.Sprintf("anomaly IDs that cannot be dismissed with a reason: %d, %d, %d; they disappear automatically after recovery", unreadable.ID, rulesInvalid.ID, shelved.ID)
	if e.Detail != wantDetail {
		t.Errorf("detail = %q, want %q", e.Detail, wantDetail)
	}
	if len(dismissed) != 0 || len(gone) != 0 {
		t.Errorf("returned dismissed=%v gone=%v on error", dismissed, gone)
	}
	if got := len(dismissTestDecisions(t, db)); got != 0 {
		t.Fatalf("got %d decisions after not-dismissible, want 0", got)
	}
	rows := loadDismissTestRows(t, db, valid.ID, unreadable.ID, rulesInvalid.ID, shelved.ID)
	for _, id := range []AnomalyID{valid.ID, unreadable.ID, rulesInvalid.ID, shelved.ID} {
		if rows[id].DismissedAt != nil || rows[id].DismissedBasis != nil {
			t.Errorf("anomaly %d changed after failed batch: dismissed_at=%v dismissed_basis=%v", id, rows[id].DismissedAt, rows[id].DismissedBasis)
		}
	}
}

// TestDismissGoneAndWatching checks classification of already dismissed,
// cleared, live and watching anomalies, their order, and that only live
// anomalies create decisions.
func TestDismissGoneAndWatching(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}), standInDecisionTableModule(t))
	led := newFakeLedger()
	s := newService(db, newFakeExternal(), led, newFakeSessions(), Options{})
	now := dismissTestBaseTime.Add(time.Hour)
	by := session.SessionID(5)
	earlierDismissedAt := dismissTestBaseTime.Add(5 * time.Minute)
	clearedAt := dismissTestBaseTime.Add(10 * time.Minute)
	oldBasis, err := encodeBasis("old basis", []string{"tip"})
	if err != nil {
		t.Fatalf("encodeBasis: %v", err)
	}

	goneRow := dismissTestRow(t, 1, KindOverdue, "gone", 1, "gone", "basis")
	goneRow.ClearedAt = &clearedAt
	gone := insertDismissTestRow(t, db, goneRow)

	goneDismissedRow := dismissTestRow(t, 1, KindOverdue, "gone-dismissed", 2, "dismissed then gone", "basis")
	goneDismissedRow.DismissedAt = &earlierDismissedAt
	goneDismissedRow.DismissedBasis = &oldBasis
	goneDismissedRow.ClearedAt = &clearedAt
	goneDismissed := insertDismissTestRow(t, db, goneDismissedRow)

	alreadyRow := dismissTestRow(t, 1, KindOverdue, "already", 3, "already dismissed", "basis")
	alreadyRow.DismissedAt = &earlierDismissedAt
	alreadyRow.DismissedBasis = &oldBasis
	already := insertDismissTestRow(t, db, alreadyRow)

	live := insertDismissTestRow(t, db, dismissTestRow(t, 1, KindOverdue, "live", 3, "current anomaly", "basis"))

	watchingRow := dismissTestRow(t, 1, KindOverdue, "watching", 4, "watching", "basis")
	watchingRow.RaisedAt = nil
	watching := insertDismissTestRow(t, db, watchingRow)

	ids := []AnomalyID{gone.ID, live.ID, already.ID, goneDismissed.ID, gone.ID}
	dismissed, goneList, err := runDismissTest(t, db, s, by, ids, "reason", now)
	if err != nil {
		t.Fatalf("dismiss: %v", err)
	}
	wantDismissed := []AnomalyID{live.ID, already.ID, goneDismissed.ID}
	if !slices.Equal(dismissed, wantDismissed) {
		t.Errorf("dismissed = %v, want %v", dismissed, wantDismissed)
	}
	if !slices.Equal(goneList, []AnomalyID{gone.ID}) {
		t.Errorf("gone = %v, want [%d]", goneList, gone.ID)
	}
	decisions := dismissTestDecisions(t, db)
	if len(decisions) != 1 {
		t.Fatalf("got %d decisions, want 1", len(decisions))
	}
	assertDismissTestDecision(t, decisions[0], 1, 3, fmt.Sprintf("anomaly %d: %s", live.ID, live.Text), "reason", by, now)

	rows := loadDismissTestRows(t, db, gone.ID, goneDismissed.ID, already.ID, live.ID, watching.ID)
	if row := rows[live.ID]; row.DismissedAt == nil || !row.DismissedAt.Equal(now) || row.DismissedBasis == nil || *row.DismissedBasis != live.Basis {
		t.Errorf("live row after dismiss: dismissed_at=%v dismissed_basis=%v", row.DismissedAt, row.DismissedBasis)
	}
	if row := rows[gone.ID]; row.DismissedAt != nil || row.ClearedAt == nil || !row.ClearedAt.Equal(clearedAt) {
		t.Errorf("gone row changed: dismissed_at=%v cleared_at=%v", row.DismissedAt, row.ClearedAt)
	}
	if row := rows[already.ID]; row.DismissedAt == nil || !row.DismissedAt.Equal(earlierDismissedAt) || row.DismissedBasis == nil || *row.DismissedBasis != oldBasis {
		t.Errorf("already dismissed row changed: dismissed_at=%v dismissed_basis=%v", row.DismissedAt, row.DismissedBasis)
	}
	if row := rows[goneDismissed.ID]; row.DismissedAt == nil || !row.DismissedAt.Equal(earlierDismissedAt) || row.DismissedBasis == nil || *row.DismissedBasis != oldBasis {
		t.Errorf("gone dismissed row changed: dismissed_at=%v dismissed_basis=%v", row.DismissedAt, row.DismissedBasis)
	}

	moreGoneRow := dismissTestRow(t, 2, KindOverdue, "more-gone", 5, "another gone", "basis")
	moreGoneRow.ClearedAt = &clearedAt
	moreGone := insertDismissTestRow(t, db, moreGoneRow)

	dismissed, goneList, err = runDismissTest(t, db, s, by, []AnomalyID{gone.ID, moreGone.ID}, "reason two", now)
	if err != nil {
		t.Fatalf("dismiss all gone: %v", err)
	}
	if dismissed == nil || len(dismissed) != 0 {
		t.Errorf("dismissed = %#v, want non-nil empty slice", dismissed)
	}
	if !slices.Equal(goneList, []AnomalyID{gone.ID, moreGone.ID}) {
		t.Errorf("gone = %v, want [%d %d]", goneList, gone.ID, moreGone.ID)
	}
	if got := len(dismissTestDecisions(t, db)); got != 1 {
		t.Errorf("got %d decisions after all-gone dismiss, want 1", got)
	}

	dismissed, goneList, err = runDismissTest(t, db, s, by, []AnomalyID{already.ID}, "reason three", now)
	if err != nil {
		t.Fatalf("dismiss already dismissed: %v", err)
	}
	if !slices.Equal(dismissed, []AnomalyID{already.ID}) || len(goneList) != 0 {
		t.Errorf("already dismissed result = dismissed %v gone %v, want [%d] []", dismissed, goneList, already.ID)
	}
	if got := len(dismissTestDecisions(t, db)); got != 1 {
		t.Errorf("got %d decisions after already-dismissed dismiss, want 1", got)
	}

	_, _, err = runDismissTest(t, db, s, by, []AnomalyID{watching.ID}, "reason", now)
	e := requireDismissTestCode(t, err, apperr.NotFound)
	if want := fmt.Sprintf("unknown anomaly IDs: %d", watching.ID); e.Detail != want {
		t.Errorf("watching detail = %q, want %q", e.Detail, want)
	}
}

// TestDismissFailEachWrite checks that dismissing several anomalies leaves
// decisions and anomalies unchanged when any write in the transaction fails.
func TestDismissFailEachWrite(t *testing.T) {
	t.Parallel()

	fault := dbtest.NewWriteFault()
	faultModule := core.Module{
		Name:      "test-dismiss-write-fault",
		Resources: []any{fault.Plugin()},
	}
	db := dbtest.Open(t, Module(Options{}), standInDecisionTableModule(t), faultModule)
	led := newFakeLedger()
	s := newService(db, newFakeExternal(), led, newFakeSessions(), Options{})
	by := session.SessionID(11)
	now := dismissTestBaseTime.Add(time.Hour)
	reason := "known issue"

	r1 := insertDismissTestRow(t, db, dismissTestRow(t, 1, KindOverdue, "item:1:overdue", 1, "overdue one", "basis one"))
	r2 := insertDismissTestRow(t, db, dismissTestRow(t, 1, KindPreviousMismatch, "item:1:previous", 1, "order two", "basis two"))
	r3 := insertDismissTestRow(t, db, dismissTestRow(t, 2, KindTargetCommitUnrecorded, "target:c3", 0, "new commit on target branch", "basis three"))
	ids := []AnomalyID{r2.ID, r1.ID, r3.ID}

	do := func() error {
		return dbtx.Write(t.Context(), db, func(tx *gorm.DB) error {
			_, _, err := s.dismiss(tx, by, ids, reason, now)
			return err
		})
	}
	dbtest.FailEachWrite(t, db, fault, do)

	decisions := dismissTestDecisions(t, db)
	if len(decisions) != 2 {
		t.Fatalf("got %d decisions after FailEachWrite, want 2", len(decisions))
	}
	assertDismissTestDecision(t, decisions[0], 1, 1, fmt.Sprintf("anomaly %d: %s\nanomaly %d: %s", r1.ID, r1.Text, r2.ID, r2.Text), reason, by, now)
	assertDismissTestDecision(t, decisions[1], 2, 0, fmt.Sprintf("anomaly %d: %s", r3.ID, r3.Text), reason, by, now)

	rows := loadDismissTestRows(t, db, ids...)
	for _, orig := range []anomalyRow{r1, r2, r3} {
		row := rows[orig.ID]
		if row.DismissedAt == nil || !row.DismissedAt.Equal(now) || row.DismissedBasis == nil || *row.DismissedBasis != orig.Basis {
			t.Errorf("anomaly %d after successful run: dismissed_at=%v dismissed_basis=%v", orig.ID, row.DismissedAt, row.DismissedBasis)
		}
	}
	if current := dismissTestCurrent(t, db); len(current) != 0 {
		t.Errorf("current anomalies after dismiss = %v, want none", current)
	}
}

// TestDismissCallerTransaction checks that dismiss reads the anomaly list in
// the caller's transaction, seeing a cleared_at update made in that same
// transaction.
func TestDismissCallerTransaction(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}), standInDecisionTableModule(t))
	led := newFakeLedger()
	s := newService(db, newFakeExternal(), led, newFakeSessions(), Options{})
	now := dismissTestBaseTime.Add(time.Hour)
	by := session.SessionID(6)
	row := insertDismissTestRow(t, db, dismissTestRow(t, 1, KindOverdue, "item:10:overdue", 10, "overdue", "basis"))

	var dismissed, gone []AnomalyID
	err := dbtx.Write(t.Context(), db, func(tx *gorm.DB) error {
		if err := tx.Model(&anomalyRow{}).Where("id = ?", row.ID).Update("cleared_at", now).Error; err != nil {
			return err
		}
		var dismissErr error
		dismissed, gone, dismissErr = s.dismiss(tx, by, []AnomalyID{row.ID}, "reason", now)
		return dismissErr
	})
	if err != nil {
		t.Fatalf("dismiss in caller transaction: %v", err)
	}
	if len(dismissed) != 0 {
		t.Errorf("dismissed = %v, want none for row cleared in the same transaction", dismissed)
	}
	if !slices.Equal(gone, []AnomalyID{row.ID}) {
		t.Errorf("gone = %v, want [%d]", gone, row.ID)
	}
	if decisions := dismissTestDecisions(t, db); len(decisions) != 0 {
		t.Errorf("got %d decisions after dismissing row cleared in same transaction, want 0", len(decisions))
	}
	loaded := loadDismissTestRows(t, db, row.ID)[row.ID]
	if loaded.ClearedAt == nil || !loaded.ClearedAt.Equal(now) || loaded.DismissedAt != nil {
		t.Errorf("row after same-transaction dismiss = %+v, want cleared at %v and not dismissed", loaded, now)
	}
}

func dismissTestRow(t *testing.T, project external.ProjectID, kind Kind, key string, item ledger.ItemID, text, basisText string, tips ...string) anomalyRow {
	t.Helper()
	tell, err := encodeTell([]rules.Role{rules.RoleOwner})
	if err != nil {
		t.Fatalf("encodeTell: %v", err)
	}
	basis, err := encodeBasis(basisText, tips)
	if err != nil {
		t.Fatalf("encodeBasis: %v", err)
	}
	raisedAt := dismissTestBaseTime.Add(2 * time.Minute)
	return anomalyRow{
		ProjectID: project,
		Kind:      kind,
		Key:       key,
		ItemID:    itemIDPointer(item),
		Since:     dismissTestBaseTime,
		Text:      text,
		Tell:      tell,
		Basis:     basis,
		RaisedAt:  &raisedAt,
	}
}

func insertDismissTestRow(t *testing.T, db *gorm.DB, row anomalyRow) anomalyRow {
	t.Helper()
	if err := db.Create(&row).Error; err != nil {
		t.Fatalf("insert anomaly %s: %v", row.Key, err)
	}
	if row.ID == 0 {
		t.Fatalf("insert anomaly %s: ID is zero", row.Key)
	}
	return row
}

func runDismissTest(t *testing.T, db *gorm.DB, s *service, by session.SessionID, ids []AnomalyID, reason string, now time.Time) (dismissed, gone []AnomalyID, err error) {
	t.Helper()
	err = dbtx.Write(t.Context(), db, func(tx *gorm.DB) error {
		var dismissErr error
		dismissed, gone, dismissErr = s.dismiss(tx, by, ids, reason, now)
		return dismissErr
	})
	return dismissed, gone, err
}

func loadDismissTestRows(t *testing.T, db *gorm.DB, ids ...AnomalyID) map[AnomalyID]anomalyRow {
	t.Helper()
	raw := make([]int64, len(ids))
	for i, id := range ids {
		raw[i] = int64(id)
	}
	var rows []anomalyRow
	if err := db.Where("id IN ?", raw).Find(&rows).Error; err != nil {
		t.Fatalf("load anomalies: %v", err)
	}
	out := make(map[AnomalyID]anomalyRow, len(rows))
	for _, row := range rows {
		out[row.ID] = row
	}
	return out
}

func dismissTestCurrent(t *testing.T, db *gorm.DB) []anomalyRow {
	t.Helper()
	var rows []anomalyRow
	err := db.Where("raised_at IS NOT NULL AND dismissed_at IS NULL AND cleared_at IS NULL").Order("id").Find(&rows).Error
	if err != nil {
		t.Fatalf("load current anomalies: %v", err)
	}
	return rows
}

func dismissTestDecisions(t *testing.T, db *gorm.DB) []ledger.Decision {
	t.Helper()
	decisions, err := loadStandInDecisions(db)
	if err != nil {
		t.Fatalf("load decisions: %v", err)
	}
	return decisions
}

func requireDismissTestCode(t *testing.T, err error, code apperr.Code) *apperr.Error {
	t.Helper()
	if err == nil {
		t.Fatalf("error = nil, want code %s", code)
	}
	got, ok := apperr.CodeOf(err)
	if !ok || got != code {
		t.Fatalf("error = %v (code %v, found %v), want code %s", err, got, ok, code)
	}
	var e *apperr.Error
	if !errors.As(err, &e) {
		t.Fatalf("error %T is not *apperr.Error", err)
	}
	return e
}

func assertDismissTestDecision(t *testing.T, got ledger.Decision, project external.ProjectID, item ledger.ItemID, question, reason string, by session.SessionID, at time.Time) {
	t.Helper()
	if got.ID == 0 {
		t.Error("decision ID is zero")
	}
	if got.Project != project || got.Item != item {
		t.Errorf("decision project/item = %d/%d, want %d/%d", got.Project, got.Item, project, item)
	}
	if got.Question != question {
		t.Errorf("decision question = %q, want %q", got.Question, question)
	}
	if !slices.Equal(got.Options, []string{"Handle", "Do not handle"}) {
		t.Errorf("decision options = %q, want [Handle Do not handle]", got.Options)
	}
	if got.Choice != "Do not handle" {
		t.Errorf("decision choice = %q, want Do not handle", got.Choice)
	}
	if got.Reason != reason {
		t.Errorf("decision reason = %q, want %q", got.Reason, reason)
	}
	if got.Undo != "No undo is needed after correcting it" {
		t.Errorf("decision undo = %q, want No undo is needed after correcting it", got.Undo)
	}
	if got.By != by || !got.At.Equal(at) {
		t.Errorf("decision by/at = %d/%v, want %d/%v", got.By, got.At, by, at)
	}
	if strings.TrimSpace(got.Question) == "" {
		t.Error("decision question is blank")
	}
}
