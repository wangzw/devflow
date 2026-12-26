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

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

func originCheckFacts(readAt time.Time, issues ...external.Issue) external.Facts {
	return external.Facts{Issues: issues, ReadAt: checkReadAt(readAt)}
}

func originCheckIssue(number int, typ, title string) external.Issue {
	return external.Issue{Number: number, Title: title, Open: true, Type: typ}
}

func originCheckUnit(id ledger.ItemID, issue int, title string, owner session.SessionID, status ledger.Event) ledger.Item {
	return ledger.Item{
		ID:      id,
		Project: 1,
		Kind:    ledger.KindUnit,
		Issue:   issue,
		Title:   title,
		Owner:   owner,
		Status:  status,
	}
}

func originCheckHelperUnits(f *checkFixture, now time.Time) {
	f.led.putItem(ledger.Item{ID: 18, Project: 1, Kind: ledger.KindUnit, Issue: 47, Title: "Old export path", Status: ledger.EventCompleted, Ended: true, EndedAt: now.Add(-time.Hour)})
	f.led.putItem(ledger.Item{ID: 12, Project: 1, Kind: ledger.KindUnit, Issue: 41, Title: "Rounding helper", Status: ledger.EventCompleted, Ended: true, EndedAt: now.Add(-time.Hour)})
}

func originCheckStoredBasis(t *testing.T, row anomalyRow) string {
	t.Helper()
	stored, err := decodeBasis(row.Basis)
	if err != nil {
		t.Fatalf("decode basis of %s %s: %v", row.Kind, row.Key, err)
	}
	return stored.Basis
}

func originCheckOriginRows(rows []anomalyRow) []anomalyRow {
	out := make([]anomalyRow, 0)
	for _, row := range rows {
		switch row.Kind {
		case KindOriginConflict, KindOriginUnrecorded, KindOriginUnknown:
			out = append(out, row)
		}
	}
	return out
}

func originCheckFindRow(rows []anomalyRow, kind Kind, key string) (anomalyRow, bool) {
	for _, row := range rows {
		if row.Kind == kind && row.Key == key {
			return row, true
		}
	}
	return anomalyRow{}, false
}

func originCheckMustRow(t *testing.T, rows []anomalyRow, kind Kind, key string) anomalyRow {
	t.Helper()
	row, ok := originCheckFindRow(rows, kind, key)
	if !ok {
		t.Fatalf("no %s row %s in %+v", kind, key, rows)
	}
	return row
}

func originCheckRaisedTo(t *testing.T, row anomalyRow) []session.SessionID {
	t.Helper()
	if row.RaisedTo == nil {
		return nil
	}
	ids, err := decodeRaisedTo(*row.RaisedTo)
	if err != nil {
		t.Fatalf("decode raised_to %q: %v", *row.RaisedTo, err)
	}
	return ids
}

func originCheckOutageSince(calls []outageCall, project external.ProjectID, since time.Time) bool {
	for _, call := range calls {
		if call.Project == project && call.Since.Equal(since) {
			return true
		}
	}
	return false
}

func originCheckNoticeForID(t *testing.T, notices []standInNoticeRow, id AnomalyID) (standInNoticeRow, bool) {
	t.Helper()
	for _, notice := range notices {
		if slices.Contains(noticeRowDataIDs(t, notice), int64(id)) {
			return notice, true
		}
	}
	return standInNoticeRow{}, false
}

func originCheckNoticeLines(t *testing.T, notice standInNoticeRow, rows map[AnomalyID]anomalyRow, wantIDs []int64) {
	t.Helper()
	if got := noticeRowDataIDs(t, notice); !slices.Equal(got, wantIDs) {
		t.Fatalf("notice data ids = %v, want %v", got, wantIDs)
	}
	lines := strings.Split(notice.Text, "\n")
	if len(lines) != len(wantIDs) {
		t.Fatalf("notice has %d lines %q, want %d", len(lines), notice.Text, len(wantIDs))
	}
	for i, id := range wantIDs {
		row, ok := rows[AnomalyID(id)]
		if !ok {
			t.Fatalf("notice references unknown anomaly %d", id)
		}
		want := fmt.Sprintf("%d  %s", row.ID, row.Text)
		if lines[i] != want {
			t.Errorf("notice line %d = %q, want %q", i, lines[i], want)
		}
	}
}

func originCheckRowMap(rows []anomalyRow) map[AnomalyID]anomalyRow {
	out := make(map[AnomalyID]anomalyRow, len(rows))
	for _, row := range rows {
		out[row.ID] = row
	}
	return out
}

func originCheckNoticeAndDecisionModule(t testing.TB) core.Module {
	t.Helper()
	return dbtest.Migrations(t, map[string]string{
		"0001_stand_in_notices.sql": `CREATE TABLE stand_in_notices (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id INTEGER NOT NULL,
    item_id INTEGER NOT NULL,
    event TEXT NOT NULL,
    text TEXT NOT NULL,
    data TEXT NOT NULL,
    recipients TEXT NOT NULL,
    at DATETIME NOT NULL
);`,
		"0002_stand_in_decisions.sql": `CREATE TABLE stand_in_decisions (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id INTEGER NOT NULL,
    item_id INTEGER NOT NULL,
    question TEXT NOT NULL,
    options TEXT NOT NULL,
    choice TEXT NOT NULL,
    reason TEXT NOT NULL,
    undo TEXT NOT NULL,
    by_session INTEGER NOT NULL,
    at DATETIME NOT NULL
);`,
	})
}

func originCheckNewDismissFixture(t *testing.T, now time.Time, grace time.Duration) *checkFixture {
	t.Helper()
	db := dbtest.Open(t, Module(Options{}), originCheckNoticeAndDecisionModule(t))
	f := newCheckFixtureOnDB(t, db, now, Options{Interval: time.Minute, Grace: grace})
	f.addProject(1, "example/app")
	return f
}

// TestOriginScenarioConflictDesignExample checks the REQ-reconcile-057
// example raises an origin conflict without grace and delivers its full notice.
func TestOriginScenarioConflictDesignExample(t *testing.T) {
	t.Parallel()

	now := checkBase
	originAt := now.Add(-20 * time.Minute)
	tracedAt := now.Add(-10 * time.Minute)
	fix := "1d0abcd1234567890"
	writer := "77e1234567890"

	f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 20 * time.Minute})
	f.addProject(1, "example/app")
	f.led.putOriginsFrom(60)
	f.led.putItem(originCheckUnit(75, 65, "Fix export rounding", 101, ledger.EventSubmitted))
	originCheckHelperUnits(f, now)
	origin := ledger.DefectOrigin{Item: 75, Items: []ledger.ItemID{18}, At: originAt}
	trace := ledger.OriginTrace{
		Event: 501, Item: 75, Current: true, State: ledger.TraceReady, TracedAt: tracedAt,
		Lines: []ledger.TraceLine{{Fix: fix, Commit: writer, Unit: 12, Lines: 6}},
	}
	f.led.putOrigin(75, origin)
	f.led.putTraces(75, trace)
	f.ext.putFacts(1, originCheckFacts(now.Add(-time.Minute), originCheckIssue(65, "Bug", "Fix export rounding")))

	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)}); err != nil {
		t.Fatalf("check: %v", err)
	}
	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 1 {
		t.Fatalf("anomalies = %d, want 1: %+v", len(rows), rows)
	}
	row := rows[0]
	wantBasis := OriginBasis(origin, trace)
	wantText := "Unit example/app#65 (Fix export rounding): introduced by Unit example/app#47 (Old export path); " +
		"code trace of fix 1d0abcd: 6 lines from 77e1234 of Unit example/app#41 (Rounding helper)"
	if row.Kind != KindOriginConflict || row.Key != "item/75" || row.itemID() != 75 {
		t.Fatalf("row = %+v, want origin-conflict item/75", row)
	}
	if row.RaisedAt == nil || !row.RaisedAt.Equal(now) || row.Since != now {
		t.Errorf("raised_at=%v since=%v, want both %v with no grace", row.RaisedAt, row.Since, now)
	}
	if row.NotifiedAt == nil || !row.NotifiedAt.Equal(now) {
		t.Errorf("notified_at = %v, want %v", row.NotifiedAt, now)
	}
	if !slices.Equal(originCheckRaisedTo(t, row), []session.SessionID{101}) {
		t.Errorf("raised_to = %v, want [101]", originCheckRaisedTo(t, row))
	}
	if got := originCheckStoredBasis(t, row); got != wantBasis {
		t.Errorf("basis = %q, want %q", got, wantBasis)
	}
	if row.Text != wantText {
		t.Errorf("text = %q, want %q", row.Text, wantText)
	}
	for _, part := range []string{"example/app#47", "example/app#41", "1d0abcd", "77e1234", "6 lines"} {
		if !strings.Contains(row.Text, part) {
			t.Errorf("text %q missing %q", row.Text, part)
		}
	}

	notices := loadStandInNotices(t, f.db)
	if len(notices) != 1 {
		t.Fatalf("notices = %d, want 1: %+v", len(notices), notices)
	}
	notice := notices[0]
	if notice.Event != notify.EventAnomaly || notice.ProjectID != 1 || notice.ItemID != 75 || !notice.At.Equal(now) {
		t.Errorf("notice event=%q project=%d item=%d at=%v", notice.Event, notice.ProjectID, notice.ItemID, notice.At)
	}
	if !slices.Equal(noticeRowRecipients(t, notice), []session.SessionID{101}) {
		t.Errorf("notice recipients = %v, want [101]", noticeRowRecipients(t, notice))
	}
	originCheckNoticeLines(t, notice, originCheckRowMap(rows), []int64{int64(row.ID)})

	current, err := f.svc.Current(f.db, []external.ProjectID{1}, nil)
	if err != nil {
		t.Fatalf("Current: %v", err)
	}
	if len(current) != 1 {
		t.Fatalf("Current = %d anomalies, want 1: %+v", len(current), current)
	}
	item := ledger.ItemID(75)
	currentItem, err := f.svc.Current(f.db, nil, &item)
	if err != nil {
		t.Fatalf("Current(item): %v", err)
	}
	if len(currentItem) != 1 || currentItem[0].ID != row.ID {
		t.Errorf("Current(item) = %+v, want anomaly %d", currentItem, row.ID)
	}
	got := current[0]
	if got.ID != row.ID || got.Project != 1 || got.Kind != KindOriginConflict || got.Item == nil || *got.Item != 75 ||
		got.Text != wantText || !got.Since.Equal(now) || !slices.Equal(got.Recipients, []session.SessionID{101}) {
		t.Errorf("Current anomaly = %+v", got)
	}

	conflicts, err := f.svc.OriginConflicts(f.db, []ledger.ItemID{75})
	if err != nil {
		t.Fatalf("OriginConflicts: %v", err)
	}
	conflict, ok := conflicts[75]
	if !ok || len(conflicts) != 1 || conflict.Anomaly != row.ID || !conflict.DismissedAt.IsZero() ||
		conflict.Reason != "" || conflict.DismissedBasis != "" {
		t.Errorf("OriginConflicts = %+v, want anomaly %d only", conflicts, row.ID)
	}
}

// TestOriginScenarioConflictClearsWhenOriginMatches checks a conflict
// disappears once the recorded origin matches a traced unit and leaves no conflict entry.
func TestOriginScenarioConflictClearsWhenOriginMatches(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 20 * time.Minute})
	f.addProject(1, "example/app")
	f.led.putOriginsFrom(60)
	f.led.putItem(originCheckUnit(75, 65, "Fix export rounding", 101, ledger.EventSubmitted))
	originCheckHelperUnits(f, now)
	origin := ledger.DefectOrigin{Item: 75, Items: []ledger.ItemID{18}, At: now.Add(-20 * time.Minute)}
	f.led.putOrigin(75, origin)
	f.led.putTraces(75, ledger.OriginTrace{
		Event: 501, Item: 75, Current: true, State: ledger.TraceReady, TracedAt: now.Add(-10 * time.Minute),
		Lines: []ledger.TraceLine{{Fix: "1d0abcd", Commit: "77e1234", Unit: 12, Lines: 6}},
	})
	f.ext.putFacts(1, originCheckFacts(now.Add(-time.Minute), originCheckIssue(65, "Bug", "Fix export rounding")))
	rules := checkEmptyRules(t)
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: rules}); err != nil {
		t.Fatalf("first check: %v", err)
	}
	first := originCheckMustRow(t, loadCheckAnomalies(t, f.db), KindOriginConflict, "item/75")

	f.led.putOrigin(75, ledger.DefectOrigin{Item: 75, Items: []ledger.ItemID{12}, At: origin.At.Add(time.Minute)})
	next := now.Add(time.Minute)
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: next, Rules: rules}); err != nil {
		t.Fatalf("second check: %v", err)
	}
	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 1 || rows[0].ID != first.ID || rows[0].ClearedAt == nil || !rows[0].ClearedAt.Equal(next) {
		t.Errorf("rows after matching origin = %+v, want original cleared at %v", rows, next)
	}
	current, err := f.svc.Current(f.db, []external.ProjectID{1}, nil)
	if err != nil || len(current) != 0 {
		t.Errorf("Current after clear = %+v, %v; want empty", current, err)
	}
	conflicts, err := f.svc.OriginConflicts(f.db, []ledger.ItemID{75})
	if err != nil || len(conflicts) != 0 {
		t.Errorf("OriginConflicts after clear = %+v, %v; want empty", conflicts, err)
	}
	if notices := loadStandInNotices(t, f.db); len(notices) != 1 {
		t.Errorf("notices after clear = %d, want 1", len(notices))
	}
}

