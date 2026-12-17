package reconcile

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/reconcile/rules"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

// TestFreezeServiceFaults checks the external-unreadable and rules-invalid
// candidates produced from outages and a rules problem.
func TestFreezeServiceFaults(t *testing.T) {
	t.Parallel()

	fromGitHub := time.Date(2026, 1, 2, 15, 20, 0, 500_000_000, time.UTC)
	fromRemote := time.Date(2026, 1, 2, 15, 21, 0, 0, time.UTC)
	fromZone := fromGitHub.In(time.FixedZone("CST", 8*60*60))
	closed := external.Outage{Source: external.SourceGitHub, From: fromGitHub.Add(-time.Hour), To: fromGitHub.Add(-30 * time.Minute), Detail: "old"}
	openGitHub := external.Outage{Source: external.SourceGitHub, From: fromGitHub, Detail: "GitHub login expired"}
	openRemote := external.Outage{Source: external.SourceRemote, From: fromRemote, Detail: "remote fetch failed"}
	openClone := external.Outage{Source: external.SourceClone, From: fromRemote.Add(time.Minute)}
	const rulesProblem = "rules.yaml line 3: missing within"

	t.Run("no faults", func(t *testing.T) {
		t.Parallel()
		if got := serviceFaults(1, nil, ""); len(got) != 0 {
			t.Errorf("serviceFaults = %+v, want empty", got)
		}
		if got := serviceFaults(1, []external.Outage{closed}, ""); len(got) != 0 {
			t.Errorf("serviceFaults with only closed outage = %+v, want empty", got)
		}
	})

	t.Run("open outages then rules invalid", func(t *testing.T) {
		t.Parallel()
		got := serviceFaults(7, []external.Outage{closed, openGitHub, openRemote, openClone}, rulesProblem)
		if len(got) != 4 {
			t.Fatalf("serviceFaults len = %d, want 4: %+v", len(got), got)
		}
		wants := []struct {
			kind Kind
			key  string
			text string
		}{
			{
				kind: KindExternalUnreadable,
				key:  "github/2026-01-02T15:20:00.5Z",
				text: fmt.Sprintf("cannot read GitHub since %s, GitHub login expired", clock.Local(fromGitHub).Format(time.RFC3339)),
			},
			{
				kind: KindExternalUnreadable,
				key:  "remote/2026-01-02T15:21:00Z",
				text: fmt.Sprintf("cannot read remote repository since %s, remote fetch failed", clock.Local(fromRemote).Format(time.RFC3339)),
			},
			{
				kind: KindExternalUnreadable,
				key:  "clone/2026-01-02T15:22:00Z",
				text: fmt.Sprintf("cannot read local clone since %s", clock.Local(fromRemote.Add(time.Minute)).Format(time.RFC3339)),
			},
			{
				kind: KindRulesInvalid,
				key:  "file",
				text: rulesProblem,
			},
		}
		for i, want := range wants {
			cand := got[i]
			if cand.Kind != want.kind || cand.Key != want.key || cand.Project != 7 || cand.Item != 0 || cand.Grace || !slices.Equal(cand.Tell, []rules.Role{rules.RoleOwner}) {
				t.Errorf("candidate %d = %+v, want kind=%s key=%s project=7 owner tell no grace", i, cand, want.kind, want.key)
			}
			if cand.Text != want.text {
				t.Errorf("candidate %d text = %q, want %q", i, cand.Text, want.text)
			}
		}
		zoneGot := serviceFaults(7, []external.Outage{openGitHub}, "")
		zoneKey := serviceFaults(7, []external.Outage{{Source: external.SourceGitHub, From: fromZone, Detail: openGitHub.Detail}}, "")
		if len(zoneGot) != 1 || len(zoneKey) != 1 || zoneGot[0].Key != zoneKey[0].Key {
			t.Errorf("outage key depends on time zone: %v vs %v", zoneGot, zoneKey)
		}
	})

	t.Run("rules only", func(t *testing.T) {
		t.Parallel()
		got := serviceFaults(3, nil, rulesProblem)
		if len(got) != 1 {
			t.Fatalf("serviceFaults len = %d, want 1", len(got))
		}
		if got[0].Kind != KindRulesInvalid || got[0].Key != "file" || got[0].Text != rulesProblem || got[0].Project != 3 {
			t.Errorf("rules candidate = %+v, want rules-invalid file text problem project 3", got[0])
		}
	})
}