// TestOriginCheckConflictBasisUpdateNoRenotify checks a changed trace updates
// a live conflict basis and text without re-notifying.
func TestOriginCheckConflictBasisUpdateNoRenotify(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 20 * time.Minute})
	f.addProject(1, "example/app")
	f.led.putOriginsFrom(60)
	f.led.putItem(originCheckUnit(75, 65, "Fix export rounding", 101, ledger.EventSubmitted))
	originCheckHelperUnits(f, now)
	origin := ledger.DefectOrigin{Item: 75, Items: []ledger.ItemID{18}, At: now.Add(-20 * time.Minute)}
	f.led.putOrigin(75, origin)
	firstTrace := ledger.OriginTrace{
		Event: 501, Item: 75, Current: true, State: ledger.TraceReady, TracedAt: now.Add(-10 * time.Minute),
		Lines: []ledger.TraceLine{{Fix: "1d0abcd1234", Commit: "77e1234567", Unit: 12, Lines: 6}},
	}
	f.led.putTraces(75, firstTrace)
	f.ext.putFacts(1, originCheckFacts(now.Add(-time.Minute), originCheckIssue(65, "Bug", "Fix export rounding")))
	rules := checkEmptyRules(t)
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: rules}); err != nil {
		t.Fatalf("first check: %v", err)
	}
	first := originCheckMustRow(t, loadCheckAnomalies(t, f.db), KindOriginConflict, "item/75")

	secondTrace := ledger.OriginTrace{
		Event: 502, Item: 75, Current: true, State: ledger.TraceReady, TracedAt: now.Add(-5 * time.Minute),
		Lines: []ledger.TraceLine{{Fix: "aaaaaaa1234", Commit: "88f5678abc", Unit: 12, Lines: 3}},
	}
	f.led.putTraces(75, secondTrace)
	next := now.Add(time.Minute)
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: next, Rules: rules}); err != nil {
		t.Fatalf("second check: %v", err)
	}
	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 1 || rows[0].ID != first.ID || rows[0].ClearedAt != nil {
		t.Fatalf("rows after trace change = %+v, want same live row %d", rows, first.ID)
	}
	row := rows[0]
	if row.RaisedAt == nil || !row.RaisedAt.Equal(now) || row.NotifiedAt == nil || !row.NotifiedAt.Equal(now) {
		t.Errorf("raised_at=%v notified_at=%v, want original %v", row.RaisedAt, row.NotifiedAt, now)
	}
	if got, want := originCheckStoredBasis(t, row), OriginBasis(origin, secondTrace); got != want {
		t.Errorf("basis = %q, want %q", got, want)
	}
	if !strings.Contains(row.Text, "aaaaaaa") || !strings.Contains(row.Text, "3 lines from 88f5678") {
		t.Errorf("text = %q, want updated second trace", row.Text)
	}
	if notices := loadStandInNotices(t, f.db); len(notices) != 1 {
		t.Errorf("notices = %d, want 1 after basis update", len(notices))
	}
}

// TestOriginScenarioDismissedBasisChangeAndRebuild checks a dismissed
// conflict stays silent while unchanged, reports a basis mismatch before the
// next check, and is rebuilt as a new raised row after the trace changes.
func TestOriginScenarioDismissedBasisChangeAndRebuild(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := originCheckNewDismissFixture(t, now, 20*time.Minute)
	f.led.putOriginsFrom(60)
	f.led.putItem(originCheckUnit(76, 66, "Fix import encoding", 101, ledger.EventSubmitted))
	originCheckHelperUnits(f, now)
	origin := ledger.DefectOrigin{Item: 76, Items: []ledger.ItemID{18}, At: now.Add(-20 * time.Minute)}
	firstTrace := ledger.OriginTrace{
		Event: 501, Item: 76, Current: true, State: ledger.TraceReady, TracedAt: now.Add(-10 * time.Minute),
		Lines: []ledger.TraceLine{{Fix: "1d0abcd1234", Commit: "77e1234567", Unit: 12, Lines: 6}},
	}
	f.led.putOrigin(76, origin)
	f.led.putTraces(76, firstTrace)
	f.ext.putFacts(1, originCheckFacts(now.Add(-time.Minute), originCheckIssue(66, "Bug", "Fix import encoding")))
	rules := checkEmptyRules(t)
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: rules}); err != nil {
		t.Fatalf("first check: %v", err)
	}
	first := originCheckMustRow(t, loadCheckAnomalies(t, f.db), KindOriginConflict, "item/76")
	oldBasis := OriginBasis(origin, firstTrace)

	dismissedAt := now.Add(time.Minute)
	if _, _, err := runDismissTest(t, f.db, f.svc, 9, []AnomalyID{first.ID}, "known conflict", dismissedAt); err != nil {
		t.Fatalf("dismiss: %v", err)
	}
	afterDismiss, err := f.svc.OriginConflicts(f.db, []ledger.ItemID{76})
	if err != nil {
		t.Fatalf("OriginConflicts after dismiss: %v", err)
	}
	if conflict := afterDismiss[76]; conflict.Anomaly != first.ID || conflict.DismissedBasis != oldBasis ||
		conflict.Reason != "known conflict" || !conflict.DismissedAt.Equal(dismissedAt) {
		t.Errorf("OriginConflicts after dismiss = %+v, want dismissed anomaly %d with basis %q", afterDismiss, first.ID, oldBasis)
	}

	secondTrace := ledger.OriginTrace{
		Event: 502, Item: 76, Current: true, State: ledger.TraceReady, TracedAt: now.Add(-5 * time.Minute),
		Lines: []ledger.TraceLine{{Fix: "aaaaaaa1234", Commit: "88f5678abc", Unit: 12, Lines: 4}},
	}
	newBasis := OriginBasis(origin, secondTrace)
	if newBasis == oldBasis {
		t.Fatalf("new basis %q equals old basis", newBasis)
	}
	f.led.putTraces(76, secondTrace)
	stale, err := f.svc.OriginConflicts(f.db, []ledger.ItemID{76})
	if err != nil {
		t.Fatalf("OriginConflicts before recheck: %v", err)
	}
	if conflict := stale[76]; conflict.Anomaly != first.ID || conflict.DismissedBasis == newBasis || conflict.DismissedBasis != oldBasis {
		t.Errorf("OriginConflicts before recheck = %+v, want old anomaly %d and old basis differing from %q", stale, first.ID, newBasis)
	}

	next := now.Add(2 * time.Minute)
	if err = f.svc.check(t.Context(), checkRequest{Project: 1, Now: next, Rules: rules}); err != nil {
		t.Fatalf("recheck: %v", err)
	}
	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 2 {
		t.Fatalf("rows after trace change = %d, want cleared old and new: %+v", len(rows), rows)
	}
	oldRow, ok := originCheckFindRow(rows, KindOriginConflict, "item/76")
	if !ok {
		t.Fatalf("old row missing after recheck: %+v", rows)
	}
	if oldRow.ID != first.ID || oldRow.ClearedAt == nil || !oldRow.ClearedAt.Equal(next) ||
		oldRow.DismissedAt == nil || !oldRow.DismissedAt.Equal(dismissedAt) {
		t.Errorf("old row = %+v, want cleared at %v with dismissal kept", oldRow, next)
	}
	var rebuilt anomalyRow
	foundNew := false
	for _, row := range rows {
		if row.ID != first.ID {
			rebuilt = row
			foundNew = true
		}
	}
	if !foundNew {
		t.Fatalf("no rebuilt row in %+v", rows)
	}
	if rebuilt.Kind != KindOriginConflict || rebuilt.Key != "item/76" || rebuilt.RaisedAt == nil || !rebuilt.RaisedAt.Equal(next) ||
		rebuilt.NotifiedAt == nil || !rebuilt.NotifiedAt.Equal(next) || rebuilt.DismissedAt != nil || rebuilt.ClearedAt != nil {
		t.Errorf("rebuilt row = %+v, want live raised and notified at %v", rebuilt, next)
	}
	if got := originCheckStoredBasis(t, rebuilt); got != newBasis {
		t.Errorf("rebuilt basis = %q, want %q", got, newBasis)
	}
	if !strings.Contains(rebuilt.Text, "aaaaaaa") || !strings.Contains(rebuilt.Text, "4 lines from 88f5678") {
		t.Errorf("rebuilt text = %q, want new trace details", rebuilt.Text)
	}
	notices := loadStandInNotices(t, f.db)
	if len(notices) != 2 {
		t.Fatalf("notices = %d, want 2: %+v", len(notices), notices)
	}
	notice, ok := originCheckNoticeForID(t, notices, rebuilt.ID)
	if !ok || notice.ItemID != 76 || !slices.Equal(noticeRowRecipients(t, notice), []session.SessionID{101}) {
		t.Errorf("rebuilt notice = %+v (found=%v), want item 76 to owner 101", notice, ok)
	}
	conflicts, err := f.svc.OriginConflicts(f.db, []ledger.ItemID{76})
	if err != nil {
		t.Fatalf("OriginConflicts after rebuild: %v", err)
	}
	if conflict := conflicts[76]; conflict.Anomaly != rebuilt.ID || !conflict.DismissedAt.IsZero() ||
		conflict.Reason != "" || conflict.DismissedBasis != "" {
		t.Errorf("OriginConflicts after rebuild = %+v, want new live anomaly %d", conflicts, rebuilt.ID)
	}
	current, err := f.svc.Current(f.db, []external.ProjectID{1}, nil)
	if err != nil || len(current) != 1 || current[0].ID != rebuilt.ID {
		t.Errorf("Current after rebuild = %+v, %v; want anomaly %d", current, err, rebuilt.ID)
	}
}

// TestOriginScenarioTraceNoConflict checks pending, unavailable, missing,
// unattributed and matching traces never produce an origin conflict.
func TestOriginScenarioTraceNoConflict(t *testing.T) {
	t.Parallel()

	baseNow := checkBase
	tracedAt := baseNow.Add(-10 * time.Minute)
	cases := []struct {
		name   string
		traces []ledger.OriginTrace
	}{
		{name: "no trace", traces: nil},
		{name: "pending", traces: []ledger.OriginTrace{{Event: 501, Item: 75, Current: true, State: ledger.TracePending, TracedAt: tracedAt}}},
		{name: "unavailable", traces: []ledger.OriginTrace{{Event: 501, Item: 75, Current: true, State: ledger.TraceUnavailable, TracedAt: tracedAt}}},
		{name: "ready no lines", traces: []ledger.OriginTrace{{Event: 501, Item: 75, Current: true, State: ledger.TraceReady, TracedAt: tracedAt}}},
		{name: "ready unattributed only", traces: []ledger.OriginTrace{{
			Event: 501, Item: 75, Current: true, State: ledger.TraceReady, TracedAt: tracedAt,
			Lines: []ledger.TraceLine{{Fix: "1d0abcd1234", Commit: "77e1234567", Unit: 0, Lines: 6}},
		}}},
		{name: "ready common unit", traces: []ledger.OriginTrace{{
			Event: 501, Item: 75, Current: true, State: ledger.TraceReady, TracedAt: tracedAt,
			Lines: []ledger.TraceLine{{Fix: "1d0abcd1234", Commit: "77e1234567", Unit: 18, Lines: 6}},
		}}},
		{name: "ready common unit among others", traces: []ledger.OriginTrace{{
			Event: 501, Item: 75, Current: true, State: ledger.TraceReady, TracedAt: tracedAt,
			Lines: []ledger.TraceLine{
				{Fix: "1d0abcd1234", Commit: "77e1234567", Unit: 12, Lines: 6},
				{Fix: "1d0abcd1234", Commit: "88f5678abc", Unit: 18, Lines: 2},
			},
		}}},
		{name: "only non-current conflict", traces: []ledger.OriginTrace{{
			Event: 500, Item: 75, Current: false, State: ledger.TraceReady, TracedAt: tracedAt,
			Lines: []ledger.TraceLine{{Fix: "1d0abcd1234", Commit: "77e1234567", Unit: 12, Lines: 6}},
		}}},
		{name: "current pending non-current conflict", traces: []ledger.OriginTrace{
			{
				Event: 500, Item: 75, Current: false, State: ledger.TraceReady, TracedAt: tracedAt,
				Lines: []ledger.TraceLine{{Fix: "1d0abcd1234", Commit: "77e1234567", Unit: 12, Lines: 6}},
			},
			{Event: 501, Item: 75, Current: true, State: ledger.TracePending, TracedAt: tracedAt},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newCheckFixture(t, baseNow, Options{Interval: time.Minute, Grace: 20 * time.Minute})
			f.addProject(1, "example/app")
			f.led.putOriginsFrom(60)
			f.led.putItem(originCheckUnit(75, 65, "Fix export rounding", 101, ledger.EventSubmitted))
			originCheckHelperUnits(f, baseNow)
			f.led.putOrigin(75, ledger.DefectOrigin{Item: 75, Items: []ledger.ItemID{18}, At: baseNow.Add(-20 * time.Minute)})
			if tc.traces != nil {
				f.led.putTraces(75, tc.traces...)
			}
			f.ext.putFacts(1, originCheckFacts(baseNow.Add(-time.Minute), originCheckIssue(65, "Bug", "Fix export rounding")))

			if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: baseNow, Rules: checkEmptyRules(t)}); err != nil {
				t.Fatalf("check: %v", err)
			}
			rows := loadCheckAnomalies(t, f.db)
			if len(rows) != 0 {
				t.Errorf("anomalies = %+v, want none", rows)
			}
			if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
				t.Errorf("notices = %+v, want none", notices)
			}
			conflicts, err := f.svc.OriginConflicts(f.db, []ledger.ItemID{75})
			if err != nil || len(conflicts) != 0 {
				t.Errorf("OriginConflicts = %+v, %v; want empty", conflicts, err)
			}
		})
	}
}

// TestOriginCheckCurrentTraceSelection checks the check flow selects the
// current trace for conflict detection when several traces are stored.
func TestOriginCheckCurrentTraceSelection(t *testing.T) {
	t.Parallel()

	now := checkBase
	originAt := now.Add(-30 * time.Minute)
	oldTracedAt := now.Add(-20 * time.Minute)
	tracedAt := now.Add(-10 * time.Minute)

	t.Run("current conflicting trace raises", func(t *testing.T) {
		t.Parallel()
		f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 20 * time.Minute})
		f.addProject(1, "example/app")
		f.led.putOriginsFrom(60)
		f.led.putItem(originCheckUnit(75, 65, "Fix export rounding", 101, ledger.EventSubmitted))
		originCheckHelperUnits(f, now)
		origin := ledger.DefectOrigin{Item: 75, Items: []ledger.ItemID{18}, At: originAt}
		f.led.putOrigin(75, origin)
		nonCurrent := ledger.OriginTrace{
			Event: 500, Item: 75, Current: false, State: ledger.TraceReady, TracedAt: oldTracedAt,
			Lines: []ledger.TraceLine{{Fix: "aaaaaaa", Commit: "1111111", Unit: 18, Lines: 1}},
		}
		current := ledger.OriginTrace{
			Event: 502, Item: 75, Current: true, State: ledger.TraceReady, TracedAt: tracedAt,
			Lines: []ledger.TraceLine{{Fix: "1d0abcd1234", Commit: "77e1234567", Unit: 12, Lines: 6}},
		}
		f.led.putTraces(75, current, nonCurrent)
		f.ext.putFacts(1, originCheckFacts(now.Add(-time.Minute), originCheckIssue(65, "Bug", "Fix export rounding")))

		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)}); err != nil {
			t.Fatalf("check: %v", err)
		}
		row := originCheckMustRow(t, loadCheckAnomalies(t, f.db), KindOriginConflict, "item/75")
		if got, want := originCheckStoredBasis(t, row), OriginBasis(origin, current); got != want {
			t.Errorf("basis = %q, want current trace basis %q", got, want)
		}
		if strings.Contains(row.Text, "aaaaaaa") || !strings.Contains(row.Text, "1d0abcd") {
			t.Errorf("text = %q, want current trace fix only", row.Text)
		}
	})

	t.Run("current matching trace hides non-current conflict", func(t *testing.T) {
		t.Parallel()
		f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 20 * time.Minute})
		f.addProject(1, "example/app")
		f.led.putOriginsFrom(60)
		f.led.putItem(originCheckUnit(75, 65, "Fix export rounding", 101, ledger.EventSubmitted))
		originCheckHelperUnits(f, now)
		f.led.putOrigin(75, ledger.DefectOrigin{Item: 75, Items: []ledger.ItemID{18}, At: originAt})
		f.led.putTraces(75,
			ledger.OriginTrace{
				Event: 500, Item: 75, Current: false, State: ledger.TraceReady, TracedAt: oldTracedAt,
				Lines: []ledger.TraceLine{{Fix: "1d0abcd1234", Commit: "77e1234567", Unit: 12, Lines: 6}},
			},
			ledger.OriginTrace{
				Event: 502, Item: 75, Current: true, State: ledger.TraceReady, TracedAt: tracedAt,
				Lines: []ledger.TraceLine{{Fix: "aaaaaaa1234", Commit: "1111111abc", Unit: 18, Lines: 1}},
			},
		)
		f.ext.putFacts(1, originCheckFacts(now.Add(-time.Minute), originCheckIssue(65, "Bug", "Fix export rounding")))

		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)}); err != nil {
			t.Fatalf("check: %v", err)
		}
		if rows := loadCheckAnomalies(t, f.db); len(rows) != 0 {
			t.Errorf("anomalies = %+v, want none because current trace matches origin", rows)
		}
	})
}