// TestFreezeFrozenSet checks whole-kind and per-key freeze matching.
func TestFreezeFrozenSet(t *testing.T) {
	t.Parallel()

	set := newFreezeSet([]candidateKey{
		{Kind: KindIssueLeftOpen},
		{Kind: KindOverdue, Key: "rule/1"},
	})
	cases := []struct {
		key  candidateKey
		want bool
	}{
		{key: candidateKey{Kind: KindIssueLeftOpen}, want: true},
		{key: candidateKey{Kind: KindIssueLeftOpen, Key: "anything"}, want: true},
		{key: candidateKey{Kind: KindOverdue, Key: "rule/1"}, want: true},
		{key: candidateKey{Kind: KindOverdue, Key: "rule/2"}, want: false},
		{key: candidateKey{Kind: KindCommitMismatch, Key: "rule/1"}, want: false},
	}
	for _, tc := range cases {
		if got := set.frozen(tc.key); got != tc.want {
			t.Errorf("frozen(%v) = %v, want %v", tc.key, got, tc.want)
		}
	}
	if empty := newFreezeSet(nil); empty.frozen(candidateKey{Kind: KindIssueLeftOpen, Key: "x"}) {
		t.Error("empty freeze set froze a key")
	}
}

// TestFreezeLatestGapEnd checks selecting the latest gap end from the table.
func TestFreezeLatestGapEnd(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}))
	read := func() time.Time {
		t.Helper()
		var got time.Time
		err := dbtx.Read(t.Context(), db, func(tx *gorm.DB) error {
			var readErr error
			got, readErr = latestGapEnd(tx)
			return readErr
		})
		if err != nil {
			t.Fatalf("latestGapEnd: %v", err)
		}
		return got
	}

	if got := read(); !got.IsZero() {
		t.Fatalf("latestGapEnd with no rows = %v, want zero", got)
	}
	base := listBase
	laterFrom := base.Add(30 * time.Minute)
	laterTo := base.Add(40 * time.Minute)
	for _, gap := range []gapRow{
		{From: base.Add(10 * time.Minute), To: base.Add(20 * time.Minute)},
		{From: laterFrom, To: laterTo},
		{From: base, To: base.Add(5 * time.Minute)},
	} {
		if err := db.Create(&gap).Error; err != nil {
			t.Fatalf("insert gap %+v: %v", gap, err)
		}
	}
	if got := read(); !got.Equal(laterTo) {
		t.Errorf("latestGapEnd = %v, want %v", got, laterTo)
	}
}