// TestOriginScenarioUnrecordedGrace checks origin-unrecorded starts its grace
// on first observation, raises after the grace period, and clears on a recorded
// origin, an unknown origin or withdrawal.
func TestOriginScenarioUnrecordedGrace(t *testing.T) {
	t.Parallel()

	t0 := checkBase
	grace := 20 * time.Minute
	f := newCheckFixture(t, t0, Options{Interval: time.Minute, Grace: grace})
	f.addProject(1, "example/app")
	f.led.putOriginsFrom(70)
	f.led.putItem(originCheckUnit(72, 62, "Fix import encoding", 101, ledger.EventCreated))
	f.led.putItem(originCheckUnit(73, 63, "Fix date parsing", 101, ledger.EventCreated))
	f.led.putItem(originCheckUnit(74, 64, "Withdrawn bug fix", 101, ledger.EventWithdrawn))
	f.led.putItem(originCheckUnit(75, 65, "Fix export rounding", 101, ledger.EventCreated))
	originCheckHelperUnits(f, t0)
	f.ext.putFacts(1, originCheckFacts(t0.Add(-time.Minute),
		originCheckIssue(62, "Bug", "Fix import encoding"),
		originCheckIssue(63, "Bug", "Fix date parsing"),
		originCheckIssue(64, "Bug", "Withdrawn bug fix"),
		originCheckIssue(65, "Bug", "Fix export rounding"),
	))
	rules := checkEmptyRules(t)

	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: t0, Rules: rules}); err != nil {
		t.Fatalf("watch check: %v", err)
	}
	rows := originCheckOriginRows(loadCheckAnomalies(t, f.db))
	if len(rows) != 3 {
		t.Fatalf("origin rows at first check = %d, want 3: %+v", len(rows), rows)
	}
	for _, item := range []ledger.ItemID{72, 73, 75} {
		row := originCheckMustRow(t, rows, KindOriginUnrecorded, fmt.Sprintf("item/%d", item))
		if row.RaisedAt != nil || row.NotifiedAt != nil || row.RaisedTo != nil || !row.Since.Equal(t0) {
			t.Errorf("watching row %d = %+v, want since %v unraised and unnotified", item, row, t0)
		}
		if got := originCheckStoredBasis(t, row); got != "" {
			t.Errorf("origin-unrecorded row %d basis = %q, want empty", item, got)
		}
	}
	if _, ok := originCheckFindRow(rows, KindOriginUnrecorded, "item/74"); ok {
		t.Errorf("withdrawn unit 74 produced an origin row")
	}
	if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
		t.Fatalf("notices while watching = %+v, want none", notices)
	}

	beforeDue := t0.Add(grace - time.Second)
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: beforeDue, Rules: rules}); err != nil {
		t.Fatalf("before due check: %v", err)
	}
	rows = originCheckOriginRows(loadCheckAnomalies(t, f.db))
	for _, row := range rows {
		if row.RaisedAt != nil {
			t.Errorf("row %s raised one second before grace: %+v", row.Key, row)
		}
	}

	due := t0.Add(grace)
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: due, Rules: rules}); err != nil {
		t.Fatalf("due check: %v", err)
	}
	rows = originCheckOriginRows(loadCheckAnomalies(t, f.db))
	if len(rows) != 3 {
		t.Fatalf("origin rows at due check = %d, want 3: %+v", len(rows), rows)
	}
	raisedIDs := make([]int64, 0, 3)
	for _, item := range []ledger.ItemID{72, 73, 75} {
		row := originCheckMustRow(t, rows, KindOriginUnrecorded, fmt.Sprintf("item/%d", item))
		if row.RaisedAt == nil || !row.RaisedAt.Equal(due) || row.NotifiedAt == nil || !row.NotifiedAt.Equal(due) {
			t.Errorf("due row %d = %+v, want raised and notified at %v", item, row, due)
		}
		if !slices.Equal(originCheckRaisedTo(t, row), []session.SessionID{101}) {
			t.Errorf("row %d raised_to = %v, want [101]", item, originCheckRaisedTo(t, row))
		}
		if got := originCheckStoredBasis(t, row); got != "" {
			t.Errorf("raised origin-unrecorded row %d basis = %q, want empty", item, got)
		}
		if !strings.HasSuffix(row.Text, ": bug-fix unit has no introduced-by record") {
			t.Errorf("row %d text = %q", item, row.Text)
		}
		raisedIDs = append(raisedIDs, int64(row.ID))
	}
	notices := loadStandInNotices(t, f.db)
	if len(notices) != 1 {
		t.Fatalf("notices at due check = %d, want one merged notice: %+v", len(notices), notices)
	}
	if notices[0].ItemID != 0 || !slices.Equal(noticeRowRecipients(t, notices[0]), []session.SessionID{101}) {
		t.Errorf("merged notice item=%d recipients=%v, want 0 and [101]", notices[0].ItemID, noticeRowRecipients(t, notices[0]))
	}
	originCheckNoticeLines(t, notices[0], originCheckRowMap(rows), raisedIDs)

	current, err := f.svc.Current(f.db, []external.ProjectID{1}, nil)
	if err != nil || len(current) != 3 {
		t.Fatalf("Current at due check = %+v, %v; want 3", current, err)
	}
	for _, item := range []ledger.ItemID{72, 73, 75} {
		row := originCheckMustRow(t, rows, KindOriginUnrecorded, fmt.Sprintf("item/%d", item))
		found := false
		for _, anomaly := range current {
			if anomaly.ID == row.ID {
				found = true
				if !anomaly.Since.Equal(t0) || !slices.Equal(anomaly.Recipients, []session.SessionID{101}) {
					t.Errorf("Current anomaly %d since=%v recipients=%v", row.ID, anomaly.Since, anomaly.Recipients)
				}
			}
		}
		if !found {
			t.Errorf("Current missing anomaly %d", row.ID)
		}
	}

	f.led.putOrigin(72, ledger.DefectOrigin{Item: 72, Items: []ledger.ItemID{18}, At: due})
	f.led.putOrigin(73, ledger.DefectOrigin{Item: 73, Unknown: "logs incomplete", At: due})
	f.led.putItem(originCheckUnit(75, 65, "Fix export rounding", 101, ledger.EventWithdrawn))
	after := due.Add(time.Minute)
	if err = f.svc.check(t.Context(), checkRequest{Project: 1, Now: after, Rules: rules}); err != nil {
		t.Fatalf("clearing check: %v", err)
	}
	rows = loadCheckAnomalies(t, f.db)
	if len(rows) != 3 {
		t.Fatalf("rows after clearing = %d, want 3 cleared rows: %+v", len(rows), rows)
	}
	for _, item := range []ledger.ItemID{72, 73, 75} {
		row := originCheckMustRow(t, rows, KindOriginUnrecorded, fmt.Sprintf("item/%d", item))
		if row.ClearedAt == nil || !row.ClearedAt.Equal(after) {
			t.Errorf("row %d cleared_at = %v, want %v", item, row.ClearedAt, after)
		}
	}
	current, err = f.svc.Current(f.db, []external.ProjectID{1}, nil)
	if err != nil || len(current) != 0 {
		t.Errorf("Current after clearing = %+v, %v; want empty", current, err)
	}
	if got := len(loadStandInNotices(t, f.db)); got != 1 {
		t.Errorf("notices after clearing = %d, want 1", got)
	}
}

// TestOriginScenarioBoundaryAndType checks REQ-reconcile-062 excludes units at
// or before the origin boundary, tasks and non-Bug issues from origin checks.
func TestOriginScenarioBoundaryAndType(t *testing.T) {
	t.Parallel()

	t0 := checkBase
	grace := 20 * time.Minute
	f := newCheckFixture(t, t0, Options{Interval: time.Minute, Grace: grace})
	f.addProject(1, "example/app")
	f.led.putOriginsFrom(60)
	items := []ledger.Item{
		originCheckUnit(59, 59, "Before boundary", 101, ledger.EventCreated),
		originCheckUnit(60, 60, "At boundary", 101, ledger.EventCreated),
		originCheckUnit(61, 61, "After boundary", 101, ledger.EventCreated),
		{ID: 80, Project: 1, Kind: ledger.KindTask, Issue: 80, Title: "Task with bug issue", Owner: 102, Status: ledger.EventCreated},
		originCheckUnit(81, 81, "Unit with task issue", 103, ledger.EventCreated),
		{ID: 82, Project: 1, Kind: ledger.KindUnit, Title: "Unit without issue", Owner: 104, Status: ledger.EventCreated},
		originCheckUnit(83, 83, "Lowercase bug issue", 105, ledger.EventCreated),
	}
	for _, item := range items {
		f.led.putItem(item)
	}
	f.ext.putFacts(1, originCheckFacts(t0.Add(-time.Minute),
		originCheckIssue(59, "Bug", "Before boundary"),
		originCheckIssue(60, "Bug", "At boundary"),
		originCheckIssue(61, "Bug", "After boundary"),
		originCheckIssue(80, "Bug", "Task with bug issue"),
		originCheckIssue(81, "Task", "Unit with task issue"),
		originCheckIssue(83, "bug", "Lowercase bug issue"),
	))
	rules := checkEmptyRules(t)
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: t0, Rules: rules}); err != nil {
		t.Fatalf("first check: %v", err)
	}
	rows := originCheckOriginRows(loadCheckAnomalies(t, f.db))
	if len(rows) != 1 || rows[0].Key != "item/61" {
		t.Fatalf("origin rows at first check = %+v, want only item/61", rows)
	}
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: t0.Add(grace), Rules: rules}); err != nil {
		t.Fatalf("due check: %v", err)
	}
	rows = originCheckOriginRows(loadCheckAnomalies(t, f.db))
	if len(rows) != 1 || rows[0].Key != "item/61" || rows[0].RaisedAt == nil || !rows[0].RaisedAt.Equal(t0.Add(grace)) {
		t.Fatalf("origin rows at due check = %+v, want raised item/61 only", rows)
	}
	notices := loadStandInNotices(t, f.db)
	if len(notices) != 1 || notices[0].ItemID != 61 || !slices.Equal(noticeRowRecipients(t, notices[0]), []session.SessionID{101}) {
		t.Errorf("notices = %+v, want one for item 61 to owner 101", notices)
	}
}

// TestOriginScenarioUnknownGrace checks origin-unknown starts its grace from
// the submitted event's occurred time, raises at that deadline, and clears
// when the origin becomes a recorded unit.
func TestOriginScenarioUnknownGrace(t *testing.T) {
	t.Parallel()

	base := checkBase
	created := base
	submittedAt := base.Add(10 * time.Minute)
	occurred := submittedAt.Add(-2 * time.Minute)
	watchNow := occurred.Add(10 * time.Minute)
	dueNow := occurred.Add(20 * time.Minute)

	f := newCheckFixture(t, base, Options{Interval: time.Minute, Grace: 20 * time.Minute})
	f.addProject(1, "example/app")
	f.led.putOriginsFrom(60)
	f.led.putItem(originCheckUnit(71, 61, "Fix date parsing", 101, ledger.EventSubmitted))
	f.led.putEvents(71,
		ledger.EventRecord{ID: 710, Item: 71, Event: ledger.EventCreated, ChangesStatus: true, At: created},
		ledger.EventRecord{ID: 711, Item: 71, Event: ledger.EventDispatched, ChangesStatus: true, At: created.Add(time.Minute)},
		ledger.EventRecord{ID: 712, Item: 71, Event: ledger.EventSubmitted, ChangesStatus: true, At: submittedAt, OccurredAt: occurred, Backfilled: true},
	)
	f.led.putOrigin(71, ledger.DefectOrigin{Item: 71, Unknown: "logs incomplete", At: created.Add(2 * time.Minute)})
	originCheckHelperUnits(f, base)
	f.ext.putFacts(1, originCheckFacts(base.Add(-time.Minute), originCheckIssue(61, "Bug", "Fix date parsing")))
	rules := checkEmptyRules(t)

	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: watchNow, Rules: rules}); err != nil {
		t.Fatalf("watch check: %v", err)
	}
	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 1 {
		t.Fatalf("rows while watching = %d, want 1: %+v", len(rows), rows)
	}
	row := rows[0]
	wantText := "Unit example/app#61 (Fix date parsing): submitted while introduced-by is unknown: logs incomplete"
	if row.Kind != KindOriginUnknown || row.Key != "item/71" || row.RaisedAt != nil || row.NotifiedAt != nil ||
		!row.Since.Equal(occurred) || row.Text != wantText || originCheckStoredBasis(t, row) != "unknown:logs incomplete" {
		t.Errorf("watching row = %+v, want since %v and text %q", row, occurred, wantText)
	}
	if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
		t.Fatalf("notices while watching = %+v, want none", notices)
	}
	current, err := f.svc.Current(f.db, []external.ProjectID{1}, nil)
	if err != nil || len(current) != 0 {
		t.Errorf("Current while watching = %+v, %v; want empty", current, err)
	}

	if err = f.svc.check(t.Context(), checkRequest{Project: 1, Now: dueNow, Rules: rules}); err != nil {
		t.Fatalf("due check: %v", err)
	}
	rows = loadCheckAnomalies(t, f.db)
	if len(rows) != 1 || rows[0].ID != row.ID || rows[0].RaisedAt == nil || !rows[0].RaisedAt.Equal(dueNow) ||
		rows[0].NotifiedAt == nil || !rows[0].NotifiedAt.Equal(dueNow) || !slices.Equal(originCheckRaisedTo(t, rows[0]), []session.SessionID{101}) {
		t.Fatalf("row at due check = %+v, want raised and notified at %v", rows, dueNow)
	}
	notices := loadStandInNotices(t, f.db)
	if len(notices) != 1 || notices[0].ItemID != 71 || !slices.Equal(noticeRowRecipients(t, notices[0]), []session.SessionID{101}) {
		t.Fatalf("notices = %+v, want one for item 71 to owner 101", notices)
	}
	originCheckNoticeLines(t, notices[0], originCheckRowMap(rows), []int64{int64(row.ID)})

	f.led.putOrigin(71, ledger.DefectOrigin{Item: 71, Items: []ledger.ItemID{12}, At: dueNow})
	after := dueNow.Add(time.Minute)
	if err = f.svc.check(t.Context(), checkRequest{Project: 1, Now: after, Rules: rules}); err != nil {
		t.Fatalf("clearing check: %v", err)
	}
	rows = loadCheckAnomalies(t, f.db)
	if len(rows) != 1 || rows[0].ClearedAt == nil || !rows[0].ClearedAt.Equal(after) {
		t.Errorf("rows after origin unit = %+v, want cleared at %v", rows, after)
	}
	if current, err = f.svc.Current(f.db, []external.ProjectID{1}, nil); err != nil || len(current) != 0 {
		t.Errorf("Current after clear = %+v, %v; want empty", current, err)
	}
	if got := len(loadStandInNotices(t, f.db)); got != 1 {
		t.Errorf("notices after clear = %d, want 1", got)
	}
}

// TestOriginScenarioUnknownAnchorAndWithdrawal checks origin-unknown requires
// a submission after the latest created or reopened event and skips withdrawn units.
func TestOriginScenarioUnknownAnchorAndWithdrawal(t *testing.T) {
	t.Parallel()

	base := checkBase
	grace := 10 * time.Minute
	f := newCheckFixture(t, base, Options{Interval: time.Minute, Grace: grace})
	f.addProject(1, "example/app")
	f.led.putOriginsFrom(60)
	f.led.putItem(originCheckUnit(71, 61, "Fix date parsing", 101, ledger.EventSubmitted))
	f.led.putEvents(71,
		ledger.EventRecord{ID: 710, Item: 71, Event: ledger.EventCreated, ChangesStatus: true, At: base},
		ledger.EventRecord{ID: 711, Item: 71, Event: ledger.EventSubmitted, ChangesStatus: true, At: base.Add(5 * time.Minute)},
		ledger.EventRecord{ID: 712, Item: 71, Event: ledger.EventWithdrawn, ChangesStatus: true, At: base.Add(6 * time.Minute)},
	)
	f.led.putOrigin(71, ledger.DefectOrigin{Item: 71, Unknown: "logs incomplete", At: base.Add(time.Minute)})
	f.ext.putFacts(1, originCheckFacts(base.Add(-time.Minute), originCheckIssue(61, "Bug", "Fix date parsing")))
	rules := checkEmptyRules(t)

	f.led.putItem(originCheckUnit(71, 61, "Fix date parsing", 101, ledger.EventWithdrawn))
	checkAt := base.Add(25 * time.Minute)
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: checkAt, Rules: rules}); err != nil {
		t.Fatalf("withdrawn check: %v", err)
	}
	if rows := originCheckOriginRows(loadCheckAnomalies(t, f.db)); len(rows) != 0 {
		t.Fatalf("origin rows while withdrawn = %+v, want none", rows)
	}

	f.led.putItem(originCheckUnit(71, 61, "Fix date parsing", 101, ledger.EventReopened))
	f.led.putEvents(71,
		ledger.EventRecord{ID: 710, Item: 71, Event: ledger.EventCreated, ChangesStatus: true, At: base},
		ledger.EventRecord{ID: 711, Item: 71, Event: ledger.EventSubmitted, ChangesStatus: true, At: base.Add(5 * time.Minute)},
		ledger.EventRecord{ID: 712, Item: 71, Event: ledger.EventWithdrawn, ChangesStatus: true, At: base.Add(6 * time.Minute)},
		ledger.EventRecord{ID: 713, Item: 71, Event: ledger.EventReopened, ChangesStatus: true, At: base.Add(26 * time.Minute)},
	)
	reopenedAt := base.Add(27 * time.Minute)
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: reopenedAt, Rules: rules}); err != nil {
		t.Fatalf("reopened check: %v", err)
	}
	if rows := originCheckOriginRows(loadCheckAnomalies(t, f.db)); len(rows) != 0 {
		t.Fatalf("origin rows after reopen without submission = %+v, want none", rows)
	}

	submittedAt := base.Add(28 * time.Minute)
	f.led.putItem(originCheckUnit(71, 61, "Fix date parsing", 101, ledger.EventSubmitted))
	f.led.putEvents(71,
		ledger.EventRecord{ID: 710, Item: 71, Event: ledger.EventCreated, ChangesStatus: true, At: base},
		ledger.EventRecord{ID: 711, Item: 71, Event: ledger.EventSubmitted, ChangesStatus: true, At: base.Add(5 * time.Minute)},
		ledger.EventRecord{ID: 712, Item: 71, Event: ledger.EventWithdrawn, ChangesStatus: true, At: base.Add(6 * time.Minute)},
		ledger.EventRecord{ID: 713, Item: 71, Event: ledger.EventReopened, ChangesStatus: true, At: base.Add(26 * time.Minute)},
		ledger.EventRecord{ID: 714, Item: 71, Event: ledger.EventSubmitted, ChangesStatus: true, At: submittedAt},
	)
	watchAt := base.Add(30 * time.Minute)
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: watchAt, Rules: rules}); err != nil {
		t.Fatalf("resubmitted check: %v", err)
	}
	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 1 || rows[0].Kind != KindOriginUnknown || !rows[0].Since.Equal(submittedAt) || rows[0].RaisedAt != nil {
		t.Fatalf("row after resubmission = %+v, want watching since %v", rows, submittedAt)
	}

	dueAt := submittedAt.Add(grace)
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: dueAt, Rules: rules}); err != nil {
		t.Fatalf("due check: %v", err)
	}
	rows = loadCheckAnomalies(t, f.db)
	if len(rows) != 1 || rows[0].RaisedAt == nil || !rows[0].RaisedAt.Equal(dueAt) {
		t.Fatalf("row at due = %+v, want raised at %v", rows, dueAt)
	}

	f.led.putItem(originCheckUnit(71, 61, "Fix date parsing", 101, ledger.EventWithdrawn))
	f.led.putEvents(71,
		ledger.EventRecord{ID: 710, Item: 71, Event: ledger.EventCreated, ChangesStatus: true, At: base},
		ledger.EventRecord{ID: 711, Item: 71, Event: ledger.EventSubmitted, ChangesStatus: true, At: base.Add(5 * time.Minute)},
		ledger.EventRecord{ID: 712, Item: 71, Event: ledger.EventWithdrawn, ChangesStatus: true, At: base.Add(6 * time.Minute)},
		ledger.EventRecord{ID: 713, Item: 71, Event: ledger.EventReopened, ChangesStatus: true, At: base.Add(26 * time.Minute)},
		ledger.EventRecord{ID: 714, Item: 71, Event: ledger.EventSubmitted, ChangesStatus: true, At: submittedAt},
		ledger.EventRecord{ID: 715, Item: 71, Event: ledger.EventWithdrawn, ChangesStatus: true, At: dueAt.Add(time.Minute)},
	)
	clearedAt := dueAt.Add(2 * time.Minute)
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: clearedAt, Rules: rules}); err != nil {
		t.Fatalf("withdrawn after raise check: %v", err)
	}
	rows = loadCheckAnomalies(t, f.db)
	if len(rows) != 1 || rows[0].ClearedAt == nil || !rows[0].ClearedAt.Equal(clearedAt) {
		t.Errorf("row after withdrawal = %+v, want cleared at %v", rows, clearedAt)
	}
}

// TestOriginScenarioUnknownReasonChange checks a dismissed origin-unknown
// re-enters observation when the unknown reason changes and raises at the
// grace deadline measured from the latest submission.
func TestOriginScenarioUnknownReasonChange(t *testing.T) {
	t.Parallel()

	base := checkBase
	grace := 20 * time.Minute
	f := originCheckNewDismissFixture(t, base, grace)
	f.led.putOriginsFrom(60)
	f.led.putItem(originCheckUnit(71, 61, "Fix date parsing", 101, ledger.EventSubmitted))
	firstSubmitted := base.Add(10 * time.Minute)
	firstEvents := []ledger.EventRecord{
		{ID: 710, Item: 71, Event: ledger.EventCreated, ChangesStatus: true, At: base},
		{ID: 711, Item: 71, Event: ledger.EventSubmitted, ChangesStatus: true, At: firstSubmitted},
	}
	f.led.putEvents(71, firstEvents...)
	f.led.putOrigin(71, ledger.DefectOrigin{Item: 71, Unknown: "logs incomplete", At: base.Add(time.Minute)})
	f.ext.putFacts(1, originCheckFacts(base.Add(-time.Minute), originCheckIssue(61, "Bug", "Fix date parsing")))
	rules := checkEmptyRules(t)

	raiseAt := firstSubmitted.Add(grace)
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: raiseAt, Rules: rules}); err != nil {
		t.Fatalf("raise check: %v", err)
	}
	first := originCheckMustRow(t, loadCheckAnomalies(t, f.db), KindOriginUnknown, "item/71")
	if first.RaisedAt == nil || !first.RaisedAt.Equal(raiseAt) {
		t.Fatalf("first row = %+v, want raised at %v", first, raiseAt)
	}

	dismissedAt := raiseAt.Add(time.Minute)
	if _, _, err := runDismissTest(t, f.db, f.svc, 9, []AnomalyID{first.ID}, "accepted", dismissedAt); err != nil {
		t.Fatalf("dismiss: %v", err)
	}
	unchangedAt := dismissedAt.Add(30 * time.Second)
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: unchangedAt, Rules: rules}); err != nil {
		t.Fatalf("unchanged check: %v", err)
	}
	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 1 || rows[0].ID != first.ID || rows[0].ClearedAt != nil || rows[0].DismissedAt == nil {
		t.Fatalf("row after unchanged check = %+v, want dismissed row %d kept", rows, first.ID)
	}
	if notices := loadStandInNotices(t, f.db); len(notices) != 1 {
		t.Errorf("notices after unchanged check = %d, want 1", len(notices))
	}

	reopenAt := base.Add(32 * time.Minute)
	secondSubmitted := base.Add(33 * time.Minute)
	events := append(append([]ledger.EventRecord(nil), firstEvents...),
		ledger.EventRecord{ID: 712, Item: 71, Event: ledger.EventReopened, ChangesStatus: true, At: reopenAt},
		ledger.EventRecord{ID: 713, Item: 71, Event: ledger.EventSubmitted, ChangesStatus: true, At: secondSubmitted},
	)
	f.led.putEvents(71, events...)
	f.led.putOrigin(71, ledger.DefectOrigin{Item: 71, Unknown: "history missing", At: base.Add(2 * time.Minute)})
	reasonChangedAt := base.Add(40 * time.Minute)
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: reasonChangedAt, Rules: rules}); err != nil {
		t.Fatalf("reason change check: %v", err)
	}
	rows = loadCheckAnomalies(t, f.db)
	if len(rows) != 2 {
		t.Fatalf("rows after reason change = %d, want old cleared and new watching: %+v", len(rows), rows)
	}
	oldRow, ok := originCheckFindRow(rows, KindOriginUnknown, "item/71")
	if !ok {
		t.Fatalf("old row missing after reason change: %+v", rows)
	}
	if oldRow.ID != first.ID || oldRow.ClearedAt == nil || !oldRow.ClearedAt.Equal(reasonChangedAt) {
		t.Errorf("old row = %+v, want cleared at %v", oldRow, reasonChangedAt)
	}
	var watching anomalyRow
	foundNew := false
	for _, row := range rows {
		if row.ID != first.ID {
			watching = row
			foundNew = true
		}
	}
	if !foundNew {
		t.Fatalf("no new row after reason change in %+v", rows)
	}
	if watching.RaisedAt != nil || !watching.Since.Equal(secondSubmitted) || watching.NotifiedAt != nil {
		t.Errorf("new watching row = %+v, want watching since %v", watching, secondSubmitted)
	}
	if got := originCheckStoredBasis(t, watching); got != "unknown:history missing" {
		t.Errorf("new row basis = %q, want unknown:history missing", got)
	}
	if !strings.Contains(watching.Text, "history missing") {
		t.Errorf("new row text = %q, want new reason", watching.Text)
	}
	if got := len(loadStandInNotices(t, f.db)); got != 1 {
		t.Errorf("notices while watching new reason = %d, want 1", got)
	}

	dueAt := secondSubmitted.Add(grace)
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: dueAt, Rules: rules}); err != nil {
		t.Fatalf("second due check: %v", err)
	}
	rows = loadCheckAnomalies(t, f.db)
	if len(rows) != 2 {
		t.Fatalf("rows at second due = %d, want 2: %+v", len(rows), rows)
	}
	for _, row := range rows {
		if row.ID == first.ID {
			if row.ClearedAt == nil || !row.ClearedAt.Equal(reasonChangedAt) {
				t.Errorf("old row changed at second due: %+v", row)
			}
			continue
		}
		if row.RaisedAt == nil || !row.RaisedAt.Equal(dueAt) || row.NotifiedAt == nil || !row.NotifiedAt.Equal(dueAt) {
			t.Errorf("new row at second due = %+v, want raised and notified at %v", row, dueAt)
		}
	}
	notices := loadStandInNotices(t, f.db)
	if len(notices) != 2 {
		t.Fatalf("notices at second due = %d, want 2: %+v", len(notices), notices)
	}
	if notice, ok := originCheckNoticeForID(t, notices, watching.ID); !ok || notice.ItemID != 71 {
		t.Errorf("new reason notice = %+v (found=%v), want item 71", notice, ok)
	}
}