// TestFreezeOutageFreezesAndRestartsGrace checks that frozen rows neither
// appear nor disappear during an outage and that grace restarts from recovery.
func TestFreezeOutageFreezesAndRestartsGrace(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}))
	led := listTestDefaultLedger()
	ext := newFakeExternal()
	svc := listTestService(db, ext, led, 10*time.Minute)
	t0 := listBase.Add(-time.Hour)
	watchingCand := listTestCand(KindIssueLeftOpen, "a", 1, "old a", "a1", true, []rules.Role{rules.RoleOwner, rules.RoleAssignee}, nil, external.SourceGitHub)
	listTestApply(t, db, svc, checked{Project: 1, Now: t0, Result: judgement{Found: []candidate{watchingCand}}})
	rows := listTestLiveRows(listTestAllRows(t, db))
	if len(rows) != 1 {
		t.Fatalf("live rows after first apply = %d, want 1", len(rows))
	}
	watchingID := rows[0].ID
	currentID := listTestInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindIssueLeftOpen, Key: "b", ItemID: itemIDPointer(1),
		Since: t0, Text: "old b", Tell: listTestTell(t, rules.RoleOwner), Basis: listTestBasis(t, "b1"),
		RaisedAt: listTestTimePtr(t0), NotifiedAt: listTestTimePtr(t0.Add(time.Minute)),
	}).ID

	t1 := t0.Add(20 * time.Minute)
	openOutage := external.Outage{Source: external.SourceGitHub, From: t0.Add(10 * time.Minute)}
	changedA := watchingCand
	changedA.Text = "new a"
	changedA.Basis = "a2"
	newC := listTestCand(KindIssueLeftOpen, "c", 2, "new c", "c1", true, []rules.Role{rules.RoleOwner}, nil, external.SourceGitHub)
	toNotify := listTestApply(t, db, svc, checked{
		Project: 1, Now: t1,
		Result: judgement{
			Found:  append(serviceFaults(1, []external.Outage{openOutage}, ""), changedA, newC),
			Frozen: []candidateKey{{Kind: KindIssueLeftOpen}},
		},
	})
	rows = listTestLiveRows(listTestAllRows(t, db))
	if len(rows) != 3 {
		t.Fatalf("live rows during outage = %v, want 3", listTestRowIDs(rows))
	}
	rowA := listTestRowByID(t, rows, watchingID)
	if rowA.RaisedAt != nil || !rowA.Since.Equal(t0) || rowA.Text != "old a" || rowA.Basis != listTestBasis(t, "a1") {
		t.Errorf("frozen watching row changed: %+v", rowA)
	}
	rowB := listTestRowByID(t, rows, currentID)
	if rowB.ClearedAt != nil || rowB.Text != "old b" || rowB.NotifiedAt == nil || !rowB.NotifiedAt.Equal(t0.Add(time.Minute)) {
		t.Errorf("frozen current row changed: %+v", rowB)
	}
	for _, row := range rows {
		if row.Kind == KindIssueLeftOpen && row.Key == "c" {
			t.Errorf("frozen kind created row %+v", row)
		}
	}
	if len(toNotify) != 1 || toNotify[0].Kind != KindExternalUnreadable {
		t.Fatalf("toNotify during outage = %+v, want only external-unreadable", toNotify)
	}
	listTestMarkNotified(t, db, svc, []AnomalyID{toNotify[0].ID}, t1)

	t2 := t0.Add(31 * time.Minute)
	ext.putOutages(1, external.Outage{Source: external.SourceGitHub, From: openOutage.From, To: t0.Add(30 * time.Minute)})
	toNotify = listTestApply(t, db, svc, checked{
		Project: 1, Now: t2,
		Result: judgement{Found: []candidate{changedA}},
	})
	if len(toNotify) != 0 {
		t.Fatalf("toNotify after recovery = %v, want none", listTestAnomalyIDs(toNotify))
	}
	all := listTestAllRows(t, db)
	rows = listTestLiveRows(all)
	if len(rows) != 1 || rows[0].ID != watchingID {
		t.Fatalf("live rows after recovery = %v, want only watching row %d", listTestRowIDs(rows), watchingID)
	}
	rowA = rows[0]
	if rowA.RaisedAt != nil || !rowA.Since.Equal(t0) || rowA.Text != "new a" || rowA.Basis != listTestBasis(t, "a2") {
		t.Errorf("recovered watching row = %+v, want updated fields still watching", rowA)
	}
	rowB = listTestRowByID(t, all, currentID)
	if rowB.ClearedAt == nil || !rowB.ClearedAt.Equal(t2) {
		t.Errorf("matched frozen row cleared_at = %v, want %v", rowB.ClearedAt, t2)
	}
	if len(toNotify) != 0 {
		t.Errorf("unexpected notifications after recovery")
	}

	exact := t0.Add(40 * time.Minute)
	toNotify = listTestApply(t, db, svc, checked{
		Project: 1, Now: exact,
		Result: judgement{Found: []candidate{changedA}},
	})
	if len(toNotify) != 1 || toNotify[0].ID != watchingID || !slices.Equal(toNotify[0].Recipients, []session.SessionID{3, 7}) {
		t.Fatalf("toNotify at recovery+grace = %+v, want ID %d to sender roles", toNotify, watchingID)
	}
}