// TestOriginGraceFirstObservationAfterOutage checks an origin-unknown unit
// first observed after a GitHub outage starts its grace at the outage recovery
// time, not at the original submission.
func TestOriginGraceFirstObservationAfterOutage(t *testing.T) {
	t.Parallel()

	t0 := checkBase
	grace := 10 * time.Minute
	f := newCheckFixture(t, t0, Options{Interval: time.Minute, Grace: grace})
	f.addProject(1, "example/app")
	f.led.putOriginsFrom(60)
	f.led.putItem(originCheckUnit(71, 61, "Fix date parsing", 101, ledger.EventSubmitted))
	originCheckHelperUnits(f, t0)
	created := t0.Add(-20 * time.Minute)
	f.led.putEvents(71,
		ledger.EventRecord{ID: 710, Item: 71, Event: ledger.EventCreated, ChangesStatus: true, At: created},
		ledger.EventRecord{ID: 711, Item: 71, Event: ledger.EventSubmitted, ChangesStatus: true, At: t0},
	)
	f.led.putOrigin(71, ledger.DefectOrigin{Item: 71, Unknown: "logs incomplete", At: created.Add(time.Minute)})
	f.ext.putOutages(1, external.Outage{Source: external.SourceGitHub, From: t0.Add(6 * time.Minute), To: t0.Add(12 * time.Minute), Detail: "github unavailable"})
	f.ext.putFacts(1, originCheckFacts(t0.Add(-time.Minute), originCheckIssue(61, "Bug", "Fix date parsing")))
	rules := checkEmptyRules(t)

	frozenAt := t0.Add(10 * time.Minute)
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: frozenAt, Rules: rules}); err != nil {
		t.Fatalf("frozen check: %v", err)
	}
	if rows := loadCheckAnomalies(t, f.db); len(rows) != 0 {
		t.Fatalf("rows during outage = %+v, want none", rows)
	}

	f.ext.putFacts(1, originCheckFacts(t0.Add(15*time.Minute), originCheckIssue(61, "Bug", "Fix date parsing")))
	recoveredAt := t0.Add(16 * time.Minute)
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: recoveredAt, Rules: rules}); err != nil {
		t.Fatalf("first recovered check: %v", err)
	}
	rows := loadCheckAnomalies(t, f.db)
	row := originCheckMustRow(t, rows, KindOriginUnknown, "item/71")
	if row.RaisedAt != nil || row.NotifiedAt != nil || !row.Since.Equal(t0) {
		t.Fatalf("row after recovery = %+v, want watching since %v", row, t0)
	}
	if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
		t.Fatalf("notices after recovery = %+v, want none", notices)
	}
	if !originCheckOutageSince(f.ext.outageCalls, 1, t0) {
		t.Errorf("outage calls = %+v, want a lookup from %v", f.ext.outageCalls, t0)
	}

	beforeDue := t0.Add(21 * time.Minute)
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: beforeDue, Rules: rules}); err != nil {
		t.Fatalf("before recovered grace check: %v", err)
	}
	rows = loadCheckAnomalies(t, f.db)
	if len(rows) != 1 || rows[0].ID != row.ID || rows[0].RaisedAt != nil {
		t.Fatalf("row before recovered grace = %+v, want still watching", rows)
	}

	dueAt := t0.Add(22 * time.Minute)
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: dueAt, Rules: rules}); err != nil {
		t.Fatalf("recovered due check: %v", err)
	}
	rows = loadCheckAnomalies(t, f.db)
	if len(rows) != 1 || rows[0].ID != row.ID || rows[0].RaisedAt == nil || !rows[0].RaisedAt.Equal(dueAt) ||
		rows[0].NotifiedAt == nil || !rows[0].NotifiedAt.Equal(dueAt) {
		t.Fatalf("row at recovered grace = %+v, want raised and notified at %v", rows, dueAt)
	}
	notices := loadStandInNotices(t, f.db)
	if len(notices) != 1 || notices[0].ItemID != 71 {
		t.Fatalf("notices at recovered grace = %+v, want one for item 71", notices)
	}
}

// TestOriginGraceLaterWatchingRowOutage checks an outage ending before an
// existing watching row's since still resets the grace of a new origin-unknown
// candidate whose grace started earlier.
func TestOriginGraceLaterWatchingRowOutage(t *testing.T) {
	t.Parallel()

	t0 := checkBase
	grace := 10 * time.Minute
	f := newCheckFixture(t, t0, Options{Interval: time.Minute, Grace: grace})
	f.addProject(1, "example/app")
	f.led.putOriginsFrom(60)
	f.led.putItem(originCheckUnit(71, 61, "Fix date parsing", 101, ledger.EventSubmitted))
	f.led.putItem(originCheckUnit(72, 62, "Fix import encoding", 101, ledger.EventCreated))
	originCheckHelperUnits(f, t0)
	created := t0.Add(-20 * time.Minute)
	f.led.putEvents(71,
		ledger.EventRecord{ID: 710, Item: 71, Event: ledger.EventCreated, ChangesStatus: true, At: created},
		ledger.EventRecord{ID: 711, Item: 71, Event: ledger.EventSubmitted, ChangesStatus: true, At: t0},
	)
	f.led.putOrigin(71, ledger.DefectOrigin{Item: 71, Unknown: "logs incomplete", At: created.Add(time.Minute)})
	existingSince := t0.Add(14 * time.Minute)
	existing := listTestRow(t, KindOriginUnrecorded, "item/72", existingSince)
	existing.ItemID = itemIDPointer(72)
	existing = listTestInsert(t, f.db, existing)
	f.ext.putOutages(1, external.Outage{Source: external.SourceGitHub, From: t0.Add(6 * time.Minute), To: t0.Add(12 * time.Minute), Detail: "github unavailable"})
	f.ext.putFacts(1, originCheckFacts(t0.Add(15*time.Minute),
		originCheckIssue(61, "Bug", "Fix date parsing"),
		originCheckIssue(62, "Bug", "Fix import encoding"),
	))
	rules := checkEmptyRules(t)

	recoveredAt := t0.Add(16 * time.Minute)
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: recoveredAt, Rules: rules}); err != nil {
		t.Fatalf("first recovered check: %v", err)
	}
	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 2 {
		t.Fatalf("rows after recovery = %d, want existing and new watching rows: %+v", len(rows), rows)
	}
	first := originCheckMustRow(t, rows, KindOriginUnknown, "item/71")
	if first.RaisedAt != nil || first.NotifiedAt != nil || !first.Since.Equal(t0) {
		t.Fatalf("origin-unknown row = %+v, want watching since %v", first, t0)
	}
	kept := originCheckMustRow(t, rows, KindOriginUnrecorded, "item/72")
	if kept.ID != existing.ID || kept.RaisedAt != nil || !kept.Since.Equal(existingSince) {
		t.Errorf("existing row = %+v, want row %d watching since %v", kept, existing.ID, existingSince)
	}
	if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
		t.Fatalf("notices after recovery = %+v, want none", notices)
	}
	if !originCheckOutageSince(f.ext.outageCalls, 1, t0) {
		t.Errorf("outage calls = %+v, want a lookup from candidate grace start %v", f.ext.outageCalls, t0)
	}

	dueAt := t0.Add(22 * time.Minute)
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: dueAt, Rules: rules}); err != nil {
		t.Fatalf("recovered due check: %v", err)
	}
	rows = loadCheckAnomalies(t, f.db)
	raised := originCheckMustRow(t, rows, KindOriginUnknown, "item/71")
	if raised.ID != first.ID || raised.RaisedAt == nil || !raised.RaisedAt.Equal(dueAt) ||
		raised.NotifiedAt == nil || !raised.NotifiedAt.Equal(dueAt) {
		t.Fatalf("origin-unknown row at recovered grace = %+v, want raised and notified at %v", raised, dueAt)
	}
	kept = originCheckMustRow(t, rows, KindOriginUnrecorded, "item/72")
	if kept.ID != existing.ID || kept.RaisedAt != nil {
		t.Errorf("existing row at recovered grace = %+v, want still watching", kept)
	}
	notices := loadStandInNotices(t, f.db)
	if len(notices) != 1 || notices[0].ItemID != 71 {
		t.Fatalf("notices at recovered grace = %+v, want one for item 71", notices)
	}
}

// TestOriginFreezeRecoveryAndRules checks unreadable GitHub freezes the origin
// kinds, recovery restarts their grace, and invalid rules do not freeze them.
func TestOriginFreezeRecoveryAndRules(t *testing.T) {
	t.Parallel()

	t.Run("outage freezes and recovery restarts grace", func(t *testing.T) {
		t.Parallel()
		t0 := checkBase
		grace := 10 * time.Minute
		f := newCheckFixture(t, t0, Options{Interval: time.Minute, Grace: grace})
		f.addProject(1, "example/app")
		f.led.putOriginsFrom(70)
		f.led.putItem(originCheckUnit(72, 62, "Fix import encoding", 101, ledger.EventCreated))
		originCheckHelperUnits(f, t0)
		f.ext.putFacts(1, originCheckFacts(t0.Add(-time.Minute), originCheckIssue(62, "Bug", "Fix import encoding")))
		rules := checkEmptyRules(t)

		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: t0, Rules: rules}); err != nil {
			t.Fatalf("watch check: %v", err)
		}
		first := originCheckMustRow(t, loadCheckAnomalies(t, f.db), KindOriginUnrecorded, "item/72")
		if first.RaisedAt != nil || !first.Since.Equal(t0) {
			t.Fatalf("watching row = %+v, want since %v", first, t0)
		}

		f.ext.putOutages(1, external.Outage{Source: external.SourceGitHub, From: t0.Add(6 * time.Minute), To: t0.Add(12 * time.Minute), Detail: "github unavailable"})
		frozenAt := t0.Add(10 * time.Minute)
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: frozenAt, Rules: rules}); err != nil {
			t.Fatalf("frozen check: %v", err)
		}
		rows := loadCheckAnomalies(t, f.db)
		if len(rows) != 1 || rows[0].ID != first.ID || rows[0].RaisedAt != nil || !rows[0].Since.Equal(t0) {
			t.Fatalf("row while frozen = %+v, want watching row unchanged", rows)
		}
		if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
			t.Fatalf("notices while frozen = %+v, want none", notices)
		}

		f.ext.putFacts(1, originCheckFacts(frozenAt.Add(5*time.Minute), originCheckIssue(62, "Bug", "Fix import encoding")))
		recoveredAt := t0.Add(16 * time.Minute)
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: recoveredAt, Rules: rules}); err != nil {
			t.Fatalf("recovered check: %v", err)
		}
		rows = loadCheckAnomalies(t, f.db)
		if len(rows) != 1 || rows[0].ID != first.ID || rows[0].RaisedAt != nil {
			t.Fatalf("row after recovery = %+v, want still watching from recovered outage end", rows)
		}
		beforeNewGrace := t0.Add(21 * time.Minute)
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: beforeNewGrace, Rules: rules}); err != nil {
			t.Fatalf("before new grace check: %v", err)
		}
		rows = loadCheckAnomalies(t, f.db)
		if len(rows) != 1 || rows[0].RaisedAt != nil {
			t.Fatalf("row before new grace = %+v, want watching", rows)
		}

		raisedAt := t0.Add(22 * time.Minute)
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: raisedAt, Rules: rules}); err != nil {
			t.Fatalf("due check: %v", err)
		}
		rows = loadCheckAnomalies(t, f.db)
		if len(rows) != 1 || rows[0].RaisedAt == nil || !rows[0].RaisedAt.Equal(raisedAt) || rows[0].NotifiedAt == nil || !rows[0].NotifiedAt.Equal(raisedAt) {
			t.Fatalf("row at due = %+v, want raised and notified at %v", rows, raisedAt)
		}
		if notices := loadStandInNotices(t, f.db); len(notices) != 1 {
			t.Fatalf("notices at due = %d, want 1", len(notices))
		}

		f.led.putOrigin(72, ledger.DefectOrigin{Item: 72, Items: []ledger.ItemID{18}, At: raisedAt})
		f.ext.putOutages(1, external.Outage{Source: external.SourceGitHub, From: t0.Add(23 * time.Minute), To: t0.Add(30 * time.Minute), Detail: "github unavailable"})
		frozenRaisedAt := t0.Add(24 * time.Minute)
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: frozenRaisedAt, Rules: rules}); err != nil {
			t.Fatalf("second frozen check: %v", err)
		}
		rows = loadCheckAnomalies(t, f.db)
		if len(rows) != 1 || rows[0].RaisedAt == nil || rows[0].ClearedAt != nil || rows[0].NotifiedAt == nil {
			t.Fatalf("raised row while frozen = %+v, want unchanged live raised row", rows)
		}

		f.ext.putOutages(1, external.Outage{Source: external.SourceGitHub, From: t0.Add(23 * time.Minute), To: t0.Add(24 * time.Minute), Detail: "github unavailable"})
		f.ext.putFacts(1, originCheckFacts(t0.Add(25*time.Minute), originCheckIssue(62, "Bug", "Fix import encoding")))
		clearedAt := t0.Add(25 * time.Minute)
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: clearedAt, Rules: rules}); err != nil {
			t.Fatalf("clearing check: %v", err)
		}
		rows = loadCheckAnomalies(t, f.db)
		if len(rows) != 1 || rows[0].ClearedAt == nil || !rows[0].ClearedAt.Equal(clearedAt) {
			t.Errorf("row after recovery clear = %+v, want cleared at %v", rows, clearedAt)
		}
	})

	t.Run("missing github read starts grace on recovery", func(t *testing.T) {
		t.Parallel()
		t0 := checkBase
		grace := 10 * time.Minute
		f := newCheckFixture(t, t0, Options{Interval: time.Minute, Grace: grace})
		f.addProject(1, "example/app")
		f.led.putOriginsFrom(70)
		f.led.putItem(originCheckUnit(72, 62, "Fix import encoding", 101, ledger.EventCreated))
		f.ext.putFacts(1, external.Facts{
			Issues: []external.Issue{originCheckIssue(62, "Bug", "Fix import encoding")},
			ReadAt: map[external.Source]time.Time{
				external.SourceRemote: t0.Add(-time.Minute),
				external.SourceClone:  t0.Add(-time.Minute),
			},
		})
		rules := checkEmptyRules(t)
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: t0, Rules: rules}); err != nil {
			t.Fatalf("unreadable check: %v", err)
		}
		if rows := loadCheckAnomalies(t, f.db); len(rows) != 0 {
			t.Fatalf("rows without github read = %+v, want none", rows)
		}
		if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
			t.Fatalf("notices without github read = %+v, want none", notices)
		}

		recoveredAt := t0.Add(5 * time.Minute)
		f.ext.putFacts(1, originCheckFacts(recoveredAt.Add(-time.Minute), originCheckIssue(62, "Bug", "Fix import encoding")))
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: recoveredAt, Rules: rules}); err != nil {
			t.Fatalf("recovery check: %v", err)
		}
		rows := loadCheckAnomalies(t, f.db)
		if len(rows) != 1 || rows[0].RaisedAt != nil || !rows[0].Since.Equal(recoveredAt) {
			t.Fatalf("watching row after recovery = %+v, want since %v", rows, recoveredAt)
		}
		dueAt := recoveredAt.Add(grace)
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: dueAt, Rules: rules}); err != nil {
			t.Fatalf("due check: %v", err)
		}
		rows = loadCheckAnomalies(t, f.db)
		if len(rows) != 1 || rows[0].RaisedAt == nil || !rows[0].RaisedAt.Equal(dueAt) {
			t.Errorf("row at recovered grace = %+v, want raised at %v", rows, dueAt)
		}
	})

	t.Run("invalid rules do not freeze origin kinds", func(t *testing.T) {
		t.Parallel()
		now := checkBase
		f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 20 * time.Minute})
		f.addProject(1, "example/app")
		f.led.putOwners(1, 101)
		f.led.putOriginsFrom(60)
		f.led.putItem(originCheckUnit(75, 65, "Fix export rounding", 101, ledger.EventSubmitted))
		f.led.putItem(originCheckUnit(72, 62, "Fix import encoding", 101, ledger.EventCreated))
		f.led.putItem(originCheckUnit(73, 63, "Fix date parsing", 101, ledger.EventSubmitted))
		originCheckHelperUnits(f, now)
		f.led.putEvents(73,
			ledger.EventRecord{ID: 730, Item: 73, Event: ledger.EventCreated, ChangesStatus: true, At: now.Add(-time.Hour)},
			ledger.EventRecord{ID: 731, Item: 73, Event: ledger.EventSubmitted, ChangesStatus: true, At: now.Add(-30 * time.Minute)},
		)
		f.led.putOrigin(75, ledger.DefectOrigin{Item: 75, Items: []ledger.ItemID{18}, At: now.Add(-20 * time.Minute)})
		f.led.putTraces(75, ledger.OriginTrace{
			Event: 501, Item: 75, Current: true, State: ledger.TraceReady, TracedAt: now.Add(-10 * time.Minute),
			Lines: []ledger.TraceLine{{Fix: "1d0abcd1234", Commit: "77e1234567", Unit: 12, Lines: 6}},
		})
		f.led.putOrigin(73, ledger.DefectOrigin{Item: 73, Unknown: "logs incomplete", At: now.Add(-50 * time.Minute)})
		f.ext.putFacts(1, originCheckFacts(now.Add(-time.Minute),
			originCheckIssue(65, "Bug", "Fix export rounding"),
			originCheckIssue(62, "Bug", "Fix import encoding"),
			originCheckIssue(63, "Bug", "Fix date parsing"),
		))

		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: nil, RulesProblem: "rules file is invalid"}); err != nil {
			t.Fatalf("check with invalid rules: %v", err)
		}
		rows := loadCheckAnomalies(t, f.db)
		conflict := originCheckMustRow(t, rows, KindOriginConflict, "item/75")
		if conflict.RaisedAt == nil || conflict.NotifiedAt == nil {
			t.Errorf("conflict row with invalid rules = %+v, want raised and notified", conflict)
		}
		unrecorded := originCheckMustRow(t, rows, KindOriginUnrecorded, "item/72")
		if unrecorded.RaisedAt != nil || unrecorded.NotifiedAt != nil {
			t.Errorf("unrecorded row with invalid rules = %+v, want watching", unrecorded)
		}
		unknown := originCheckMustRow(t, rows, KindOriginUnknown, "item/73")
		if unknown.RaisedAt == nil || unknown.NotifiedAt == nil {
			t.Errorf("unknown row with invalid rules = %+v, want raised and notified", unknown)
		}
		notices := loadStandInNotices(t, f.db)
		notice, ok := originCheckNoticeForID(t, notices, conflict.ID)
		if !ok || notice.ItemID != 75 || !slices.Equal(noticeRowRecipients(t, notice), []session.SessionID{101}) {
			t.Errorf("conflict notice = %+v (found=%v), want item 75 to owner 101", notice, ok)
		}
	})
}

// TestOriginScenarioNotificationGrouping checks origin anomalies merge notices
// by project, kind and recipients, split by recipient, and notify late owners.
func TestOriginScenarioNotificationGrouping(t *testing.T) {
	t.Parallel()

	t0 := checkBase
	grace := 20 * time.Minute
	f := newCheckFixture(t, t0, Options{Interval: time.Minute, Grace: grace})
	f.addProject(1, "example/app")
	f.led.putOriginsFrom(70)
	f.led.putItem(originCheckUnit(71, 61, "Fix date parsing", 101, ledger.EventCreated))
	f.led.putItem(originCheckUnit(72, 62, "Fix import encoding", 101, ledger.EventCreated))
	f.led.putItem(originCheckUnit(73, 63, "Fix export rounding", 102, ledger.EventCreated))
	f.led.putItem(originCheckUnit(74, 64, "Fix report ordering", 0, ledger.EventCreated))
	f.ext.putFacts(1, originCheckFacts(t0.Add(-time.Minute),
		originCheckIssue(61, "Bug", "Fix date parsing"),
		originCheckIssue(62, "Bug", "Fix import encoding"),
		originCheckIssue(63, "Bug", "Fix export rounding"),
		originCheckIssue(64, "Bug", "Fix report ordering"),
	))
	rules := checkEmptyRules(t)
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: t0, Rules: rules}); err != nil {
		t.Fatalf("watch check: %v", err)
	}
	due := t0.Add(grace)
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: due, Rules: rules}); err != nil {
		t.Fatalf("due check: %v", err)
	}
	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 4 {
		t.Fatalf("rows = %d, want 4: %+v", len(rows), rows)
	}
	rowByItem := make(map[ledger.ItemID]anomalyRow, len(rows))
	byID := originCheckRowMap(rows)
	for _, row := range rows {
		rowByItem[row.itemID()] = row
	}
	notices := loadStandInNotices(t, f.db)
	if len(notices) != 2 {
		t.Fatalf("notices = %d, want 2 mixed recipients and skipped empty: %+v", len(notices), notices)
	}
	byRecipients := make(map[string]standInNoticeRow, len(notices))
	for _, notice := range notices {
		byRecipients[fmt.Sprint(noticeRowRecipients(t, notice))] = notice
	}
	owner101, ok := byRecipients["[101]"]
	if !ok {
		t.Fatalf("no notice for [101] in %+v", notices)
	}
	if owner101.ItemID != 0 {
		t.Errorf("merged notice item = %d, want 0 for different items", owner101.ItemID)
	}
	originCheckNoticeLines(t, owner101, byID, []int64{int64(rowByItem[71].ID), int64(rowByItem[72].ID)})
	owner102, ok := byRecipients["[102]"]
	if !ok {
		t.Fatalf("no notice for [102] in %+v", notices)
	}
	if owner102.ItemID != 73 {
		t.Errorf("notice for [102] item = %d, want 73", owner102.ItemID)
	}
	originCheckNoticeLines(t, owner102, byID, []int64{int64(rowByItem[73].ID)})
	if _, found := byRecipients["[]"]; found {
		t.Errorf("notice published for empty recipients")
	}

	for _, item := range []ledger.ItemID{71, 72} {
		row := rowByItem[item]
		if row.RaisedAt == nil || !row.RaisedAt.Equal(due) || row.NotifiedAt == nil || !row.NotifiedAt.Equal(due) ||
			!slices.Equal(originCheckRaisedTo(t, row), []session.SessionID{101}) {
			t.Errorf("row %d = %+v, want raised/notified at %v to [101]", item, row, due)
		}
	}
	row73 := rowByItem[73]
	if row73.RaisedAt == nil || !row73.RaisedAt.Equal(due) || row73.NotifiedAt == nil || !row73.NotifiedAt.Equal(due) ||
		!slices.Equal(originCheckRaisedTo(t, row73), []session.SessionID{102}) {
		t.Errorf("row 73 = %+v, want raised/notified at %v to [102]", row73, due)
	}
	row74 := rowByItem[74]
	if row74.RaisedAt == nil || !row74.RaisedAt.Equal(due) || row74.NotifiedAt != nil || row74.RaisedTo != nil {
		t.Errorf("row 74 = %+v, want raised at %v and unnotified with nil raised_to", row74, due)
	}

	current, err := f.svc.Current(f.db, []external.ProjectID{1}, nil)
	if err != nil || len(current) != 4 {
		t.Fatalf("Current = %d, %v; want 4", len(current), err)
	}
	for i, item := range []ledger.ItemID{71, 72, 73, 74} {
		if current[i].Item == nil || *current[i].Item != item {
			t.Errorf("Current[%d] item = %v, want %d", i, current[i].Item, item)
		}
	}

	f.led.putItem(originCheckUnit(74, 64, "Fix report ordering", 101, ledger.EventCreated))
	later := due.Add(time.Minute)
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: later, Rules: rules}); err != nil {
		t.Fatalf("late owner check: %v", err)
	}
	rows = loadCheckAnomalies(t, f.db)
	row74 = originCheckMustRow(t, rows, KindOriginUnrecorded, "item/74")
	if row74.ID != rowByItem[74].ID || row74.RaisedAt == nil || !row74.RaisedAt.Equal(due) ||
		row74.NotifiedAt == nil || !row74.NotifiedAt.Equal(later) ||
		!slices.Equal(originCheckRaisedTo(t, row74), []session.SessionID{101}) {
		t.Errorf("row 74 after owner set = %+v, want original raise %v notified %v to [101]", row74, due, later)
	}
	notices = loadStandInNotices(t, f.db)
	if len(notices) != 3 {
		t.Fatalf("notices after owner set = %d, want 3: %+v", len(notices), notices)
	}
	lateNotice, ok := originCheckNoticeForID(t, notices, row74.ID)
	if !ok || lateNotice.ItemID != 74 || !lateNotice.At.Equal(later) ||
		!slices.Equal(noticeRowRecipients(t, lateNotice), []session.SessionID{101}) {
		t.Errorf("late notice = %+v (found=%v), want item 74 at %v to [101]", lateNotice, ok, later)
	}
}