// TestFreezeServiceGapRestartsGrace checks that a service gap restarts grace
// and that a gap ending after now does not raise.
func TestFreezeServiceGapRestartsGrace(t *testing.T) {
	t.Parallel()

	t.Run("gap inside grace", func(t *testing.T) {
		t.Parallel()
		db := dbtest.Open(t, Module(Options{}))
		led := listTestDefaultLedger()
		svc := listTestService(db, newFakeExternal(), led, 10*time.Minute)
		start := listBase
		cand := listTestCand(KindIssueClosedEarly, "item/1", 1, "t", "b", true, []rules.Role{rules.RoleOwner}, nil, external.SourceGitHub)
		listTestApply(t, db, svc, checked{Project: 1, Now: start, Result: judgement{Found: []candidate{cand}}})
		if err := db.Create(&gapRow{From: start.Add(20 * time.Minute), To: start.Add(30 * time.Minute)}).Error; err != nil {
			t.Fatalf("insert gap: %v", err)
		}
		toNotify := listTestApply(t, db, svc, checked{Project: 1, Now: start.Add(35 * time.Minute), Result: judgement{Found: []candidate{cand}}})
		if len(toNotify) != 0 {
			t.Fatalf("toNotify five minutes after gap end = %v, want none", listTestAnomalyIDs(toNotify))
		}
		rows := listTestLiveRows(listTestAllRows(t, db))
		if len(rows) != 1 || rows[0].RaisedAt != nil || !rows[0].Since.Equal(start) {
			t.Fatalf("row before grace after gap = %+v, want still watching since %v", rows, start)
		}
		toNotify = listTestApply(t, db, svc, checked{Project: 1, Now: start.Add(40 * time.Minute), Result: judgement{Found: []candidate{cand}}})
		if len(toNotify) != 1 {
			t.Fatalf("toNotify ten minutes after gap end = %v, want one", listTestAnomalyIDs(toNotify))
		}
	})

	t.Run("gap ending after now does not raise", func(t *testing.T) {
		t.Parallel()
		db := dbtest.Open(t, Module(Options{}))
		led := listTestDefaultLedger()
		svc := listTestService(db, newFakeExternal(), led, 10*time.Minute)
		start := listBase
		cand := listTestCand(KindIssueClosedEarly, "item/1", 1, "t", "b", true, []rules.Role{rules.RoleOwner}, nil, external.SourceGitHub)
		listTestApply(t, db, svc, checked{Project: 1, Now: start, Result: judgement{Found: []candidate{cand}}})
		if err := db.Create(&gapRow{From: start.Add(40 * time.Minute), To: start.Add(50 * time.Minute)}).Error; err != nil {
			t.Fatalf("insert future gap: %v", err)
		}
		now := start.Add(45 * time.Minute)
		toNotify := listTestApply(t, db, svc, checked{Project: 1, Now: now, Result: judgement{Found: []candidate{cand}}})
		if len(toNotify) != 0 {
			t.Fatalf("toNotify with gap ending after now = %v, want none", listTestAnomalyIDs(toNotify))
		}
		rows := listTestLiveRows(listTestAllRows(t, db))
		if len(rows) != 1 || rows[0].RaisedAt != nil {
			t.Fatalf("row with future gap = %+v, want still watching", rows)
		}
		toNotify = listTestApply(t, db, svc, checked{Project: 1, Now: start.Add(60 * time.Minute), Result: judgement{Found: []candidate{cand}}})
		if len(toNotify) != 1 {
			t.Fatalf("toNotify ten minutes after gap end = %v, want one", listTestAnomalyIDs(toNotify))
		}
	})
}