// TestOriginDismissSharedDecisionAndColumns checks dismissing a unit's origin
// anomalies shares a decision, stores dismissal columns, and updates conflict output.
func TestOriginDismissSharedDecisionAndColumns(t *testing.T) {
	t.Parallel()

	now := checkBase
	grace := 20 * time.Minute
	f := originCheckNewDismissFixture(t, now, grace)
	f.led.putOriginsFrom(60)
	f.led.putItem(originCheckUnit(71, 61, "Fix date parsing", 101, ledger.EventSubmitted))
	f.led.putItem(originCheckUnit(72, 62, "Fix import encoding", 101, ledger.EventSubmitted))
	originCheckHelperUnits(f, now)
	f.led.putItem(ledger.Item{ID: 19, Project: 1, Kind: ledger.KindUnit, Issue: 48, Title: "Shared helper", Status: ledger.EventCompleted, Ended: true, EndedAt: now.Add(-time.Hour)})
	f.led.putItem(ledger.Item{ID: 13, Project: 1, Kind: ledger.KindUnit, Issue: 42, Title: "Parser helper", Status: ledger.EventCompleted, Ended: true, EndedAt: now.Add(-time.Hour)})

	created := now.Add(-40 * time.Minute)
	submitted := now.Add(-30 * time.Minute)
	for _, id := range []ledger.ItemID{71, 72} {
		f.led.putEvents(id,
			ledger.EventRecord{ID: ledger.EventID(700 + id), Item: id, Event: ledger.EventCreated, ChangesStatus: true, At: created},
			ledger.EventRecord{ID: ledger.EventID(800 + id), Item: id, Event: ledger.EventSubmitted, ChangesStatus: true, At: submitted},
		)
	}
	origin71 := ledger.DefectOrigin{Item: 71, Items: []ledger.ItemID{18}, Unknown: "logs incomplete", At: created.Add(time.Minute)}
	trace71 := ledger.OriginTrace{
		Event: 501, Item: 71, Current: true, State: ledger.TraceReady, TracedAt: now.Add(-10 * time.Minute),
		Lines: []ledger.TraceLine{{Fix: "1d0abcd1234", Commit: "77e1234567", Unit: 12, Lines: 6}},
	}
	origin72 := ledger.DefectOrigin{Item: 72, Items: []ledger.ItemID{19}, Unknown: "history missing", At: created.Add(2 * time.Minute)}
	trace72 := ledger.OriginTrace{
		Event: 502, Item: 72, Current: true, State: ledger.TraceReady, TracedAt: now.Add(-9 * time.Minute),
		Lines: []ledger.TraceLine{{Fix: "aaaaaaa1234", Commit: "88f5678abc", Unit: 13, Lines: 4}},
	}
	f.led.putOrigin(71, origin71)
	f.led.putTraces(71, trace71)
	f.led.putOrigin(72, origin72)
	f.led.putTraces(72, trace72)
	f.ext.putFacts(1, originCheckFacts(now.Add(-time.Minute),
		originCheckIssue(61, "Bug", "Fix date parsing"),
		originCheckIssue(62, "Bug", "Fix import encoding"),
	))
	rules := checkEmptyRules(t)
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: rules}); err != nil {
		t.Fatalf("check: %v", err)
	}
	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 4 {
		t.Fatalf("rows = %d, want 4 conflict and unknown entries: %+v", len(rows), rows)
	}
	byID := originCheckRowMap(rows)
	conflict71 := originCheckMustRow(t, rows, KindOriginConflict, "item/71")
	conflict72 := originCheckMustRow(t, rows, KindOriginConflict, "item/72")
	unknown71 := originCheckMustRow(t, rows, KindOriginUnknown, "item/71")
	unknown72 := originCheckMustRow(t, rows, KindOriginUnknown, "item/72")
	if conflict71.ID >= conflict72.ID || conflict72.ID >= unknown71.ID || unknown71.ID >= unknown72.ID {
		t.Errorf("row IDs = conflict71 %d, conflict72 %d, unknown71 %d, unknown72 %d; want candidate order",
			conflict71.ID, conflict72.ID, unknown71.ID, unknown72.ID)
	}
	if !unknown71.Since.Equal(submitted) || !conflict71.Since.Equal(now) {
		t.Errorf("since conflict=%v unknown=%v, want %v and %v", conflict71.Since, unknown71.Since, now, submitted)
	}

	notices := loadStandInNotices(t, f.db)
	if len(notices) != 2 {
		t.Fatalf("notices = %d, want 2 by kind: %+v", len(notices), notices)
	}
	unknownNotice, ok := originCheckNoticeForID(t, notices, unknown71.ID)
	if !ok || unknownNotice.ItemID != 0 || !slices.Equal(noticeRowRecipients(t, unknownNotice), []session.SessionID{101}) {
		t.Fatalf("unknown notice = %+v (found=%v), want merged for [101]", unknownNotice, ok)
	}
	originCheckNoticeLines(t, unknownNotice, byID, []int64{int64(unknown71.ID), int64(unknown72.ID)})
	conflictNotice, ok := originCheckNoticeForID(t, notices, conflict71.ID)
	if !ok || conflictNotice.ItemID != 0 || !slices.Equal(noticeRowRecipients(t, conflictNotice), []session.SessionID{101}) {
		t.Fatalf("conflict notice = %+v (found=%v), want merged for [101]", conflictNotice, ok)
	}
	originCheckNoticeLines(t, conflictNotice, byID, []int64{int64(conflict71.ID), int64(conflict72.ID)})

	beforeDismiss, err := f.svc.OriginConflicts(f.db, []ledger.ItemID{71, 72})
	if err != nil || len(beforeDismiss) != 2 {
		t.Fatalf("OriginConflicts before dismiss = %+v, %v; want 2", beforeDismiss, err)
	}
	for item, wantID := range map[ledger.ItemID]AnomalyID{71: conflict71.ID, 72: conflict72.ID} {
		if got := beforeDismiss[item]; got.Anomaly != wantID || !got.DismissedAt.IsZero() || got.Reason != "" || got.DismissedBasis != "" {
			t.Errorf("OriginConflicts[%d] before dismiss = %+v, want live anomaly %d", item, got, wantID)
		}
	}

	ids := []AnomalyID{unknown72.ID, conflict71.ID, unknown71.ID, conflict72.ID}
	dismissedAt := now.Add(time.Minute)
	by := session.SessionID(9)
	reason := "accepted as is"
	dismissed, gone, err := runDismissTest(t, f.db, f.svc, by, ids, reason, dismissedAt)
	if err != nil {
		t.Fatalf("dismiss: %v", err)
	}
	if len(dismissed) != 4 || len(gone) != 0 {
		t.Errorf("dismissed=%v gone=%v, want four dismissed and none gone", dismissed, gone)
	}

	decisions := dismissTestDecisions(t, f.db)
	if len(decisions) != 2 {
		t.Fatalf("decisions = %d, want 2 grouped by item: %+v", len(decisions), decisions)
	}
	decisionByItem := make(map[ledger.ItemID]ledger.Decision, len(decisions))
	for _, decision := range decisions {
		if decision.Project != 1 || decision.Reason != reason || decision.Choice != "Do not handle" ||
			decision.By != by || !decision.At.Equal(dismissedAt) {
			t.Errorf("decision = %+v, want project 1 reason %q by %d at %v", decision, reason, by, dismissedAt)
		}
		decisionByItem[decision.Item] = decision
	}
	for item, group := range map[ledger.ItemID][]anomalyRow{
		71: {conflict71, unknown71},
		72: {conflict72, unknown72},
	} {
		decision, ok := decisionByItem[item]
		if !ok || decision.ID == 0 {
			t.Fatalf("no decision for item %d", item)
		}
		wantQuestion := fmt.Sprintf("anomaly %d: %s\nanomaly %d: %s", group[0].ID, group[0].Text, group[1].ID, group[1].Text)
		if decision.Question != wantQuestion {
			t.Errorf("decision for item %d question = %q, want %q", item, decision.Question, wantQuestion)
		}
	}
	if decisionByItem[71].ID == decisionByItem[72].ID {
		t.Errorf("items 71 and 72 share decision %d, want separate groups", decisionByItem[71].ID)
	}

	rows = loadCheckAnomalies(t, f.db)
	byID = originCheckRowMap(rows)
	for item, group := range map[ledger.ItemID][]anomalyRow{
		71: {conflict71, unknown71},
		72: {conflict72, unknown72},
	} {
		wantDecision := decisionByItem[item].ID
		for _, orig := range group {
			row := byID[orig.ID]
			if row.DismissedAt == nil || !row.DismissedAt.Equal(dismissedAt) {
				t.Errorf("row %s %s dismissed_at = %v, want %v", row.Kind, row.Key, row.DismissedAt, dismissedAt)
			}
			if row.DismissReason == nil || *row.DismissReason != reason {
				t.Errorf("row %s %s dismiss_reason = %v, want %q", row.Kind, row.Key, row.DismissReason, reason)
			}
			if row.DismissDecision == nil || *row.DismissDecision != wantDecision {
				t.Errorf("row %s %s dismiss_decision = %v, want %d", row.Kind, row.Key, row.DismissDecision, wantDecision)
			}
			if row.DismissedBasis == nil || *row.DismissedBasis != orig.Basis {
				t.Errorf("row %s %s dismissed_basis = %v, want %q", row.Kind, row.Key, row.DismissedBasis, orig.Basis)
			}
			if row.ClearedAt != nil || !slices.Equal(originCheckRaisedTo(t, row), []session.SessionID{101}) {
				t.Errorf("row %s %s after dismiss = %+v, want live with raised_to [101]", row.Kind, row.Key, row)
			}
		}
	}

	current, err := f.svc.Current(f.db, []external.ProjectID{1}, nil)
	if err != nil || len(current) != 0 {
		t.Errorf("Current after dismiss = %+v, %v; want empty", current, err)
	}
	conflicts, err := f.svc.OriginConflicts(f.db, []ledger.ItemID{72, 71, 71, 0, 99})
	if err != nil {
		t.Fatalf("OriginConflicts after dismiss: %v", err)
	}
	if len(conflicts) != 2 {
		t.Fatalf("OriginConflicts after dismiss = %d entries, want 2: %+v", len(conflicts), conflicts)
	}
	for item, want := range map[ledger.ItemID]struct {
		row   anomalyRow
		basis string
	}{
		71: {row: conflict71, basis: OriginBasis(origin71, trace71)},
		72: {row: conflict72, basis: OriginBasis(origin72, trace72)},
	} {
		got, ok := conflicts[item]
		if !ok || got.Anomaly != want.row.ID || !got.DismissedAt.Equal(dismissedAt) ||
			got.Reason != reason || got.DismissedBasis != want.basis {
			t.Errorf("OriginConflicts[%d] after dismiss = %+v (ok=%v), want anomaly %d reason %q basis %q",
				item, got, ok, want.row.ID, reason, want.basis)
		}
	}

	again := now.Add(2 * time.Minute)
	if err = f.svc.check(t.Context(), checkRequest{Project: 1, Now: again, Rules: rules}); err != nil {
		t.Fatalf("unchanged check after dismiss: %v", err)
	}
	if reached := loadCheckAnomalies(t, f.db); len(reached) != 4 {
		t.Errorf("rows after unchanged check = %d, want 4", len(reached))
	}
	for _, row := range loadCheckAnomalies(t, f.db) {
		if row.ClearedAt != nil || row.DismissedAt == nil {
			t.Errorf("row %s %s changed after unchanged check: %+v", row.Kind, row.Key, row)
		}
	}
	if got := len(loadStandInNotices(t, f.db)); got != 2 {
		t.Errorf("notices after unchanged check = %d, want 2", got)
	}
	still, err := f.svc.OriginConflicts(f.db, []ledger.ItemID{71, 72})
	if err != nil || len(still) != 2 || still[71].Anomaly != conflict71.ID || still[72].Anomaly != conflict72.ID {
		t.Errorf("OriginConflicts after unchanged check = %+v, %v; want original conflicts", still, err)
	}
}

// TestOriginClearDismissedWhenGone checks dismissed origin anomalies clear when
// their conditions disappear and a later conflict becomes a new row.
func TestOriginClearDismissedWhenGone(t *testing.T) {
	t.Parallel()

	now := checkBase
	grace := 10 * time.Minute
	f := originCheckNewDismissFixture(t, now, grace)
	f.led.putOriginsFrom(60)
	f.led.putItem(originCheckUnit(71, 61, "Fix date parsing", 101, ledger.EventSubmitted))
	f.led.putItem(originCheckUnit(72, 62, "Fix import encoding", 101, ledger.EventCreated))
	f.led.putItem(originCheckUnit(73, 63, "Fix export rounding", 101, ledger.EventSubmitted))
	originCheckHelperUnits(f, now)
	created := now.Add(-30 * time.Minute)
	submitted := now.Add(-20 * time.Minute)
	f.led.putEvents(73,
		ledger.EventRecord{ID: 730, Item: 73, Event: ledger.EventCreated, ChangesStatus: true, At: created},
		ledger.EventRecord{ID: 731, Item: 73, Event: ledger.EventSubmitted, ChangesStatus: true, At: submitted},
	)
	origin71 := ledger.DefectOrigin{Item: 71, Items: []ledger.ItemID{18}, At: created.Add(time.Minute)}
	f.led.putOrigin(71, origin71)
	f.led.putTraces(71, ledger.OriginTrace{
		Event: 501, Item: 71, Current: true, State: ledger.TraceReady, TracedAt: now.Add(-10 * time.Minute),
		Lines: []ledger.TraceLine{{Fix: "1d0abcd1234", Commit: "77e1234567", Unit: 12, Lines: 6}},
	})
	f.led.putOrigin(73, ledger.DefectOrigin{Item: 73, Unknown: "logs incomplete", At: created.Add(2 * time.Minute)})
	f.ext.putFacts(1, originCheckFacts(now.Add(-time.Minute),
		originCheckIssue(61, "Bug", "Fix date parsing"),
		originCheckIssue(62, "Bug", "Fix import encoding"),
		originCheckIssue(63, "Bug", "Fix export rounding"),
	))
	rules := checkEmptyRules(t)

	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: rules}); err != nil {
		t.Fatalf("first check: %v", err)
	}
	due := now.Add(grace)
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: due, Rules: rules}); err != nil {
		t.Fatalf("due check: %v", err)
	}
	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3: %+v", len(rows), rows)
	}
	conflict := originCheckMustRow(t, rows, KindOriginConflict, "item/71")
	unrecorded := originCheckMustRow(t, rows, KindOriginUnrecorded, "item/72")
	unknown := originCheckMustRow(t, rows, KindOriginUnknown, "item/73")

	dismissedAt := due.Add(time.Minute)
	if _, _, err := runDismissTest(t, f.db, f.svc, 9, []AnomalyID{conflict.ID, unrecorded.ID, unknown.ID}, "known", dismissedAt); err != nil {
		t.Fatalf("dismiss: %v", err)
	}
	conflicts, err := f.svc.OriginConflicts(f.db, []ledger.ItemID{71})
	if err != nil || conflicts[71].Anomaly != conflict.ID || conflicts[71].Reason != "known" {
		t.Fatalf("OriginConflicts after dismiss = %+v, %v; want dismissed %d", conflicts, err, conflict.ID)
	}

	f.led.putOrigin(71, ledger.DefectOrigin{Item: 71, Items: []ledger.ItemID{12}, At: due})
	f.led.putOrigin(72, ledger.DefectOrigin{Item: 72, Items: []ledger.ItemID{18}, At: due})
	f.led.putOrigin(73, ledger.DefectOrigin{Item: 73, Items: []ledger.ItemID{12}, At: due})
	goneAt := dismissedAt.Add(time.Minute)
	if err = f.svc.check(t.Context(), checkRequest{Project: 1, Now: goneAt, Rules: rules}); err != nil {
		t.Fatalf("clearing check: %v", err)
	}
	rows = loadCheckAnomalies(t, f.db)
	if len(rows) != 3 {
		t.Fatalf("rows after conditions gone = %d, want 3 cleared rows: %+v", len(rows), rows)
	}
	for _, tc := range []struct {
		kind Kind
		key  string
		id   AnomalyID
	}{
		{kind: KindOriginConflict, key: "item/71", id: conflict.ID},
		{kind: KindOriginUnrecorded, key: "item/72", id: unrecorded.ID},
		{kind: KindOriginUnknown, key: "item/73", id: unknown.ID},
	} {
		row := originCheckMustRow(t, rows, tc.kind, tc.key)
		if row.ID != tc.id || row.ClearedAt == nil || !row.ClearedAt.Equal(goneAt) || row.DismissedAt == nil {
			t.Errorf("%s %s row = %+v, want cleared at %v with dismissal kept", tc.kind, tc.key, row, goneAt)
		}
	}
	if current, currentErr := f.svc.Current(f.db, []external.ProjectID{1}, nil); currentErr != nil || len(current) != 0 {
		t.Errorf("Current after clear = %+v, %v; want empty", current, currentErr)
	}
	if conflicts, err = f.svc.OriginConflicts(f.db, []ledger.ItemID{71, 72, 73}); err != nil || len(conflicts) != 0 {
		t.Errorf("OriginConflicts after clear = %+v, %v; want empty", conflicts, err)
	}
	if got := len(loadStandInNotices(t, f.db)); got != 3 {
		t.Errorf("notices after clear = %d, want 3", got)
	}

	f.led.putOrigin(71, origin71)
	againAt := goneAt.Add(time.Minute)
	if err = f.svc.check(t.Context(), checkRequest{Project: 1, Now: againAt, Rules: rules}); err != nil {
		t.Fatalf("reappearing check: %v", err)
	}
	rows = loadCheckAnomalies(t, f.db)
	if len(rows) != 4 {
		t.Fatalf("rows after conflict reappears = %d, want old cleared and new row: %+v", len(rows), rows)
	}
	oldRow, ok := originCheckFindRow(rows, KindOriginConflict, "item/71")
	if !ok || oldRow.ID != conflict.ID || oldRow.ClearedAt == nil || !oldRow.ClearedAt.Equal(goneAt) ||
		oldRow.DismissedAt == nil || !oldRow.DismissedAt.Equal(dismissedAt) {
		t.Errorf("old conflict row = %+v (found=%v), want cleared at %v with dismissal", oldRow, ok, goneAt)
	}
	var rebuilt anomalyRow
	for _, row := range rows {
		if row.Kind == KindOriginConflict && row.ID != conflict.ID {
			rebuilt = row
		}
	}
	if rebuilt.ID == 0 || rebuilt.RaisedAt == nil || !rebuilt.RaisedAt.Equal(againAt) || rebuilt.NotifiedAt == nil ||
		!rebuilt.NotifiedAt.Equal(againAt) || rebuilt.DismissedAt != nil || rebuilt.ClearedAt != nil {
		t.Errorf("rebuilt conflict row = %+v, want live raised and notified at %v", rebuilt, againAt)
	}
	notices := loadStandInNotices(t, f.db)
	if len(notices) != 4 {
		t.Fatalf("notices after conflict reappears = %d, want 4: %+v", len(notices), notices)
	}
	if notice, ok := originCheckNoticeForID(t, notices, rebuilt.ID); !ok || notice.ItemID != 71 {
		t.Errorf("rebuilt notice = %+v (found=%v), want item 71", notice, ok)
	}
	conflicts, err = f.svc.OriginConflicts(f.db, []ledger.ItemID{71})
	if err != nil {
		t.Fatalf("OriginConflicts after reappear: %v", err)
	}
	if got := conflicts[71]; got.Anomaly != rebuilt.ID || !got.DismissedAt.IsZero() || got.Reason != "" || got.DismissedBasis != "" {
		t.Errorf("OriginConflicts after reappear = %+v, want new live anomaly %d", conflicts, rebuilt.ID)
	}
}

// TestOriginCheckImmediateScopeNoGrace checks an immediate check handles only
// its task scope, raises scoped anomalies without grace, and leaves others unchanged.
func TestOriginCheckImmediateScopeNoGrace(t *testing.T) {
	t.Parallel()

	now := checkBase
	grace := 20 * time.Minute
	f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: grace})
	f.addProject(1, "example/app")
	f.led.putOriginsFrom(10)
	task := func(id ledger.ItemID) ledger.Item {
		return ledger.Item{ID: id, Project: 1, Kind: ledger.KindTask, Title: fmt.Sprintf("task %d", id), Owner: 101, Status: ledger.EventCompleted, Ended: true, EndedAt: now.Add(-time.Hour)}
	}
	f.led.putItem(task(10))
	f.led.putItem(task(20))
	f.led.putItem(ledger.Item{ID: 11, Parent: 10, Project: 1, Kind: ledger.KindUnit, Issue: 1, Title: "Fix export rounding", Owner: 101, Status: ledger.EventSubmitted})
	f.led.putItem(ledger.Item{ID: 21, Parent: 20, Project: 1, Kind: ledger.KindUnit, Issue: 2, Title: "Fix import encoding", Owner: 102, Status: ledger.EventStarted})
	f.led.putItem(ledger.Item{ID: 31, Project: 1, Kind: ledger.KindUnit, Issue: 3, Title: "Fix date parsing", Owner: 103, Status: ledger.EventSubmitted})
	f.ext.putFacts(1, originCheckFacts(now.Add(-time.Minute),
		originCheckIssue(1, "Bug", "Fix export rounding"),
		originCheckIssue(2, "Bug", "Fix import encoding"),
		originCheckIssue(3, "Bug", "Fix date parsing"),
	))
	rules := checkEmptyRules(t)

	if err := f.svc.checkImmediate(t.Context(), checkRequest{Project: 1, Now: now, Task: 10}); err != nil {
		t.Fatalf("immediate check: %v", err)
	}
	rows := originCheckOriginRows(loadCheckAnomalies(t, f.db))
	if len(rows) != 1 || rows[0].Key != "item/11" {
		t.Fatalf("rows after immediate check = %+v, want only item/11", rows)
	}
	row := rows[0]
	if row.Kind != KindOriginUnrecorded || row.RaisedAt == nil || !row.RaisedAt.Equal(now) ||
		row.NotifiedAt == nil || !row.NotifiedAt.Equal(now) || !slices.Equal(originCheckRaisedTo(t, row), []session.SessionID{101}) {
		t.Errorf("immediate row = %+v, want raised and notified immediately at %v to [101]", row, now)
	}
	if notices := loadStandInNotices(t, f.db); len(notices) != 1 || notices[0].ItemID != 11 ||
		!slices.Equal(noticeRowRecipients(t, notices[0]), []session.SessionID{101}) {
		t.Fatalf("notices after immediate = %+v, want one for item 11 to [101]", notices)
	}

	scheduledAt := now.Add(time.Minute)
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: scheduledAt, Rules: rules}); err != nil {
		t.Fatalf("scheduled check: %v", err)
	}
	rows = originCheckOriginRows(loadCheckAnomalies(t, f.db))
	if len(rows) != 3 {
		t.Fatalf("origin rows after scheduled = %d, want 3: %+v", len(rows), rows)
	}
	for _, item := range []ledger.ItemID{21, 31} {
		watching := originCheckMustRow(t, rows, KindOriginUnrecorded, fmt.Sprintf("item/%d", item))
		if watching.RaisedAt != nil || !watching.Since.Equal(scheduledAt) {
			t.Errorf("scheduled watching row %d = %+v, want since %v", item, watching, scheduledAt)
		}
	}

	laterImmediate := now.Add(25 * time.Minute)
	if err := f.svc.checkImmediate(t.Context(), checkRequest{Project: 1, Now: laterImmediate, Task: 10}); err != nil {
		t.Fatalf("second immediate check: %v", err)
	}
	afterImmediate := originCheckOriginRows(loadCheckAnomalies(t, f.db))
	for _, item := range []ledger.ItemID{21, 31} {
		before := originCheckMustRow(t, rows, KindOriginUnrecorded, fmt.Sprintf("item/%d", item))
		after := originCheckMustRow(t, afterImmediate, KindOriginUnrecorded, fmt.Sprintf("item/%d", item))
		if after.RaisedAt != nil || !after.Since.Equal(scheduledAt) || after.ID != before.ID {
			t.Errorf("out-of-scope row %d changed during immediate check: before %+v after %+v", item, before, after)
		}
	}
	if notices := loadStandInNotices(t, f.db); len(notices) != 1 {
		t.Errorf("notices after scoped immediate = %d, want 1", len(notices))
	}
	current, err := f.svc.Current(f.db, []external.ProjectID{1}, nil)
	if err != nil || len(current) != 1 || current[0].Item == nil || *current[0].Item != 11 {
		t.Errorf("Current after scoped immediate = %+v, %v; want item 11 only", current, err)
	}

	scheduledDue := now.Add(26 * time.Minute)
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: scheduledDue, Rules: rules}); err != nil {
		t.Fatalf("scheduled due check: %v", err)
	}
	rows = originCheckOriginRows(loadCheckAnomalies(t, f.db))
	for _, tc := range []struct {
		item ledger.ItemID
		to   session.SessionID
	}{
		{item: 21, to: 102},
		{item: 31, to: 103},
	} {
		raised := originCheckMustRow(t, rows, KindOriginUnrecorded, fmt.Sprintf("item/%d", tc.item))
		if raised.RaisedAt == nil || !raised.RaisedAt.Equal(scheduledDue) || raised.NotifiedAt == nil ||
			!raised.NotifiedAt.Equal(scheduledDue) || !slices.Equal(originCheckRaisedTo(t, raised), []session.SessionID{tc.to}) {
			t.Errorf("late scheduled row %d = %+v, want raised/notified at %v to [%d]", tc.item, raised, scheduledDue, tc.to)
		}
	}
	notices := loadStandInNotices(t, f.db)
	if len(notices) != 3 {
		t.Fatalf("notices after scheduled due = %d, want 3: %+v", len(notices), notices)
	}
	for _, tc := range []struct {
		item ledger.ItemID
		to   session.SessionID
	}{
		{item: 21, to: 102},
		{item: 31, to: 103},
	} {
		found := false
		for _, notice := range notices {
			if notice.ItemID == tc.item && slices.Equal(noticeRowRecipients(t, notice), []session.SessionID{tc.to}) {
				found = true
			}
		}
		if !found {
			t.Errorf("no notice for item %d to [%d] in %+v", tc.item, tc.to, notices)
		}
	}
}

// TestOriginCheckAtomicFailures checks origin read failures and mid-write
// failures leave no anomalies, notices, raised_to or decisions behind.
func TestOriginCheckAtomicFailures(t *testing.T) {
	t.Parallel()

	t.Run("origin read errors leave database unchanged", func(t *testing.T) {
		t.Parallel()
		now := checkBase
		sentinel := errors.New("origin stand-in failure")
		for _, method := range []string{"OriginsFrom", "Origins", "Traces"} {
			t.Run(method, func(t *testing.T) {
				t.Parallel()
				f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 20 * time.Minute})
				f.addProject(1, "example/app")
				f.led.putOwners(1, 101)
				f.led.putOriginsFrom(10)
				f.led.putItem(originCheckUnit(11, 1, "Bug fix", 101, ledger.EventCreated))
				f.ext.putFacts(1, originCheckFacts(now.Add(-time.Minute), originCheckIssue(1, "Bug", "Bug fix")))
				seed := listTestRow(t, KindTargetCommitUnrecorded, "target/seed", now.Add(-time.Hour))
				seed.ItemID = nil
				raised := now.Add(-time.Minute)
				seed.RaisedAt = &raised
				seed.NotifiedAt = &raised
				if err := f.db.Create(&seed).Error; err != nil {
					t.Fatalf("insert seed anomaly: %v", err)
				}
				f.led.failOn(method, sentinel)
				before := dbtest.Dump(t, f.db)

				err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)})
				if !errors.Is(err, sentinel) {
					t.Fatalf("check error = %v, want wrapped origin failure", err)
				}
				if after := dbtest.Dump(t, f.db); after != before {
					t.Errorf("database changed after %s failure:\nbefore:\n%s\nafter:\n%s", method, before, after)
				}
				if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
					t.Errorf("notices after %s failure = %+v, want none", method, notices)
				}
			})
		}
	})

	t.Run("check write failures roll back", func(t *testing.T) {
		t.Parallel()
		now := checkBase
		fault := dbtest.NewWriteFault()
		faultModule := core.Module{
			Name:      "test-origin-check-write-fault",
			Resources: []any{fault.Plugin()},
		}
		db := dbtest.Open(t, Module(Options{}), standInNoticeTableModule(t), faultModule)
		f := newCheckFixtureOnDB(t, db, now, Options{Interval: time.Minute, Grace: 20 * time.Minute})
		f.addProject(1, "example/app")
		f.led.putOriginsFrom(60)
		f.led.putItem(originCheckUnit(71, 61, "Fix date parsing", 101, ledger.EventSubmitted))
		originCheckHelperUnits(f, now)
		created := now.Add(-40 * time.Minute)
		submitted := now.Add(-30 * time.Minute)
		f.led.putEvents(71,
			ledger.EventRecord{ID: 710, Item: 71, Event: ledger.EventCreated, ChangesStatus: true, At: created},
			ledger.EventRecord{ID: 711, Item: 71, Event: ledger.EventSubmitted, ChangesStatus: true, At: submitted},
		)
		f.led.putOrigin(71, ledger.DefectOrigin{Item: 71, Items: []ledger.ItemID{18}, Unknown: "logs incomplete", At: created.Add(time.Minute)})
		f.led.putTraces(71, ledger.OriginTrace{
			Event: 501, Item: 71, Current: true, State: ledger.TraceReady, TracedAt: now.Add(-10 * time.Minute),
			Lines: []ledger.TraceLine{{Fix: "1d0abcd1234", Commit: "77e1234567", Unit: 12, Lines: 6}},
		})
		f.led.putChanges(ledger.Change{Seq: 7, Project: 1, Item: 71, Kind: ledger.ChangeEvent})
		f.ext.putFacts(1, originCheckFacts(now.Add(-time.Minute), originCheckIssue(61, "Bug", "Fix date parsing")))
		req := checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)}
		dbtest.FailEachWrite(t, db, fault, func() error {
			return f.svc.check(t.Context(), req)
		})

		rows := loadCheckAnomalies(t, f.db)
		if len(rows) != 2 {
			t.Fatalf("anomalies after FailEachWrite = %d, want 2: %+v", len(rows), rows)
		}
		for _, row := range rows {
			if row.RaisedAt == nil || !row.RaisedAt.Equal(now) || row.NotifiedAt == nil || !row.NotifiedAt.Equal(now) ||
				!slices.Equal(originCheckRaisedTo(t, row), []session.SessionID{101}) {
				t.Errorf("anomaly after FailEachWrite = %+v, want raised and notified at %v to [101]", row, now)
			}
		}
		notices := loadStandInNotices(t, f.db)
		if len(notices) != 2 {
			t.Fatalf("notices after FailEachWrite = %d, want 2: %+v", len(notices), notices)
		}
		pos, ok := checkFlowPosition(t, f.db, 1)
		if !ok || pos.Seq != 7 {
			t.Errorf("flow position after FailEachWrite = %+v (present=%v), want seq 7", pos, ok)
		}
	})

	t.Run("dismiss write failures roll back decisions and columns", func(t *testing.T) {
		t.Parallel()
		now := checkBase
		fault := dbtest.NewWriteFault()
		faultModule := core.Module{
			Name:      "test-origin-dismiss-write-fault",
			Resources: []any{fault.Plugin()},
		}
		db := dbtest.Open(t, Module(Options{}), originCheckNoticeAndDecisionModule(t), faultModule)
		f := newCheckFixtureOnDB(t, db, now, Options{Interval: time.Minute, Grace: 20 * time.Minute})
		f.addProject(1, "example/app")
		f.led.putOriginsFrom(60)
		f.led.putItem(originCheckUnit(71, 61, "Fix date parsing", 101, ledger.EventSubmitted))
		originCheckHelperUnits(f, now)
		created := now.Add(-40 * time.Minute)
		submitted := now.Add(-30 * time.Minute)
		f.led.putEvents(71,
			ledger.EventRecord{ID: 710, Item: 71, Event: ledger.EventCreated, ChangesStatus: true, At: created},
			ledger.EventRecord{ID: 711, Item: 71, Event: ledger.EventSubmitted, ChangesStatus: true, At: submitted},
		)
		f.led.putOrigin(71, ledger.DefectOrigin{Item: 71, Items: []ledger.ItemID{18}, Unknown: "logs incomplete", At: created.Add(time.Minute)})
		f.led.putTraces(71, ledger.OriginTrace{
			Event: 501, Item: 71, Current: true, State: ledger.TraceReady, TracedAt: now.Add(-10 * time.Minute),
			Lines: []ledger.TraceLine{{Fix: "1d0abcd1234", Commit: "77e1234567", Unit: 12, Lines: 6}},
		})
		f.ext.putFacts(1, originCheckFacts(now.Add(-time.Minute), originCheckIssue(61, "Bug", "Fix date parsing")))
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)}); err != nil {
			t.Fatalf("initial check: %v", err)
		}
		rows := loadCheckAnomalies(t, f.db)
		if len(rows) != 2 {
			t.Fatalf("initial anomalies = %d, want 2", len(rows))
		}
		ids := []AnomalyID{rows[0].ID, rows[1].ID}
		by := session.SessionID(9)
		reason := "accepted"
		dismissedAt := now.Add(time.Minute)
		do := func() error {
			return dbtx.Write(t.Context(), db, func(tx *gorm.DB) error {
				_, _, err := f.svc.dismiss(tx, by, ids, reason, dismissedAt)
				return err
			})
		}
		dbtest.FailEachWrite(t, db, fault, do)

		decisions := dismissTestDecisions(t, db)
		if len(decisions) != 1 || decisions[0].By != by || decisions[0].Reason != reason || !decisions[0].At.Equal(dismissedAt) {
			t.Fatalf("decisions after FailEachWrite = %+v, want one decision by %d with reason %q", decisions, by, reason)
		}
		rows = loadCheckAnomalies(t, f.db)
		for _, row := range rows {
			if row.DismissedAt == nil || !row.DismissedAt.Equal(dismissedAt) ||
				row.DismissReason == nil || *row.DismissReason != reason ||
				row.DismissDecision == nil || *row.DismissDecision != decisions[0].ID {
				t.Errorf("anomaly %d after FailEachWrite = %+v, want dismissed with decision %d", row.ID, row, decisions[0].ID)
			}
		}
		conflicts, err := f.svc.OriginConflicts(f.db, []ledger.ItemID{71})
		if err != nil || conflicts[71].Anomaly == 0 || conflicts[71].Reason != reason {
			t.Errorf("OriginConflicts after dismiss = %+v, %v; want dismissed conflict", conflicts, err)
		}
	})
}
