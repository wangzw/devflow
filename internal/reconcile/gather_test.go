package reconcile

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

func newGatherService(t *testing.T, now time.Time) (*gorm.DB, *fakeLedger, *fakeExternal, *service) {
	t.Helper()
	db := dbtest.Open(t, Module(Options{}))
	led := newFakeLedger()
	ext := newFakeExternal()
	clk := testclock.New(now)
	svc := newService(db, ext, led, newFakeSessions(), Options{Clock: clk, Interval: 7 * time.Minute})
	return db, led, ext, svc
}

func gatherRunTx(t *testing.T, db *gorm.DB, svc *service, req gatherRequest) (judgeInput, int64, *gorm.DB) {
	t.Helper()
	var in judgeInput
	var seq int64
	var txUsed *gorm.DB
	err := dbtx.Read(t.Context(), db, func(tx *gorm.DB) error {
		txUsed = tx
		var gatherErr error
		in, seq, gatherErr = svc.gather(tx, req)
		return gatherErr
	})
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	return in, seq, txUsed
}

func gatherTry(t *testing.T, db *gorm.DB, svc *service, req gatherRequest) (judgeInput, int64, error) {
	t.Helper()
	var in judgeInput
	var seq int64
	err := dbtx.Read(t.Context(), db, func(tx *gorm.DB) error {
		var gatherErr error
		in, seq, gatherErr = svc.gather(tx, req)
		return gatherErr
	})
	if err != nil {
		return judgeInput{}, 0, err
	}
	return in, seq, nil
}

func gatherInsertAnomaly(t *testing.T, db *gorm.DB, row anomalyRow) anomalyRow {
	t.Helper()
	if row.Tell == "" {
		row.Tell = `["owner"]`
	}
	if row.Basis == "" {
		row.Basis = `{"basis":"","tips":[]}`
	}
	if row.Text == "" {
		row.Text = "anomaly"
	}
	if err := db.Create(&row).Error; err != nil {
		t.Fatalf("insert anomaly %+v: %v", row, err)
	}
	return row
}

func gatherCallsByMethod(calls []ledgerStandInCall, method string) []ledgerStandInCall {
	var out []ledgerStandInCall
	for _, call := range calls {
		if call.Method == method {
			out = append(out, call)
		}
	}
	return out
}

func gatherCallItems(calls []ledgerStandInCall, method string) []ledger.ItemID {
	var ids []ledger.ItemID
	for _, call := range gatherCallsByMethod(calls, method) {
		ids = append(ids, call.Item)
	}
	return ids
}

func gatherAssertSameTx(t *testing.T, tx *gorm.DB, led *fakeLedger, ext *fakeExternal) {
	t.Helper()
	if tx == nil {
		t.Fatal("gather ran without a transaction")
	}
	for _, call := range led.calls {
		if call.Tx != tx {
			t.Errorf("ledger %s used a different transaction", call.Method)
		}
	}
	if led.getTx != nil && led.getTx != tx {
		t.Error("ledger Get used a different transaction")
	}
	if led.ownersTx != nil && led.ownersTx != tx {
		t.Error("ledger Owners used a different transaction")
	}
	for _, call := range ext.calls {
		if call.Tx != tx {
			t.Errorf("external %s used a different transaction", call.Method)
		}
	}
	for _, call := range ext.outageCalls {
		if call.Tx != tx {
			t.Error("external Outages used a different transaction")
		}
	}
}

// TestGatherFields checks every judge input field is read from the lower layers in one transaction.
func TestGatherFields(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 4, 5, 6, 7, 8, 0, time.UTC)
	db, led, ext, svc := newGatherService(t, now)
	reader := &fakeTargetUnavailableReader{}
	svc.targetUnavailable = reader
	project := external.Project{ID: 1, Name: "example/app", Target: "main", Baseline: "base", RegisteredAt: now.Add(-48 * time.Hour)}
	otherProject := external.Project{ID: 2, Name: "example/lib", Target: "main", RegisteredAt: now.Add(-24 * time.Hour)}
	thirdProject := external.Project{ID: 3, Name: "example/tool", Target: "main", RegisteredAt: now.Add(-24 * time.Hour)}
	ext.putProject(otherProject)
	ext.putProject(thirdProject)

	readAt := map[external.Source]time.Time{
		external.SourceGitHub: now.Add(-3 * time.Minute),
		external.SourceRemote: now.Add(-2 * time.Minute),
		external.SourceClone:  now.Add(-time.Minute),
	}
	facts := external.Facts{
		Issues: []external.Issue{
			{Number: 7, Title: "issue seven", Open: true},
			{Number: 41, Title: "issue forty-one", Open: true, Type: "Bug"},
		},
		Branches:     []external.Branch{{Name: "feature/app"}},
		Worktrees:    []external.Worktree{{Path: "/tmp/wt"}},
		PullRequests: []external.PullRequest{{Number: 9, Title: "pull nine"}},
		TargetHead:   "head-commit",
		CI: &external.CIRound{
			Commit:    "aaaa1111",
			Attempt:   1,
			StartedAt: now.Add(-time.Minute),
		},
		CIFailure: &external.CIRound{
			Commit:    "cccc0000",
			Attempt:   1,
			StartedAt: now.Add(-time.Hour),
			Failed:    []string{"unit"},
		},
		CIFailingSince: now.Add(-time.Hour),
		ReadAt:         readAt,
	}
	ext.putFacts(project.ID, facts)
	outageOpen := external.Outage{Source: external.SourceRemote, From: now.Add(-30 * time.Minute), Detail: "open"}
	outageClosed := external.Outage{Source: external.SourceGitHub, From: now.Add(-2 * time.Hour), To: now.Add(-time.Hour), Detail: "closed"}
	ext.putOutages(project.ID, outageOpen, outageClosed)
	targets := []external.TargetCommit{
		{Commit: "aaaa1111", Subject: "first", Author: "A", SeenAt: now.Add(-2 * time.Hour)},
		{Commit: "bbbb2222", Subject: "second", Author: "B", SeenAt: now.Add(-time.Hour)},
	}
	ext.putTargetCommits(project.ID, targets...)
	led.putUnitOf(project.ID, "aaaa1111", 11)
	branches := []ledger.RegisteredBranch{
		{Item: 11, Event: 5, Branch: "feature/eleven", Use: ledger.UseWork},
		{Item: 13, Event: 9, Branch: "segment/thirteen", Use: ledger.UseSegment},
	}
	led.putBranches(project.ID, branches...)
	led.putBranches(otherProject.ID, ledger.RegisteredBranch{Item: 21, Event: 1, Branch: "feature/other", Use: ledger.UseWork})
	led.putOriginsFrom(10)
	origin11 := ledger.DefectOrigin{Item: 11, Items: []ledger.ItemID{12}, At: now.Add(-time.Hour)}
	trace11 := ledger.OriginTrace{
		Event: 55, Item: 11, Current: true, State: ledger.TraceReady, TracedAt: now.Add(-time.Minute),
		Lines: []ledger.TraceLine{{Fix: "aaaa1111", Commit: "bbbb2222", Unit: 13, Lines: 2}},
	}
	led.putOrigin(11, origin11)
	led.putTraces(11, trace11)

	localItems := []ledger.Item{
		{ID: 10, Project: 1, Kind: ledger.KindTask, Title: "task ten", Status: ledger.EventDispatched, StepStartedAt: now.Add(-10 * time.Minute), Owner: 101},
		{ID: 11, Project: 1, Kind: ledger.KindUnit, Parent: 10, Title: "unit eleven", Issue: 41, Status: ledger.EventApproved, StepStartedAt: now.Add(-5 * time.Minute), Owner: 102, Assignee: 103},
		{ID: 12, Project: 1, Kind: ledger.KindWorkItem, Parent: 11, Title: "work twelve", Status: ledger.EventStarted, StepStartedAt: now.Add(-4 * time.Minute), Owner: 102, Assignee: 103},
		{ID: 13, Project: 1, Kind: ledger.KindUnit, Parent: 10, Title: "unit thirteen", Status: ledger.EventLanded, Ended: true, EndedAt: now.Add(-time.Hour), Dispatched: true},
		{ID: 14, Project: 1, Kind: ledger.KindTask, Title: "task fourteen", Status: ledger.EventCompleted, Ended: true, EndedAt: now.Add(-2 * time.Hour)},
		{ID: 16, Project: 1, Kind: ledger.KindUnit, Title: "unit sixteen", Status: ledger.EventWithdrawn, Ended: true, EndedAt: now.Add(-30 * time.Minute)},
	}
	otherItems := []ledger.Item{
		{ID: 21, Project: 2, Kind: ledger.KindWorkItem, Parent: 22, Title: "other work", Status: ledger.EventStarted, Owner: 201},
		{ID: 22, Project: 2, Kind: ledger.KindUnit, Title: "other unit", Status: ledger.EventStarted, Owner: 201},
		{ID: 23, Project: 2, Kind: ledger.KindTask, Title: "other task", Status: ledger.EventCreated},
		{ID: 24, Project: 2, Kind: ledger.KindTask, Title: "unreferenced other", Status: ledger.EventCreated},
		{ID: 25, Project: 2, Kind: ledger.KindTask, Title: "other task two", Status: ledger.EventCreated},
		{ID: 31, Project: 3, Kind: ledger.KindTask, Title: "third task", Status: ledger.EventCreated},
	}
	allItems := append(append([]ledger.Item(nil), localItems...), otherItems...)
	for _, item := range allItems {
		led.putItem(item)
	}
	itemByID := make(map[ledger.ItemID]ledger.Item, len(allItems))
	for _, item := range allItems {
		itemByID[item.ID] = item
	}

	events10 := []ledger.EventRecord{
		{ID: 12, Item: 10, Event: ledger.EventCreated, ChangesStatus: true},
		{ID: 5, Item: 10, Event: ledger.EventDispatched, ChangesStatus: true},
	}
	events11 := []ledger.EventRecord{{ID: 20, Item: 11, Event: ledger.EventDispatched, ChangesStatus: true}}
	events12 := []ledger.EventRecord{{ID: 30, Item: 12, Event: ledger.EventStarted, ChangesStatus: true}}
	events13 := []ledger.EventRecord{
		{ID: 40, Item: 13, Event: ledger.EventStarted, ChangesStatus: true},
		{ID: 41, Item: 13, Event: ledger.EventLanded, ChangesStatus: true},
	}
	events14 := []ledger.EventRecord{{ID: 50, Item: 14, Event: ledger.EventCompleted, ChangesStatus: true}}
	events16 := []ledger.EventRecord{{ID: 80, Item: 16, Event: ledger.EventWithdrawn, ChangesStatus: true}}
	startMetFalse := false
	events13[0].StartMet = &startMetFalse
	events16[0].StartMet = &startMetFalse
	events21 := []ledger.EventRecord{
		{ID: 60, Item: 21, Event: ledger.EventCreated, ChangesStatus: true},
		{ID: 61, Item: 21, Event: ledger.EventStarted, ChangesStatus: true},
	}
	events22 := []ledger.EventRecord{{ID: 62, Item: 22, Event: ledger.EventCreated, ChangesStatus: true}}
	events23 := []ledger.EventRecord{{ID: 63, Item: 23, Event: ledger.EventCreated, ChangesStatus: true}}
	events24 := []ledger.EventRecord{{ID: 64, Item: 24, Event: ledger.EventCreated, ChangesStatus: true}}
	events25 := []ledger.EventRecord{{ID: 65, Item: 25, Event: ledger.EventCreated, ChangesStatus: true}}
	events31 := []ledger.EventRecord{{ID: 70, Item: 31, Event: ledger.EventCreated, ChangesStatus: true}}
	led.putEvents(10, events10...)
	led.putEvents(11, events11...)
	led.putEvents(12, events12...)
	led.putEvents(13, events13...)
	led.putEvents(14, events14...)
	led.putEvents(16, events16...)
	led.putEvents(21, events21...)
	led.putEvents(22, events22...)
	led.putEvents(23, events23...)
	led.putEvents(24, events24...)
	led.putEvents(25, events25...)
	led.putEvents(31, events31...)

	dep10 := []ledger.Dependency{
		{On: 21, Until: ledger.EventCompleted, Blocks: ledger.StepStart, Reason: "needs other work", NeverMet: true},
		{On: 22, Until: ledger.EventStarted, Blocks: ledger.StepStart, Reason: "needs other unit", Met: true},
	}
	dep11 := []ledger.Dependency{
		{On: 23, Until: ledger.EventCompleted, Blocks: ledger.StepBoard, Reason: "needs other task", NeverMet: true},
		{On: 21, Until: ledger.EventCompleted, Blocks: ledger.StepBoard, Reason: "needs other work again"},
		{On: 12, Until: ledger.EventCompleted, Blocks: ledger.StepBoard, Reason: "local work"},
	}
	dep12 := []ledger.Dependency{
		{On: 14, Until: ledger.EventCompleted, Blocks: ledger.StepStart, Reason: "local ended", Met: true},
	}
	dep13 := []ledger.Dependency{
		{On: 31, Until: ledger.EventCompleted, Blocks: ledger.StepStart, Reason: "third project", NeverMet: true},
	}
	dep14 := []ledger.Dependency{
		{On: 24, Until: ledger.EventCompleted, Blocks: ledger.StepStart, Reason: "must not be read"},
	}
	dep16 := []ledger.Dependency{
		{On: 25, Until: ledger.EventCompleted, Blocks: ledger.StepStart, Reason: "other project recheck"},
	}
	led.putDeps(10, dep10...)
	led.putDeps(11, dep11...)
	led.putDeps(12, dep12...)
	led.putDeps(13, dep13...)
	led.putDeps(14, dep14...)
	led.putDeps(16, dep16...)

	pending10 := []ledger.Span{
		{From: now.Add(-9 * time.Minute), To: now.Add(-8 * time.Minute)},
		{From: now.Add(-7 * time.Minute)},
	}
	pending11 := []ledger.Span{{From: now.Add(-4 * time.Minute)}}
	led.putPendingSpans(10, pending10...)
	led.putPendingSpans(11, pending11...)
	led.putPendingSpans(12)
	led.putPendingSpans(13, ledger.Span{From: now.Add(-2 * time.Hour)})
	led.putPendingSpans(14, ledger.Span{From: now.Add(-2 * time.Hour)})

	blocking11 := &ledger.Blocking{
		Step:         ledger.StepBoard,
		Dependencies: []ledger.Dependency{{On: 23, Until: ledger.EventCompleted, Blocks: ledger.StepBoard}},
		Since:        now.Add(-5 * time.Minute),
	}
	led.putBlocking(11, blocking11)
	led.putBlocking(13, &ledger.Blocking{Step: ledger.StepStart, Since: now.Add(-2 * time.Hour)})

	blocked10 := []ledger.Span{{From: now.Add(-10 * time.Minute), To: now.Add(-6 * time.Minute)}}
	blocked11 := []ledger.Span{{From: now.Add(-5 * time.Minute)}}
	led.putBlockedSpans(10, ledger.StepStart, blocked10...)
	led.putBlockedSpans(10, ledger.StepBoard, ledger.Span{From: now.Add(-3 * time.Minute)})
	led.putBlockedSpans(11, ledger.StepBoard, blocked11...)
	led.putBlockedSpans(11, ledger.StepStart, ledger.Span{From: now.Add(-3 * time.Minute)})
	led.putBlockedSpans(12, ledger.StepStart, ledger.Span{From: now.Add(-3 * time.Minute)})
	led.putBlockedSpans(13, ledger.StepStart, ledger.Span{From: now.Add(-2 * time.Hour)})

	raised := now.Add(-2 * time.Hour)
	dEarlier := now.Add(-time.Hour)
	dLater := now.Add(-10 * time.Minute)
	dOverdue := now.Add(-25 * time.Minute)
	dOther := now.Add(-20 * time.Minute)
	clearedAt := now.Add(-5 * time.Minute)
	gatherInsertAnomaly(t, db, anomalyRow{
		ProjectID: 1, Kind: KindPreviousMismatch, Key: "event/41", ItemID: itemIDPointer(13),
		Since: raised, Text: "active flow", RaisedAt: &raised,
	})
	gatherInsertAnomaly(t, db, anomalyRow{
		ProjectID: 1, Kind: KindIssueLeftOpen, Key: "item/10", ItemID: itemIDPointer(10),
		Since: raised, Text: "cleared dismissed", RaisedAt: &raised, DismissedAt: &dLater, ClearedAt: &clearedAt,
	})
	gatherInsertAnomaly(t, db, anomalyRow{
		ProjectID: 1, Kind: KindIssueLeftOpen, Key: "item/10", ItemID: itemIDPointer(10),
		Since: raised, Text: "live dismissed", RaisedAt: &raised, DismissedAt: &dEarlier,
	})
	gatherInsertAnomaly(t, db, anomalyRow{
		ProjectID: 1, Kind: KindOverdue, Key: "rule/1",
		Since: raised, Text: "overdue dismissed", RaisedAt: &raised, DismissedAt: &dOverdue,
	})
	gatherInsertAnomaly(t, db, anomalyRow{
		ProjectID: 2, Kind: KindIssueLeftOpen, Key: "item/10", ItemID: itemIDPointer(10),
		Since: raised, Text: "other project dismissed", RaisedAt: &raised, DismissedAt: &dOther,
	})

	gap1 := gapRow{From: now.Add(-5 * time.Hour), To: now.Add(-4 * time.Hour)}
	gap2 := gapRow{From: now.Add(-90 * time.Minute), To: now.Add(-70 * time.Minute)}
	for _, gap := range []*gapRow{&gap1, &gap2} {
		if err := db.Create(gap).Error; err != nil {
			t.Fatalf("insert gap %+v: %v", gap, err)
		}
	}
	for _, position := range []positionRow{
		{Name: positionNameFlow, ProjectID: 1, Seq: 5},
		{Name: positionNameFlow, ProjectID: 2, Seq: 99},
		{Name: positionNameAlive, ProjectID: 0, At: &raised},
	} {
		if err := db.Create(&position).Error; err != nil {
			t.Fatalf("insert position %+v: %v", position, err)
		}
	}
	led.putChanges(
		ledger.Change{Seq: 4, Project: 1, Item: 10, Kind: ledger.ChangeEvent},
		ledger.Change{Seq: 5, Project: 1, Item: 11, Kind: ledger.ChangeEvent},
		ledger.Change{Seq: 6, Project: 1, Item: 12, Kind: ledger.ChangeEvent},
		ledger.Change{Seq: 7, Project: 2, Item: 21, Kind: ledger.ChangeEvent},
		ledger.Change{Seq: 8, Project: 1, Item: 16, Kind: ledger.ChangeEvent},
		ledger.Change{Seq: 9, Project: 1, Item: 0, Kind: ledger.ChangeItemUpdated},
		ledger.Change{Seq: 10, Project: 3, Item: 31, Kind: ledger.ChangeEvent},
	)
	rulesValue := &rules.Rules{StatusLabels: []string{"in-progress"}}
	req := gatherRequest{Project: project, Now: now, Rules: rulesValue}
	in, seq, tx := gatherRunTx(t, db, svc, req)

	if seq != 10 {
		t.Errorf("seq = %d, want 10", seq)
	}
	if !in.Now.Equal(now) || !reflect.DeepEqual(in.Project, project) || in.Interval != 7*time.Minute || in.Rules != rulesValue {
		t.Errorf("basic fields = now %v project %+v interval %v rules %v", in.Now, in.Project, in.Interval, in.Rules)
	}
	if !reflect.DeepEqual(in.Facts, facts) {
		t.Errorf("Facts = %+v, want %+v", in.Facts, facts)
	}
	if !slices.Equal(in.Target, targets) {
		t.Errorf("Target = %+v, want %+v", in.Target, targets)
	}
	if want := map[string]ledger.ItemID{"aaaa1111": 11}; !reflect.DeepEqual(in.UnitOf, want) {
		t.Errorf("UnitOf = %v, want %v", in.UnitOf, want)
	}
	if want := []external.Outage{outageOpen, outageClosed}; !slices.Equal(in.Outages, want) {
		t.Errorf("Outages = %+v, want %+v", in.Outages, want)
	}
	if !slices.Equal(in.Items, localItems) {
		t.Errorf("Items = %+v, want %+v", in.Items, localItems)
	}
	wantEvents := map[ledger.ItemID][]ledger.EventRecord{
		10: events10, 11: events11, 12: events12, 13: events13, 14: events14, 16: events16,
		21: events21, 22: events22, 23: events23, 25: events25, 31: events31,
	}
	if !reflect.DeepEqual(in.Events, wantEvents) {
		t.Errorf("Events = %v, want %v", in.Events, wantEvents)
	}
	wantRecheck := map[ledger.ItemID]bool{11: true, 12: true, 13: true, 16: true}
	if !reflect.DeepEqual(in.Recheck, wantRecheck) {
		t.Errorf("Recheck = %v, want %v", in.Recheck, wantRecheck)
	}
	wantDeps := map[ledger.ItemID][]ledger.Dependency{
		10: dep10, 11: dep11, 12: dep12, 13: dep13, 16: dep16,
	}
	if !reflect.DeepEqual(in.Deps, wantDeps) {
		t.Errorf("Deps = %v, want %v", in.Deps, wantDeps)
	}
	wantOthers := map[ledger.ItemID]ledger.Item{
		21: itemByID[21], 22: itemByID[22], 23: itemByID[23], 25: itemByID[25], 31: itemByID[31],
	}
	if !reflect.DeepEqual(in.Others, wantOthers) {
		t.Errorf("Others = %v, want %v", in.Others, wantOthers)
	}
	wantNames := map[external.ProjectID]string{2: "example/lib", 3: "example/tool"}
	if !reflect.DeepEqual(in.Names, wantNames) {
		t.Errorf("Names = %v, want %v", in.Names, wantNames)
	}
	if !slices.Equal(in.Branches, branches) {
		t.Errorf("Branches = %+v, want %+v", in.Branches, branches)
	}
	if in.OriginsFrom != 10 {
		t.Errorf("OriginsFrom = %d, want 10", in.OriginsFrom)
	}
	if want := map[ledger.ItemID]ledger.DefectOrigin{11: origin11}; !reflect.DeepEqual(in.Origins, want) {
		t.Errorf("Origins = %+v, want %+v", in.Origins, want)
	}
	if want := map[ledger.ItemID][]ledger.OriginTrace{11: {trace11}}; !reflect.DeepEqual(in.Traces, want) {
		t.Errorf("Traces = %+v, want %+v", in.Traces, want)
	}
	wantPendings := map[ledger.ItemID][]ledger.Span{10: pending10, 11: pending11}
	if !reflect.DeepEqual(in.Pendings, wantPendings) {
		t.Errorf("Pendings = %v, want %v", in.Pendings, wantPendings)
	}
	wantBlocking := map[ledger.ItemID]*ledger.Blocking{11: blocking11}
	if !reflect.DeepEqual(in.Blocking, wantBlocking) {
		t.Errorf("Blocking = %v, want %v", in.Blocking, wantBlocking)
	}
	wantBlocked := map[ledger.ItemID]map[ledger.Step][]ledger.Span{
		10: {ledger.StepStart: blocked10},
		11: {ledger.StepBoard: blocked11},
	}
	if !reflect.DeepEqual(in.Blocked, wantBlocked) {
		t.Errorf("Blocked = %v, want %v", in.Blocked, wantBlocked)
	}
	wantDismissed := map[candidateKey]time.Time{
		{Kind: KindIssueLeftOpen, Key: "item/10"}: dLater,
		{Kind: KindOverdue, Key: "rule/1"}:        dOverdue,
	}
	if !reflect.DeepEqual(in.Dismissed, wantDismissed) {
		t.Errorf("Dismissed = %v, want %v", in.Dismissed, wantDismissed)
	}
	wantGaps := []ledger.Span{gap1.span(), gap2.span()}
	if !slices.Equal(in.Gaps, wantGaps) {
		t.Errorf("Gaps = %v, want %v", in.Gaps, wantGaps)
	}
	if in.Usual == nil || len(in.Usual) != 0 || in.UsualCI != (usual{}) {
		t.Errorf("Usual = %v UsualCI = %+v, want empty", in.Usual, in.UsualCI)
	}
	if in.Reach != nil {
		t.Errorf("Reach = %v, want nil", in.Reach)
	}
	if len(in.TargetUnavailable) != 0 {
		t.Errorf("TargetUnavailable = %+v, want empty without Approved or Unboarded timing rules", in.TargetUnavailable)
	}
	if calls := reader.callList(); len(calls) != 0 {
		t.Errorf("TargetUnavailable calls = %+v, want none without Approved or Unboarded timing rules", calls)
	}

	listCalls := gatherCallsByMethod(led.calls, "List")
	wantListFilters := []ledger.Filter{
		{Project: 1},
		{Project: 2, Parent: 22},
		{Project: 2, Parent: 23},
		{Project: 2, Parent: 25},
		{Project: 3, Parent: 31},
	}
	if len(listCalls) != len(wantListFilters) {
		t.Fatalf("List calls = %+v, want filters %+v", listCalls, wantListFilters)
	}
	for i, call := range listCalls {
		if !reflect.DeepEqual(call.Filter, wantListFilters[i]) {
			t.Errorf("List calls[%d] filter = %+v, want %+v", i, call.Filter, wantListFilters[i])
		}
	}
	eventSinceCalls := gatherCallsByMethod(led.calls, "EventsSince")
	if len(eventSinceCalls) != 1 || eventSinceCalls[0].Project != project.ID ||
		len(eventSinceCalls[0].Events) != 0 || !eventSinceCalls[0].Since.IsZero() {
		t.Errorf("EventsSince calls = %+v, want one all-kind call from the beginning", eventSinceCalls)
	}
	if got := gatherCallItems(led.calls, "Dependencies"); !slices.Equal(got, []ledger.ItemID{10, 11, 12, 13, 16}) {
		t.Errorf("Dependencies items = %v, want [10 11 12 13 16]", got)
	}
	if got := gatherCallItems(led.calls, "Events"); !slices.Equal(got, []ledger.ItemID{21, 22, 23, 25, 31}) {
		t.Errorf("Events items = %v, want [21 22 23 25 31]", got)
	}
	if got := gatherCallItems(led.calls, "PendingSpans"); !slices.Equal(got, []ledger.ItemID{10, 11, 12}) {
		t.Errorf("PendingSpans items = %v, want [10 11 12]", got)
	}
	for _, call := range gatherCallsByMethod(led.calls, "PendingSpans") {
		if !call.Since.IsZero() {
			t.Errorf("PendingSpans for %d since = %v, want zero", call.Item, call.Since)
		}
	}
	if calls := gatherCallsByMethod(led.calls, "Blocked"); len(calls) != 0 {
		t.Errorf("Blocked calls = %+v, want none", calls)
	}
	blockedManyCalls := gatherCallsByMethod(led.calls, "BlockedMany")
	if len(blockedManyCalls) != 1 || !slices.Equal(blockedManyCalls[0].Items, []ledger.ItemID{10, 11, 12}) {
		t.Errorf("BlockedMany calls = %+v, want one call for [10 11 12]", blockedManyCalls)
	}
	blockedCalls := gatherCallsByMethod(led.calls, "BlockedSpans")
	if len(blockedCalls) != 2 {
		t.Fatalf("BlockedSpans calls = %+v, want 2", blockedCalls)
	}
	if blockedCalls[0].Item != 10 || blockedCalls[0].Step != ledger.StepStart || !blockedCalls[0].Since.Equal(now.Add(-10*time.Minute)) {
		t.Errorf("BlockedSpans[0] = %+v, want item 10 start since -10m", blockedCalls[0])
	}
	if blockedCalls[1].Item != 11 || blockedCalls[1].Step != ledger.StepBoard || !blockedCalls[1].Since.Equal(now.Add(-5*time.Minute)) {
		t.Errorf("BlockedSpans[1] = %+v, want item 11 board since -5m", blockedCalls[1])
	}
	if calls := gatherCallsByMethod(led.calls, "RegisteredBranches"); len(calls) != 1 || calls[0].Project != project.ID {
		t.Errorf("RegisteredBranches calls = %+v, want one for project 1", calls)
	}
	unitCalls := gatherCallsByMethod(led.calls, "UnitOf")
	if len(unitCalls) != 2 || unitCalls[0].Commit != "aaaa1111" || unitCalls[1].Commit != "bbbb2222" {
		t.Errorf("UnitOf calls = %+v, want both target commits", unitCalls)
	}
	changesCalls := gatherCallsByMethod(led.calls, "Changes")
	if len(changesCalls) == 0 || changesCalls[0].After != 5 {
		t.Fatalf("Changes calls = %+v, want first after 5", changesCalls)
	}
	for _, call := range changesCalls {
		if call.Limit != gatherChangePageSize {
			t.Errorf("Changes limit = %d, want %d", call.Limit, gatherChangePageSize)
		}
	}
	if led.getCalls != 5 || led.getTx != tx {
		t.Errorf("ledger Get calls = %d tx same = %v, want 5 and same tx", led.getCalls, led.getTx == tx)
	}
	if calls := gatherCallsByMethod(led.calls, "Usual"); len(calls) != 0 {
		t.Errorf("Usual calls = %+v, want none", calls)
	}
	if calls := gatherCallsByMethod(led.calls, "UsualCI"); len(calls) != 0 {
		t.Errorf("UsualCI calls = %+v, want none", calls)
	}
	if calls := gatherCallsByMethod(led.calls, "OriginsFrom"); len(calls) != 1 {
		t.Errorf("OriginsFrom calls = %+v, want one", calls)
	}
	if calls := gatherCallsByMethod(led.calls, "Origins"); len(calls) != 1 || !slices.Equal(calls[0].Items, []ledger.ItemID{11}) {
		t.Errorf("Origins calls = %+v, want one for [11]", calls)
	}
	if calls := gatherCallsByMethod(led.calls, "Traces"); len(calls) != 1 || !slices.Equal(calls[0].Items, []ledger.ItemID{11}) {
		t.Errorf("Traces calls = %+v, want one for [11]", calls)
	}

	extFacts := 0
	extTargets := 0
	var extGets []external.ProjectID
	for _, call := range ext.calls {
		switch call.Method {
		case "Facts":
			extFacts++
			if call.Project != project.ID {
				t.Errorf("Facts project = %d, want 1", call.Project)
			}
		case "TargetCommits":
			extTargets++
			if call.Project != project.ID {
				t.Errorf("TargetCommits project = %d, want 1", call.Project)
			}
		case "Get":
			extGets = append(extGets, call.Project)
		}
	}
	if extFacts != 1 || extTargets != 1 {
		t.Errorf("Facts calls = %d TargetCommits calls = %d, want 1 each", extFacts, extTargets)
	}
	if !slices.Equal(extGets, []external.ProjectID{2, 3}) {
		t.Errorf("external Get projects = %v, want [2 3]", extGets)
	}
	if len(ext.outageCalls) != 1 || ext.outageCalls[0].Project != project.ID || !ext.outageCalls[0].Since.IsZero() {
		t.Errorf("Outages calls = %+v, want one for project 1 from the beginning", ext.outageCalls)
	}
	gatherAssertSameTx(t, tx, led, ext)
}

func gatherCallCounts(led *fakeLedger, ext *fakeExternal) map[string]int {
	counts := make(map[string]int)
	led.mu.Lock()
	for _, call := range led.calls {
		counts["ledger."+call.Method]++
	}
	counts["ledger.Get"] += led.getCalls
	counts["ledger.Owners"] += led.ownersCalls
	counts["ledger.AddDecision"] += led.decisionCalls
	led.mu.Unlock()
	ext.mu.Lock()
	for _, call := range ext.calls {
		counts["external."+call.Method]++
	}
	counts["external.Outages"] += len(ext.outageCalls)
	ext.mu.Unlock()
	return counts
}

// TestGatherEndedItemCallCounts checks ended items and their landed commits add no per-item calls beyond one attribution query per target commit.
func TestGatherEndedItemCallCounts(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	db, led, ext, svc := newGatherService(t, now)
	req := gatherConfigureAllCalls(led, ext, now)

	first, firstSeq, firstTx := gatherRunTx(t, db, svc, req)
	countsBefore := gatherCallCounts(led, ext)
	for _, method := range []string{"ledger.List", "ledger.EventsSince", "ledger.LastSeq", "ledger.Dependencies", "ledger.Usual", "external.Facts"} {
		if countsBefore[method] == 0 {
			t.Fatalf("baseline did not call %s: %v", method, countsBefore)
		}
	}
	gatherAssertSameTx(t, firstTx, led, ext)

	addedCommits := make([]external.TargetCommit, 0, 1000)
	for i := range 1000 {
		id := ledger.ItemID(10000 + i)
		led.putItem(ledger.Item{
			ID:      id,
			Project: 1,
			Kind:    ledger.KindUnit,
			Title:   "ended item",
			Status:  ledger.EventLanded,
			Ended:   true,
			EndedAt: now.Add(-time.Hour),
		})
		led.putEvents(id, ledger.EventRecord{
			ID:    ledger.EventID(20000 + i),
			Item:  id,
			At:    now.Add(-2 * time.Hour),
			Event: ledger.EventCreated,
		})
		addedCommits = append(addedCommits, external.TargetCommit{Commit: fmt.Sprintf("ended%04d", i), SeenAt: now.Add(-time.Hour)})
	}
	ext.putTargetCommits(1, addedCommits...)

	second, secondSeq, _ := gatherRunTx(t, db, svc, req)
	countsAfter := gatherCallCounts(led, ext)
	if len(first.Items)+1000 != len(second.Items) {
		t.Fatalf("item count = %d after adding 1000, want %d", len(second.Items), len(first.Items)+1000)
	}
	if len(countsBefore) != len(countsAfter) {
		t.Errorf("method set changed from %v to %v", countsBefore, countsAfter)
	}
	for method, before := range countsBefore {
		if method == "ledger.UnitOf" {
			continue
		}
		got := countsAfter[method] - before
		if got != before {
			t.Errorf("%s calls added when 1000 ended items were added: delta = %d, want %d", method, got, before)
		}
	}
	if got := countsAfter["ledger.UnitOf"] - countsBefore["ledger.UnitOf"]; got != len(addedCommits) {
		t.Errorf("UnitOf delta after adding %d landed target commits = %d, want one per commit", len(addedCommits), got)
	}
	if secondSeq != firstSeq {
		t.Errorf("seq = %d, want %d", secondSeq, firstSeq)
	}
	if len(second.Events[10000]) != 1 || len(first.Events[10000]) != 0 {
		t.Errorf("ended item events not loaded consistently: first %v second %v", first.Events[10000], second.Events[10000])
	}
}

// TestGatherSkipTargetAndDistinctUnitOf checks the reach-only read skips target commits and the full read attributes each distinct commit once.
func TestGatherSkipTargetAndDistinctUnitOf(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 8, 9, 10, 11, 0, time.UTC)
	db, led, ext, svc := newGatherService(t, now)
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	ext.putProject(project)
	ext.putTargetCommits(project.ID,
		external.TargetCommit{Commit: "c1", SeenAt: now.Add(-time.Hour)},
		external.TargetCommit{Commit: "c2", SeenAt: now.Add(-time.Hour)},
		external.TargetCommit{Commit: "c1", SeenAt: now.Add(-time.Hour)},
	)
	led.putUnitOf(project.ID, "c1", 10)

	skipped, _, _ := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now, SkipTarget: true})
	if len(skipped.Target) != 0 || len(skipped.UnitOf) != 0 {
		t.Errorf("skipped target = %+v unitOf = %+v, want none", skipped.Target, skipped.UnitOf)
	}
	if got := gatherCallsByMethod(led.calls, "UnitOf"); len(got) != 0 {
		t.Errorf("UnitOf calls with SkipTarget = %+v, want none", got)
	}
	targetCalls := 0
	for _, call := range ext.calls {
		if call.Method == "TargetCommits" {
			targetCalls++
		}
	}
	if targetCalls != 0 {
		t.Errorf("TargetCommits calls with SkipTarget = %d, want 0", targetCalls)
	}

	full, _, _ := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now})
	if len(full.Target) != 3 {
		t.Errorf("full Target = %+v, want three entries", full.Target)
	}
	if !reflect.DeepEqual(full.UnitOf, map[string]ledger.ItemID{"c1": 10}) {
		t.Errorf("full UnitOf = %v, want c1 -> 10", full.UnitOf)
	}
	unitCalls := gatherCallsByMethod(led.calls, "UnitOf")
	if len(unitCalls) != 2 || unitCalls[0].Commit != "c1" || unitCalls[1].Commit != "c2" {
		t.Errorf("UnitOf calls = %+v, want c1 and c2 once each", unitCalls)
	}
}

// TestGatherNotBefore checks NotBefore drops earlier source read times and keeps equal or later ones.
func TestGatherNotBefore(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 7, 8, 9, 10, 0, time.UTC)
	before := now.Add(-time.Nanosecond)
	equal := now
	after := now.Add(time.Nanosecond)

	t.Run("zero keeps all sources", func(t *testing.T) {
		t.Parallel()
		db, _, ext, svc := newGatherService(t, now)
		readAt := map[external.Source]time.Time{
			external.SourceGitHub: before,
			external.SourceRemote: equal,
			external.SourceClone:  after,
		}
		ext.putFacts(1, external.Facts{TargetHead: "head", ReadAt: readAt})
		in, _, _ := gatherRunTx(t, db, svc, gatherRequest{Project: external.Project{ID: 1}, Now: now})
		if !reflect.DeepEqual(in.Facts.ReadAt, readAt) || in.Facts.TargetHead != "head" {
			t.Errorf("ReadAt = %v TargetHead = %q, want all sources", in.Facts.ReadAt, in.Facts.TargetHead)
		}
	})

	t.Run("boundary drops earlier and keeps equal", func(t *testing.T) {
		t.Parallel()
		db, _, ext, svc := newGatherService(t, now)
		readAt := map[external.Source]time.Time{
			external.SourceGitHub: before,
			external.SourceRemote: equal,
			external.SourceClone:  after,
		}
		ext.putFacts(1, external.Facts{TargetHead: "head", ReadAt: readAt})
		in, _, _ := gatherRunTx(t, db, svc, gatherRequest{Project: external.Project{ID: 1}, Now: now, NotBefore: now})
		want := map[external.Source]time.Time{
			external.SourceRemote: equal,
			external.SourceClone:  after,
		}
		if !reflect.DeepEqual(in.Facts.ReadAt, want) {
			t.Errorf("ReadAt = %v, want %v", in.Facts.ReadAt, want)
		}
		if in.Facts.TargetHead != "head" {
			t.Errorf("TargetHead = %q, want unchanged", in.Facts.TargetHead)
		}
		if len(ext.facts[1].ReadAt) != 3 {
			t.Errorf("fake Facts map was mutated: %v", ext.facts[1].ReadAt)
		}
	})

	t.Run("zero read time is earlier than any boundary", func(t *testing.T) {
		t.Parallel()
		db, _, ext, svc := newGatherService(t, now)
		ext.putFacts(1, external.Facts{ReadAt: map[external.Source]time.Time{
			external.SourceGitHub: {},
			external.SourceRemote: equal,
		}})
		in, _, _ := gatherRunTx(t, db, svc, gatherRequest{Project: external.Project{ID: 1}, Now: now, NotBefore: now})
		want := map[external.Source]time.Time{external.SourceRemote: equal}
		if !reflect.DeepEqual(in.Facts.ReadAt, want) {
			t.Errorf("ReadAt = %v, want %v", in.Facts.ReadAt, want)
		}
	})
}

// TestGatherRecheckAndScope checks Recheck covers changed and current flow anomalies while an immediate Scope selects only its items.
func TestGatherRecheckAndScope(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 8, 9, 10, 11, 0, time.UTC)
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}

	t.Run("scheduled at zero rechecks all items without scanning changes", func(t *testing.T) {
		t.Parallel()
		db, led, _, svc := newGatherService(t, now)
		for id := ledger.ItemID(1); id <= 4; id++ {
			led.putItem(ledger.Item{ID: id, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventStarted})
		}
		total := 2*gatherChangePageSize + 5
		changes := make([]ledger.Change, 0, total)
		for seq := 1; seq <= total; seq++ {
			switch {
			case seq%10 == 0:
				changes = append(changes, ledger.Change{Seq: int64(seq), Project: 1, Item: 0, Kind: ledger.ChangeItemUpdated})
			case seq%2 == 0:
				item := ledger.ItemID((seq/2)%4 + 1)
				changes = append(changes, ledger.Change{Seq: int64(seq), Project: 1, Item: item, Kind: ledger.ChangeEvent})
			default:
				changes = append(changes, ledger.Change{Seq: int64(seq), Project: 2, Item: ledger.ItemID(100 + seq), Kind: ledger.ChangeEvent})
			}
		}
		led.putChanges(changes...)
		raised := now.Add(-time.Hour)
		gatherInsertAnomaly(t, db, anomalyRow{
			ProjectID: 1, Kind: KindConditionUnmet, Key: "event/50", ItemID: itemIDPointer(50),
			Since: raised, RaisedAt: &raised,
		})
		in, seq, tx := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now})
		if seq != int64(total) {
			t.Errorf("seq = %d, want %d", seq, total)
		}
		wantRecheck := map[ledger.ItemID]bool{1: true, 2: true, 3: true, 4: true, 50: true}
		if !reflect.DeepEqual(in.Recheck, wantRecheck) {
			t.Errorf("Recheck = %v, want %v", in.Recheck, wantRecheck)
		}
		if calls := gatherCallsByMethod(led.calls, "Changes"); len(calls) != 0 {
			t.Errorf("Changes calls = %+v, want none at position zero", calls)
		}
		if calls := gatherCallsByMethod(led.calls, "LastSeq"); len(calls) != 1 {
			t.Errorf("LastSeq calls = %+v, want one at position zero", calls)
		}
		wantDeps := []ledger.ItemID{1, 2, 3, 4, 50}
		if got := gatherCallItems(led.calls, "Dependencies"); !slices.Equal(got, wantDeps) {
			t.Errorf("Dependencies items = %v, want %v", got, wantDeps)
		}
		gatherAssertSameTx(t, tx, led, newFakeExternal())
	})

	t.Run("scheduled starts after the saved position", func(t *testing.T) {
		t.Parallel()
		db, led, _, svc := newGatherService(t, now)
		if err := db.Create(&positionRow{Name: positionNameFlow, ProjectID: project.ID, Seq: 7}).Error; err != nil {
			t.Fatalf("insert position: %v", err)
		}
		led.putChanges(
			ledger.Change{Seq: 3, Project: 1, Item: 3, Kind: ledger.ChangeEvent},
			ledger.Change{Seq: 8, Project: 1, Item: 8, Kind: ledger.ChangeEvent},
			ledger.Change{Seq: 9, Project: 2, Item: 9, Kind: ledger.ChangeEvent},
			ledger.Change{Seq: 10, Project: 1, Item: 10, Kind: ledger.ChangeEvent},
			ledger.Change{Seq: 11, Project: 1, Item: 0, Kind: ledger.ChangeItemUpdated},
		)
		in, seq, _ := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now})
		if seq != 11 {
			t.Errorf("seq = %d, want 11", seq)
		}
		want := map[ledger.ItemID]bool{8: true, 10: true}
		if !reflect.DeepEqual(in.Recheck, want) {
			t.Errorf("Recheck = %v, want %v", in.Recheck, want)
		}
		calls := gatherCallsByMethod(led.calls, "Changes")
		if len(calls) == 0 || calls[0].After != 7 {
			t.Errorf("Changes calls = %+v, want first after 7", calls)
		}
	})

	t.Run("scheduled keeps the saved position when nothing follows", func(t *testing.T) {
		t.Parallel()
		db, led, _, svc := newGatherService(t, now)
		if err := db.Create(&positionRow{Name: positionNameFlow, ProjectID: project.ID, Seq: 50}).Error; err != nil {
			t.Fatalf("insert position: %v", err)
		}
		led.putChanges(ledger.Change{Seq: 10, Project: 1, Item: 10, Kind: ledger.ChangeEvent})
		in, seq, _ := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now})
		if seq != 50 {
			t.Errorf("seq = %d, want saved position 50", seq)
		}
		if len(in.Recheck) != 0 {
			t.Errorf("Recheck = %v, want empty", in.Recheck)
		}
		if calls := gatherCallsByMethod(led.calls, "Changes"); len(calls) != 1 || calls[0].After != 50 {
			t.Errorf("Changes calls = %+v, want one after 50", calls)
		}
	})

	t.Run("immediate uses scope only", func(t *testing.T) {
		t.Parallel()
		db, led, _, svc := newGatherService(t, now)
		for _, item := range []ledger.Item{
			{ID: 10, Project: 1, Kind: ledger.KindTask, Title: "task ten", Status: ledger.EventCreated, Ended: false},
			{ID: 11, Project: 1, Kind: ledger.KindUnit, Parent: 10, Title: "unit eleven", Status: ledger.EventStarted},
			{ID: 12, Project: 1, Kind: ledger.KindTask, Title: "task twelve", Status: ledger.EventCreated},
			{ID: 13, Project: 1, Kind: ledger.KindUnit, Title: "scoped ended", Status: ledger.EventLanded, Ended: true, EndedAt: now.Add(-time.Hour)},
			{ID: 14, Project: 1, Kind: ledger.KindUnit, Title: "flow ended", Status: ledger.EventLanded, Ended: true, EndedAt: now.Add(-time.Hour)},
			{ID: 15, Project: 1, Kind: ledger.KindUnit, Title: "changed ended", Status: ledger.EventLanded, Ended: true, EndedAt: now.Add(-time.Hour)},
		} {
			led.putItem(item)
		}
		if err := db.Create(&positionRow{Name: positionNameFlow, ProjectID: project.ID, Seq: 5}).Error; err != nil {
			t.Fatalf("insert position: %v", err)
		}
		led.putChanges(
			ledger.Change{Seq: 6, Project: 1, Item: 15, Kind: ledger.ChangeEvent},
			ledger.Change{Seq: 7, Project: 1, Item: 12, Kind: ledger.ChangeEvent},
		)
		raised := now.Add(-time.Hour)
		gatherInsertAnomaly(t, db, anomalyRow{
			ProjectID: 1, Kind: KindPreviousMismatch, Key: "event/14", ItemID: itemIDPointer(14),
			Since: raised, RaisedAt: &raised,
		})
		scope := map[ledger.ItemID]bool{10: true, 11: true, 13: true}
		in, seq, _ := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now, Scope: scope})
		if seq != 0 {
			t.Errorf("seq = %d, want 0 for immediate gather", seq)
		}
		wantRecheck := map[ledger.ItemID]bool{10: true, 11: true, 13: true}
		if !reflect.DeepEqual(in.Recheck, wantRecheck) {
			t.Errorf("Recheck = %v, want %v", in.Recheck, wantRecheck)
		}
		if len(in.Items) != 6 {
			t.Errorf("Items length = %d, want all 6", len(in.Items))
		}
		if calls := gatherCallsByMethod(led.calls, "Changes"); len(calls) != 0 {
			t.Errorf("Changes calls = %+v, want none for immediate gather", calls)
		}
		wantDeps := []ledger.ItemID{10, 11, 12}
		if got := gatherCallItems(led.calls, "Dependencies"); !slices.Equal(got, wantDeps) {
			t.Errorf("Dependencies items = %v, want %v", got, wantDeps)
		}
	})
}

// TestGatherDependenciesOnlyWhereNeeded checks ended items load dependencies only when rechecking a failed condition flag and recheck IDs outside the item list still load.
func TestGatherDependenciesOnlyWhereNeeded(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 8, 9, 10, 11, 0, time.UTC)
	db, led, _, svc := newGatherService(t, now)
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	endedAt := now.Add(-time.Hour)
	for _, item := range []ledger.Item{
		{ID: 10, Project: 1, Kind: ledger.KindTask, Title: "open", Status: ledger.EventDispatched},
		{ID: 11, Project: 1, Kind: ledger.KindUnit, Title: "ended changed", Status: ledger.EventLanded, Ended: true, EndedAt: endedAt},
		{ID: 12, Project: 1, Kind: ledger.KindUnit, Title: "ended start not met", Status: ledger.EventLanded, Ended: true, EndedAt: endedAt},
		{ID: 13, Project: 1, Kind: ledger.KindUnit, Title: "ended board not met", Status: ledger.EventLanded, Ended: true, EndedAt: endedAt},
		{ID: 14, Project: 1, Kind: ledger.KindUnit, Title: "ended unchanged", Status: ledger.EventLanded, Ended: true, EndedAt: endedAt},
		{ID: 15, Project: 1, Kind: ledger.KindUnit, Title: "ended not rechecked", Status: ledger.EventLanded, Ended: true, EndedAt: endedAt},
		{ID: 16, Project: 1, Kind: ledger.KindUnit, Title: "ended flags met", Status: ledger.EventLanded, Ended: true, EndedAt: endedAt},
	} {
		led.putItem(item)
	}
	startFalse, boardFalse := false, false
	startTrue, boardTrue := true, true
	led.putEvents(12, ledger.EventRecord{ID: 120, Item: 12, Event: ledger.EventDispatched, StartMet: &startFalse})
	led.putEvents(13, ledger.EventRecord{ID: 130, Item: 13, Event: ledger.EventApproved, BoardMet: &boardFalse})
	led.putEvents(15, ledger.EventRecord{ID: 150, Item: 15, Event: ledger.EventDispatched, StartMet: &startFalse})
	led.putEvents(16, ledger.EventRecord{ID: 160, Item: 16, Event: ledger.EventLanded, StartMet: &startTrue, BoardMet: &boardTrue})
	scope := map[ledger.ItemID]bool{11: true, 12: true, 13: true, 16: true, 99: true}
	in, _, _ := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now, Scope: scope})
	wantDeps := []ledger.ItemID{10, 12, 13, 99}
	if got := gatherCallItems(led.calls, "Dependencies"); !slices.Equal(got, wantDeps) {
		t.Errorf("Dependencies items = %v, want %v", got, wantDeps)
	}
	for id := range map[ledger.ItemID]bool{11: true, 14: true, 15: true, 16: true} {
		if _, ok := in.Deps[id]; ok {
			t.Errorf("Deps unexpectedly contains ended item %d", id)
		}
	}
}

// TestGatherUsual checks usual durations are queried for each applicable kind and CI only when a CI rule needs it.
func TestGatherUsual(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 8, 9, 10, 11, 12, 0, time.UTC)
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}

	t.Run("no rules does not query", func(t *testing.T) {
		t.Parallel()
		db, led, _, svc := newGatherService(t, now)
		in, _, tx := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now})
		if in.Usual == nil || len(in.Usual) != 0 || in.UsualCI != (usual{}) {
			t.Errorf("Usual = %v UsualCI = %+v, want empty", in.Usual, in.UsualCI)
		}
		if calls := gatherCallsByMethod(led.calls, "Usual"); len(calls) != 0 {
			t.Errorf("Usual calls = %+v, want none", calls)
		}
		if calls := gatherCallsByMethod(led.calls, "UsualCI"); len(calls) != 0 {
			t.Errorf("UsualCI calls = %+v, want none", calls)
		}
		gatherAssertSameTx(t, tx, led, newFakeExternal())
	})

	t.Run("fixed rules do not query", func(t *testing.T) {
		t.Parallel()
		db, led, _, svc := newGatherService(t, now)
		rulesValue := &rules.Rules{Within: []rules.Within{{
			After:  "submitted",
			Expect: []string{"approved"},
			Limit:  rules.Limit{Fixed: time.Hour},
			Tell:   []rules.Role{rules.RoleOwner},
		}}}
		in, _, _ := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now, Rules: rulesValue})
		if len(in.Usual) != 0 || in.UsualCI != (usual{}) {
			t.Errorf("Usual = %v UsualCI = %+v, want empty", in.Usual, in.UsualCI)
		}
		if calls := gatherCallsByMethod(led.calls, "Usual"); len(calls) != 0 {
			t.Errorf("Usual calls = %+v, want none", calls)
		}
		if calls := gatherCallsByMethod(led.calls, "UsualCI"); len(calls) != 0 {
			t.Errorf("UsualCI calls = %+v, want none", calls)
		}
	})

	t.Run("multiples query each applicable kind and CI", func(t *testing.T) {
		t.Parallel()
		db, led, _, svc := newGatherService(t, now)
		rulesValue := &rules.Rules{Within: []rules.Within{
			{
				After:  "reopened",
				Expect: []string{"withdrawn", "completed"},
				Limit:  rules.Limit{Times: 2, AtLeast: time.Hour},
				Tell:   []rules.Role{rules.RoleOwner},
			},
			{
				After:  "returned",
				Kind:   ledger.KindUnit,
				Expect: []string{"started"},
				Limit:  rules.Limit{Times: 3, AtLeast: 30 * time.Minute},
				Tell:   []rules.Role{rules.RoleAssignee},
			},
			{
				After:  "submitted",
				Expect: []string{"approved"},
				Limit:  rules.Limit{Times: 1.5, AtLeast: 20 * time.Minute},
				Tell:   []rules.Role{rules.RoleOwner},
			},
			{
				After:  "submitted",
				Kind:   ledger.KindUnit,
				Expect: []string{"approved"},
				Limit:  rules.Limit{Fixed: time.Hour},
				Tell:   []rules.Role{rules.RoleOwner},
			},
			{
				After:  rules.TargetCIStarted,
				Expect: []string{rules.TargetCIFinished},
				Limit:  rules.Limit{Times: 4, AtLeast: time.Minute},
				Tell:   []rules.Role{rules.RoleOwner},
			},
			{
				After:  rules.TargetCIStarted,
				Expect: []string{rules.TargetCIFinished},
				Limit:  rules.Limit{Fixed: time.Hour},
				Tell:   []rules.Role{rules.RoleAssignee},
			},
		}}
		taskStarted := usual{Median: 11 * time.Minute, Count: 5}
		unitReopened := usual{Median: 12 * time.Minute, Count: 6}
		workReopened := usual{Median: 13 * time.Minute, Count: 7}
		unitReturned := usual{Median: 14 * time.Minute, Count: 8}
		unitSubmitted := usual{Median: 15 * time.Minute, Count: 9}
		led.putUsual(usualKey{Kind: ledger.KindTask, From: ledger.EventReopened, To: "withdrawn,completed"}, taskStarted)
		led.putUsual(usualKey{Kind: ledger.KindUnit, From: ledger.EventReopened, To: "withdrawn,completed"}, unitReopened)
		led.putUsual(usualKey{Kind: ledger.KindWorkItem, From: ledger.EventReopened, To: "withdrawn,completed"}, workReopened)
		led.putUsual(usualKey{Kind: ledger.KindUnit, From: ledger.EventReturned, To: "started"}, unitReturned)
		led.putUsual(usualKey{Kind: ledger.KindUnit, From: ledger.EventSubmitted, To: "approved"}, unitSubmitted)
		led.putUsual(usualKey{Kind: ledger.KindTask, From: ledger.EventStarted, To: "completed"}, usual{Median: 99 * time.Minute, Count: 99})
		led.usualCI = usual{Median: 45 * time.Minute, Count: 10}

		in, _, tx := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now, Rules: rulesValue})
		want := map[usualKey]usual{
			{Kind: ledger.KindTask, From: ledger.EventReopened, To: "withdrawn,completed"}:     taskStarted,
			{Kind: ledger.KindUnit, From: ledger.EventReopened, To: "withdrawn,completed"}:     unitReopened,
			{Kind: ledger.KindWorkItem, From: ledger.EventReopened, To: "withdrawn,completed"}: workReopened,
			{Kind: ledger.KindUnit, From: ledger.EventReturned, To: "started"}:                 unitReturned,
			{Kind: ledger.KindUnit, From: ledger.EventSubmitted, To: "approved"}:               unitSubmitted,
		}
		if !reflect.DeepEqual(in.Usual, want) {
			t.Errorf("Usual = %v, want %v", in.Usual, want)
		}
		if in.UsualCI != (usual{Median: 45 * time.Minute, Count: 10}) {
			t.Errorf("UsualCI = %+v, want 45m/10", in.UsualCI)
		}
		usualCalls := gatherCallsByMethod(led.calls, "Usual")
		if len(usualCalls) != len(want) {
			t.Fatalf("Usual calls = %+v, want %d", usualCalls, len(want))
		}
		seen := make(map[usualKey]bool, len(usualCalls))
		for _, call := range usualCalls {
			if call.Project != project.ID {
				t.Errorf("Usual project = %d, want 1", call.Project)
			}
			key := usualKey{Kind: call.Kind, From: call.From, To: joinLedgerEvents(call.To)}
			if seen[key] {
				t.Errorf("Usual called twice for %+v", key)
			}
			seen[key] = true
			if call.From == ledger.EventReopened && !slices.Equal(call.To, []ledger.Event{ledger.EventWithdrawn, ledger.EventCompleted}) {
				t.Errorf("Usual To = %v, want rule order [withdrawn completed]", call.To)
			}
		}
		for key := range want {
			if !seen[key] {
				t.Errorf("Usual not called for %+v", key)
			}
		}
		ciCalls := gatherCallsByMethod(led.calls, "UsualCI")
		if len(ciCalls) != 1 || ciCalls[0].Project != project.ID {
			t.Errorf("UsualCI calls = %+v, want one for project 1", ciCalls)
		}
		gatherAssertSameTx(t, tx, led, newFakeExternal())
	})
}

// TestGatherBlockedStep checks blocked spans are read for the step selected by each current item status.
func TestGatherBlockedStep(t *testing.T) {
	t.Parallel()

	cases := []struct {
		status ledger.Event
		want   ledger.Step
		ok     bool
	}{
		{status: ledger.EventCreated, want: ledger.StepStart, ok: true},
		{status: ledger.EventDispatched, want: ledger.StepStart, ok: true},
		{status: ledger.EventReturned, want: ledger.StepStart, ok: true},
		{status: ledger.EventReopened, want: ledger.StepStart, ok: true},
		{status: ledger.EventApproved, want: ledger.StepBoard, ok: true},
		{status: ledger.EventUnboarded, want: ledger.StepBoard, ok: true},
		{status: ledger.EventStarted},
		{status: ledger.EventSubmitted},
		{status: ledger.EventBoarded},
		{status: ledger.EventLanded},
		{status: ledger.EventCompleted},
		{status: ledger.EventWithdrawn},
		{status: ledger.EventReplanned},
		{status: ledger.Event("")},
	}
	for _, tc := range cases {
		got, ok := gatherBlockedStep(tc.status)
		if got != tc.want || ok != tc.ok {
			t.Errorf("gatherBlockedStep(%q) = (%q, %v), want (%q, %v)", tc.status, got, ok, tc.want, tc.ok)
		}
	}
}

func gatherConfigureAllCalls(led *fakeLedger, ext *fakeExternal, now time.Time) gatherRequest {
	project := external.Project{ID: 1, Name: "example/app", Target: "main", RegisteredAt: now.Add(-time.Hour)}
	other := external.Project{ID: 2, Name: "example/other", Target: "main", RegisteredAt: now.Add(-time.Hour)}
	ext.putProject(other)
	ext.putFacts(project.ID, external.Facts{
		TargetHead: "head",
		ReadAt:     map[external.Source]time.Time{external.SourceGitHub: now},
	})
	ext.putOutages(project.ID, external.Outage{Source: external.SourceGitHub, From: now.Add(-time.Minute)})
	ext.putTargetCommits(project.ID, external.TargetCommit{Commit: "cccc3333", SeenAt: now.Add(-time.Minute)})
	led.putUnitOf(project.ID, "cccc3333", 11)
	led.putBranches(project.ID, ledger.RegisteredBranch{Item: 10, Event: 1, Branch: "feature/ten", Use: ledger.UseWork})
	led.putItem(ledger.Item{
		ID:            10,
		Project:       project.ID,
		Kind:          ledger.KindUnit,
		Title:         "unit ten",
		Status:        ledger.EventDispatched,
		StepStartedAt: now.Add(-2 * time.Minute),
	})
	led.putItem(ledger.Item{
		ID:      21,
		Project: other.ID,
		Kind:    ledger.KindWorkItem,
		Parent:  22,
		Title:   "other work",
		Status:  ledger.EventStarted,
	})
	led.putItem(ledger.Item{
		ID:      22,
		Project: other.ID,
		Kind:    ledger.KindUnit,
		Title:   "other unit",
		Status:  ledger.EventStarted,
	})
	led.putEvents(10, ledger.EventRecord{ID: 1, Item: 10, Event: ledger.EventCreated, ChangesStatus: true})
	led.putEvents(21, ledger.EventRecord{ID: 2, Item: 21, Event: ledger.EventCreated, ChangesStatus: true})
	led.putEvents(22, ledger.EventRecord{ID: 3, Item: 22, Event: ledger.EventCreated, ChangesStatus: true})
	led.putDeps(10, ledger.Dependency{On: 21, Until: ledger.EventCompleted, Blocks: ledger.StepStart})
	led.putPendingSpans(10, ledger.Span{From: now.Add(-3 * time.Minute)})
	led.putBlocking(10, &ledger.Blocking{Step: ledger.StepStart, Since: now.Add(-2 * time.Minute)})
	led.putBlockedSpans(10, ledger.StepStart, ledger.Span{From: now.Add(-3 * time.Minute)})
	led.putChanges(ledger.Change{Seq: 1, Project: project.ID, Item: 10, Kind: ledger.ChangeEvent})
	rulesValue := &rules.Rules{Within: []rules.Within{
		{
			After:  "started",
			Expect: []string{"completed"},
			Limit:  rules.Limit{Times: 2, AtLeast: time.Minute},
			Tell:   []rules.Role{rules.RoleOwner},
		},
		{
			After:  rules.TargetCIStarted,
			Expect: []string{rules.TargetCIFinished},
			Limit:  rules.Limit{Times: 2, AtLeast: time.Minute},
			Tell:   []rules.Role{rules.RoleOwner},
		},
	}}
	return gatherRequest{Project: project, Now: now, Rules: rulesValue}
}

// TestGatherLowerMethodErrors checks any lower-layer read error fails the whole gather with its wrapped cause.
func TestGatherLowerMethodErrors(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 9, 10, 11, 12, 13, 0, time.UTC)
	sentinel := errors.New("stand-in failure")
	cases := []struct {
		name string
		set  func(*fakeLedger, *fakeExternal)
	}{
		{name: "List", set: func(led *fakeLedger, _ *fakeExternal) { led.failOn("List", sentinel) }},
		{name: "EventsSince", set: func(led *fakeLedger, _ *fakeExternal) { led.failOn("EventsSince", sentinel) }},
		{name: "Events", set: func(led *fakeLedger, _ *fakeExternal) { led.failOn("Events", sentinel) }},
		{name: "Dependencies", set: func(led *fakeLedger, _ *fakeExternal) { led.failOn("Dependencies", sentinel) }},
		{name: "PendingSpans", set: func(led *fakeLedger, _ *fakeExternal) { led.failOn("PendingSpans", sentinel) }},
		{name: "BlockedMany", set: func(led *fakeLedger, _ *fakeExternal) { led.failOn("BlockedMany", sentinel) }},
		{name: "BlockedSpans", set: func(led *fakeLedger, _ *fakeExternal) { led.failOn("BlockedSpans", sentinel) }},
		{name: "RegisteredBranches", set: func(led *fakeLedger, _ *fakeExternal) { led.failOn("RegisteredBranches", sentinel) }},
		{name: "AgentLinks", set: func(led *fakeLedger, _ *fakeExternal) { led.failOn("AgentLinks", sentinel) }},
		{name: "Usual", set: func(led *fakeLedger, _ *fakeExternal) { led.failOn("Usual", sentinel) }},
		{name: "UsualCI", set: func(led *fakeLedger, _ *fakeExternal) { led.failOn("UsualCI", sentinel) }},
		{name: "UnitOf", set: func(led *fakeLedger, _ *fakeExternal) { led.failOn("UnitOf", sentinel) }},
		{name: "LastSeq", set: func(led *fakeLedger, _ *fakeExternal) { led.failOn("LastSeq", sentinel) }},
		{name: "ledger Get", set: func(led *fakeLedger, _ *fakeExternal) {
			led.mu.Lock()
			led.getFn = func(*gorm.DB, ledger.ItemID) (ledger.Item, error) {
				return ledger.Item{}, sentinel
			}
			led.mu.Unlock()
		}},
		{name: "Facts", set: func(_ *fakeLedger, ext *fakeExternal) { ext.failOn("Facts", sentinel) }},
		{name: "TargetCommits", set: func(_ *fakeLedger, ext *fakeExternal) { ext.failOn("TargetCommits", sentinel) }},
		{name: "Outages", set: func(_ *fakeLedger, ext *fakeExternal) {
			ext.mu.Lock()
			ext.outagesFn = func(*gorm.DB, external.ProjectID, time.Time) ([]external.Outage, error) {
				return nil, sentinel
			}
			ext.mu.Unlock()
		}},
		{name: "external Get", set: func(_ *fakeLedger, ext *fakeExternal) { ext.failOn("Get", sentinel) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db, led, ext, svc := newGatherService(t, now)
			req := gatherConfigureAllCalls(led, ext, now)
			tc.set(led, ext)
			_, _, err := gatherTry(t, db, svc, req)
			if !errors.Is(err, sentinel) {
				t.Fatalf("gather error = %v, want wrapped stand-in failure", err)
			}
		})
	}

	t.Run("Changes after saved position", func(t *testing.T) {
		t.Parallel()
		db, led, ext, svc := newGatherService(t, now)
		if err := db.Create(&positionRow{Name: positionNameFlow, ProjectID: 1, Seq: 1}).Error; err != nil {
			t.Fatalf("insert position: %v", err)
		}
		req := gatherConfigureAllCalls(led, ext, now)
		led.failOn("Changes", sentinel)
		_, _, err := gatherTry(t, db, svc, req)
		if !errors.Is(err, sentinel) {
			t.Fatalf("gather error = %v, want wrapped stand-in failure", err)
		}
	})

	t.Run("database reads fail together", func(t *testing.T) {
		t.Parallel()
		db := dbtest.Open(t)
		led := newFakeLedger()
		ext := newFakeExternal()
		svc := newService(db, ext, led, newFakeSessions(), Options{Clock: testclock.New(now), Interval: time.Minute})
		_, _, err := gatherTry(t, db, svc, gatherRequest{Project: external.Project{ID: 1}, Now: now})
		if err == nil {
			t.Fatal("gather succeeded without reconcile tables")
		}
	})
}

type gatherBlockedSpansStub struct {
	*fakeLedger
	fn func(id ledger.ItemID, since time.Time) ([]ledger.Span, error)
}

func (l *gatherBlockedSpansStub) BlockedSpans(tx *gorm.DB, id ledger.ItemID, step ledger.Step, since time.Time) ([]ledger.Span, error) {
	l.mu.Lock()
	l.calls = append(l.calls, ledgerStandInCall{Method: "BlockedSpans", Tx: tx, Item: id, Step: step, Since: since})
	fn := l.fn
	fail := l.failure("BlockedSpans")
	l.mu.Unlock()
	if fail != nil {
		return nil, fail
	}
	return fn(id, since)
}

// TestGatherUnitStartBlockedSpans checks eligible open units load StepStart
// spans for current-lifecycle direct work items in every status, merged with
// existing open-item span loading.
func TestGatherUnitStartBlockedSpans(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 10, 11, 12, 13, 14, 0, time.UTC)
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	t0 := now.Add(-2 * time.Hour)
	at := func(d time.Duration) time.Time { return t0.Add(d) }
	db, led, ext, svc := newGatherService(t, now)

	unit10 := ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "dispatched unit", Status: ledger.EventDispatched, StepStartedAt: at(10 * time.Minute)}
	unit15 := ledger.Item{ID: 15, Project: 1, Kind: ledger.KindUnit, Title: "returned unit", Status: ledger.EventReturned, StepStartedAt: at(time.Hour + 5*time.Minute)}
	unit17 := ledger.Item{ID: 17, Project: 1, Kind: ledger.KindUnit, Title: "started unit", Status: ledger.EventStarted}
	unit19 := ledger.Item{ID: 19, Project: 1, Kind: ledger.KindUnit, Title: "approved unit", Status: ledger.EventApproved}
	unit21 := ledger.Item{ID: 21, Project: 1, Kind: ledger.KindUnit, Title: "created unit", Status: ledger.EventCreated}
	unit23 := ledger.Item{ID: 23, Project: 1, Kind: ledger.KindUnit, Title: "landed unit", Status: ledger.EventLanded, Ended: true, EndedAt: at(time.Hour)}

	items := []ledger.Item{
		unit10,
		{ID: 11, Parent: 10, Project: 1, Kind: ledger.KindWorkItem, Title: "created work", Status: ledger.EventCreated, StepStartedAt: at(20 * time.Minute)},
		{ID: 12, Parent: 10, Project: 1, Kind: ledger.KindWorkItem, Title: "started work", Status: ledger.EventStarted},
		{ID: 13, Parent: 10, Project: 1, Kind: ledger.KindWorkItem, Title: "completed work", Status: ledger.EventCompleted, Ended: true, EndedAt: at(40 * time.Minute)},
		{ID: 14, Parent: 10, Project: 1, Kind: ledger.KindWorkItem, Title: "withdrawn work", Status: ledger.EventWithdrawn, Ended: true, EndedAt: at(35 * time.Minute)},
		unit15,
		{ID: 16, Parent: 15, Project: 1, Kind: ledger.KindWorkItem, Title: "returned unit work", Status: ledger.EventCompleted, Ended: true, EndedAt: at(time.Hour + 20*time.Minute)},
		unit17,
		{ID: 18, Parent: 17, Project: 1, Kind: ledger.KindWorkItem, Title: "reopened work", Status: ledger.EventReopened, StepStartedAt: at(time.Hour + 12*time.Minute)},
		unit19,
		{ID: 20, Parent: 19, Project: 1, Kind: ledger.KindWorkItem, Title: "approved unit work", Status: ledger.EventCompleted, Ended: true, EndedAt: at(50 * time.Minute)},
		unit21,
		{ID: 22, Parent: 21, Project: 1, Kind: ledger.KindWorkItem, Title: "created unit work", Status: ledger.EventCompleted, Ended: true, EndedAt: at(50 * time.Minute)},
		unit23,
		{ID: 24, Parent: 23, Project: 1, Kind: ledger.KindWorkItem, Title: "landed unit work", Status: ledger.EventCompleted, Ended: true, EndedAt: at(50 * time.Minute)},
	}
	for _, item := range items {
		led.putItem(item)
	}
	led.putEvents(10,
		ledger.EventRecord{ID: 1, Item: 10, Event: ledger.EventCreated, At: t0},
		ledger.EventRecord{ID: 2, Item: 10, Event: ledger.EventDispatched, At: at(10 * time.Minute)},
	)
	led.putEvents(11,
		ledger.EventRecord{ID: 11, Item: 11, Event: ledger.EventCreated, At: at(5 * time.Minute)},
	)
	led.putEvents(12,
		ledger.EventRecord{ID: 12, Item: 12, Event: ledger.EventCreated, At: at(6 * time.Minute)},
		ledger.EventRecord{ID: 13, Item: 12, Event: ledger.EventStarted, At: at(30 * time.Minute)},
	)
	led.putEvents(13,
		ledger.EventRecord{ID: 14, Item: 13, Event: ledger.EventCreated, At: at(7 * time.Minute)},
		ledger.EventRecord{ID: 15, Item: 13, Event: ledger.EventStarted, At: at(25 * time.Minute)},
		ledger.EventRecord{ID: 16, Item: 13, Event: ledger.EventCompleted, At: at(40 * time.Minute)},
	)
	led.putEvents(14,
		ledger.EventRecord{ID: 17, Item: 14, Event: ledger.EventCreated, At: at(8 * time.Minute)},
		ledger.EventRecord{ID: 18, Item: 14, Event: ledger.EventWithdrawn, At: at(35 * time.Minute)},
	)
	led.putEvents(15,
		ledger.EventRecord{ID: 19, Item: 15, Event: ledger.EventCreated, At: t0},
		ledger.EventRecord{ID: 20, Item: 15, Event: ledger.EventReturned, At: at(time.Hour + 5*time.Minute)},
	)
	led.putEvents(16,
		ledger.EventRecord{ID: 21, Item: 16, Event: ledger.EventCreated, At: at(time.Hour + time.Minute)},
		ledger.EventRecord{ID: 22, Item: 16, Event: ledger.EventCompleted, At: at(time.Hour + 20*time.Minute)},
	)
	led.putEvents(17,
		ledger.EventRecord{ID: 23, Item: 17, Event: ledger.EventCreated, At: t0},
		ledger.EventRecord{ID: 24, Item: 17, Event: ledger.EventStarted, At: at(time.Hour + 10*time.Minute)},
	)
	led.putEvents(18,
		ledger.EventRecord{ID: 25, Item: 18, Event: ledger.EventCreated, At: at(2 * time.Minute)},
		ledger.EventRecord{ID: 26, Item: 18, Event: ledger.EventReopened, At: at(time.Hour + 11*time.Minute)},
		ledger.EventRecord{ID: 27, Item: 18, Event: ledger.EventStarted, At: at(time.Hour + 13*time.Minute)},
	)
	for _, id := range []ledger.ItemID{19, 20, 21, 22, 23, 24} {
		led.putEvents(id, ledger.EventRecord{ID: ledger.EventID(30 + id), Item: id, Event: ledger.EventCreated, At: t0})
	}

	span := func(from, to time.Duration) ledger.Span {
		if to < 0 {
			return ledger.Span{From: at(from)}
		}
		return ledger.Span{From: at(from), To: at(to)}
	}
	spans := map[ledger.ItemID][]ledger.Span{
		10: {span(time.Minute, 4*time.Minute)},
		11: {span(5*time.Minute, 9*time.Minute)},
		12: {span(6*time.Minute, 14*time.Minute)},
		13: {span(7*time.Minute, 15*time.Minute)},
		14: {span(8*time.Minute, 16*time.Minute)},
		15: {span(time.Hour+5*time.Minute, time.Hour+6*time.Minute)},
		16: {span(time.Hour+time.Minute, time.Hour+2*time.Minute)},
		18: {span(time.Hour+11*time.Minute, time.Hour+12*time.Minute)},
	}
	for id, list := range spans {
		led.putBlockedSpans(id, ledger.StepStart, list...)
	}

	in, _, tx := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now})
	gatherAssertSameTx(t, tx, led, ext)

	calls := gatherCallsByMethod(led.calls, "BlockedSpans")
	type callKey struct {
		item  ledger.ItemID
		step  ledger.Step
		since time.Time
	}
	var got []callKey
	for _, call := range calls {
		got = append(got, callKey{item: call.Item, step: call.Step, since: call.Since})
	}
	want := []callKey{
		{item: 10, step: ledger.StepStart, since: at(10 * time.Minute)},
		{item: 11, step: ledger.StepStart, since: at(20 * time.Minute)},
		{item: 15, step: ledger.StepStart, since: at(time.Hour + 5*time.Minute)},
		{item: 18, step: ledger.StepStart, since: at(time.Hour + 12*time.Minute)},
		{item: 19, step: ledger.StepBoard, since: time.Time{}},
		{item: 21, step: ledger.StepStart, since: time.Time{}},
		{item: 11, step: ledger.StepStart, since: at(5 * time.Minute)},
		{item: 12, step: ledger.StepStart, since: at(6 * time.Minute)},
		{item: 13, step: ledger.StepStart, since: at(7 * time.Minute)},
		{item: 14, step: ledger.StepStart, since: at(8 * time.Minute)},
		{item: 16, step: ledger.StepStart, since: at(time.Hour + time.Minute)},
		{item: 18, step: ledger.StepStart, since: at(time.Hour + 11*time.Minute)},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("BlockedSpans calls = %+v, want %+v", got, want)
	}
	for id, list := range spans {
		if got := in.Blocked[id][ledger.StepStart]; !slices.Equal(got, list) {
			t.Errorf("Blocked[%d][start] = %+v, want %+v", id, got, list)
		}
	}
	for _, id := range []ledger.ItemID{19, 20, 21, 22, 23, 24} {
		if _, ok := in.Blocked[id]; ok {
			t.Errorf("Blocked unexpectedly contains item %d", id)
		}
	}
}

// TestGatherUnitStartBlockedNoQueryWithoutEligibleWorkItems checks no
// historical span query runs when no current-lifecycle direct work item
// qualifies.
func TestGatherUnitStartBlockedNoQueryWithoutEligibleWorkItems(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 12, 13, 14, 15, 0, time.UTC)
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	t0 := now.Add(-time.Hour)
	db, led, _, svc := newGatherService(t, now)
	led.putItem(ledger.Item{ID: 40, Project: 1, Kind: ledger.KindUnit, Title: "started without work", Status: ledger.EventStarted})
	led.putEvents(40,
		ledger.EventRecord{ID: 1, Item: 40, Event: ledger.EventCreated, At: t0},
		ledger.EventRecord{ID: 2, Item: 40, Event: ledger.EventStarted, At: t0.Add(time.Minute)},
	)
	led.putItem(ledger.Item{ID: 41, Project: 1, Kind: ledger.KindUnit, Title: "dispatched without work", Status: ledger.EventDispatched, StepStartedAt: t0.Add(time.Minute)})
	led.putEvents(41,
		ledger.EventRecord{ID: 3, Item: 41, Event: ledger.EventCreated, At: t0},
		ledger.EventRecord{ID: 4, Item: 41, Event: ledger.EventDispatched, At: t0.Add(time.Minute)},
	)
	led.putItem(ledger.Item{ID: 42, Parent: 40, Project: 1, Kind: ledger.KindTask, Title: "non-work child", Status: ledger.EventStarted})
	led.putEvents(42, ledger.EventRecord{ID: 5, Item: 42, Event: ledger.EventCreated, At: t0.Add(2 * time.Minute)})

	in, _, _ := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now})
	calls := gatherCallsByMethod(led.calls, "BlockedSpans")
	if len(calls) != 1 || calls[0].Item != 41 || !calls[0].Since.Equal(t0.Add(time.Minute)) {
		t.Fatalf("BlockedSpans calls = %+v, want only existing open unit 41 call", calls)
	}
	if len(in.Blocked) != 0 {
		t.Errorf("Blocked = %+v, want empty", in.Blocked)
	}
}

// TestGatherUnitStartBlockedError checks a historical span query error fails gather.
func TestGatherUnitStartBlockedError(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 13, 14, 15, 16, 0, time.UTC)
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	t0 := now.Add(-time.Hour)
	sentinel := errors.New("historical blocked spans failure")
	db, led, _, svc := newGatherService(t, now)
	led.putItem(ledger.Item{ID: 50, Project: 1, Kind: ledger.KindUnit, Title: "started unit", Status: ledger.EventStarted})
	led.putEvents(50,
		ledger.EventRecord{ID: 1, Item: 50, Event: ledger.EventCreated, At: t0},
		ledger.EventRecord{ID: 2, Item: 50, Event: ledger.EventStarted, At: t0.Add(time.Minute)},
	)
	led.putItem(ledger.Item{ID: 51, Parent: 50, Project: 1, Kind: ledger.KindWorkItem, Title: "started work", Status: ledger.EventStarted})
	led.putEvents(51,
		ledger.EventRecord{ID: 3, Item: 51, Event: ledger.EventCreated, At: t0.Add(2 * time.Minute)},
		ledger.EventRecord{ID: 4, Item: 51, Event: ledger.EventStarted, At: t0.Add(3 * time.Minute)},
	)
	led.failOn("BlockedSpans", sentinel)
	_, _, err := gatherTry(t, db, svc, gatherRequest{Project: project, Now: now})
	if !errors.Is(err, sentinel) {
		t.Fatalf("gather error = %v, want wrapped %v", err, sentinel)
	}
}

// TestGatherUnitStartBlockedScopeExcludes checks other projects and work items
// from an earlier unit lifecycle are not read.
func TestGatherUnitStartBlockedScopeExcludes(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 1, 14, 15, 16, 17, 0, time.UTC)
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	t0 := now.Add(-2 * time.Hour)
	reopenAt := t0.Add(2 * time.Minute)
	db, led, ext, svc := newGatherService(t, now)
	ext.putProject(external.Project{ID: 2, Name: "example/other"})
	led.putItem(ledger.Item{ID: 60, Project: 1, Kind: ledger.KindUnit, Title: "restarted unit", Status: ledger.EventStarted})
	led.putEvents(60,
		ledger.EventRecord{ID: 1, Item: 60, Event: ledger.EventCreated, At: t0},
		ledger.EventRecord{ID: 2, Item: 60, Event: ledger.EventWithdrawn, At: t0.Add(time.Minute)},
		ledger.EventRecord{ID: 3, Item: 60, Event: ledger.EventReopened, At: reopenAt},
		ledger.EventRecord{ID: 4, Item: 60, Event: ledger.EventStarted, At: t0.Add(3 * time.Minute)},
	)
	led.putItem(ledger.Item{ID: 61, Parent: 60, Project: 1, Kind: ledger.KindWorkItem, Title: "old work", Status: ledger.EventCompleted, Ended: true, EndedAt: t0.Add(time.Minute)})
	led.putEvents(61,
		ledger.EventRecord{ID: 5, Item: 61, Event: ledger.EventCreated, At: t0.Add(30 * time.Second)},
		ledger.EventRecord{ID: 6, Item: 61, Event: ledger.EventCompleted, At: t0.Add(time.Minute)},
	)
	freshAt := reopenAt.Add(30 * time.Second)
	led.putItem(ledger.Item{ID: 62, Parent: 60, Project: 1, Kind: ledger.KindWorkItem, Title: "fresh work", Status: ledger.EventCompleted, Ended: true, EndedAt: freshAt.Add(time.Minute)})
	led.putEvents(62,
		ledger.EventRecord{ID: 7, Item: 62, Event: ledger.EventCreated, At: freshAt},
		ledger.EventRecord{ID: 8, Item: 62, Event: ledger.EventCompleted, At: freshAt.Add(time.Minute)},
	)
	led.putItem(ledger.Item{ID: 70, Project: 2, Kind: ledger.KindUnit, Title: "other unit", Status: ledger.EventStarted})
	led.putItem(ledger.Item{ID: 71, Parent: 70, Project: 2, Kind: ledger.KindWorkItem, Title: "other work", Status: ledger.EventStarted})
	led.putEvents(70, ledger.EventRecord{ID: 9, Item: 70, Event: ledger.EventCreated, At: t0})
	led.putEvents(71, ledger.EventRecord{ID: 10, Item: 71, Event: ledger.EventCreated, At: t0})

	in, _, tx := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now})
	gatherAssertSameTx(t, tx, led, ext)
	calls := gatherCallsByMethod(led.calls, "BlockedSpans")
	if len(calls) != 1 || calls[0].Item != 62 || !calls[0].Since.Equal(freshAt) {
		t.Fatalf("BlockedSpans calls = %+v, want only fresh work item 62 since %v", calls, freshAt)
	}
	if len(in.Blocked) != 0 {
		t.Errorf("Blocked = %+v, want empty without stored spans", in.Blocked)
	}
}

// TestGatherUnitStartBlockedMergesExistingSpans checks historical spans merge
// with existing open-item spans without dropping or duplicating them.
func TestGatherUnitStartBlockedMergesExistingSpans(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 2, 15, 16, 17, 18, 0, time.UTC)
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	t0 := now.Add(-time.Hour)
	db, led, _, svc := newGatherService(t, now)
	unitAt := t0.Add(10 * time.Minute)
	existingAt := t0.Add(20 * time.Minute)
	createdAt := t0.Add(5 * time.Minute)
	spanA := ledger.Span{From: t0.Add(6 * time.Minute), To: t0.Add(8 * time.Minute)}
	spanB := ledger.Span{From: t0.Add(9 * time.Minute)}
	led.putItem(ledger.Item{ID: 80, Project: 1, Kind: ledger.KindUnit, Title: "unit", Status: ledger.EventDispatched, StepStartedAt: unitAt})
	led.putEvents(80,
		ledger.EventRecord{ID: 1, Item: 80, Event: ledger.EventCreated, At: t0},
		ledger.EventRecord{ID: 2, Item: 80, Event: ledger.EventDispatched, At: unitAt},
	)
	led.putItem(ledger.Item{ID: 81, Parent: 80, Project: 1, Kind: ledger.KindWorkItem, Title: "work", Status: ledger.EventCreated, StepStartedAt: existingAt})
	led.putEvents(81,
		ledger.EventRecord{ID: 3, Item: 81, Event: ledger.EventCreated, At: createdAt},
	)
	stub := &gatherBlockedSpansStub{
		fakeLedger: led,
		fn: func(id ledger.ItemID, since time.Time) ([]ledger.Span, error) {
			if id == 81 && since.Equal(existingAt) {
				return []ledger.Span{spanA}, nil
			}
			if id == 81 && since.Equal(createdAt) {
				return []ledger.Span{spanA, spanB}, nil
			}
			return nil, nil
		},
	}
	svc.ledger = stub
	in, _, _ := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now})
	want := []ledger.Span{spanA, spanB}
	if got := in.Blocked[81][ledger.StepStart]; !slices.Equal(got, want) {
		t.Errorf("Blocked[81][start] = %+v, want %+v", got, want)
	}
	calls := gatherCallsByMethod(led.calls, "BlockedSpans")
	if len(calls) != 3 || calls[0].Item != 80 || calls[1].Item != 81 || !calls[1].Since.Equal(existingAt) ||
		calls[2].Item != 81 || !calls[2].Since.Equal(createdAt) {
		t.Errorf("BlockedSpans calls = %+v, want existing 80/81 then historical 81", calls)
	}
}

// TestGatherOtherProjectChildren checks that direct children of unfinished
// cross-project task and unit dependency targets are loaded with their events.
func TestGatherOtherProjectChildren(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 2, 3, 4, 5, 0, time.UTC)
	old := now.Add(-2 * time.Hour)
	db, led, ext, svc := newGatherService(t, now)
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	other := external.Project{ID: 2, Name: "example/lib", Target: "main"}
	third := external.Project{ID: 3, Name: "example/tool", Target: "main"}
	ext.putProject(project)
	ext.putProject(other)
	ext.putProject(third)
	ext.putFacts(project.ID, external.Facts{ReadAt: map[external.Source]time.Time{
		external.SourceGitHub: now, external.SourceRemote: now, external.SourceClone: now,
	}})

	items := []ledger.Item{
		{ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "local waiter", Status: ledger.EventCreated},
		{ID: 11, Project: 1, Kind: ledger.KindUnit, Title: "local target", Status: ledger.EventCreated},
		{ID: 20, Project: 2, Kind: ledger.KindTask, Title: "other task", Status: ledger.EventCreated},
		{ID: 21, Project: 2, Kind: ledger.KindUnit, Parent: 20, Title: "other landed unit", Status: ledger.EventLanded, Ended: true, EndedAt: old},
		{ID: 22, Project: 2, Kind: ledger.KindUnit, Parent: 20, Title: "other open unit", Status: ledger.EventCreated},
		{ID: 23, Project: 2, Kind: ledger.KindWorkItem, Parent: 22, Title: "unreferenced grandchild", Status: ledger.EventCreated},
		{ID: 30, Project: 2, Kind: ledger.KindUnit, Title: "other unit", Status: ledger.EventCreated},
		{ID: 31, Project: 2, Kind: ledger.KindWorkItem, Parent: 30, Title: "other work started", Status: ledger.EventStarted},
		{ID: 32, Project: 2, Kind: ledger.KindWorkItem, Parent: 30, Title: "other work created", Status: ledger.EventCreated},
		{ID: 40, Project: 2, Kind: ledger.KindWorkItem, Parent: 41, Title: "other work target", Status: ledger.EventCreated},
		{ID: 41, Project: 2, Kind: ledger.KindUnit, Title: "parent of work target", Status: ledger.EventCreated},
		{ID: 42, Project: 2, Kind: ledger.KindWorkItem, Parent: 41, Title: "unreferenced sibling", Status: ledger.EventCreated},
		{ID: 50, Project: 2, Kind: ledger.KindTask, Title: "other ended task", Status: ledger.EventCompleted, Ended: true, EndedAt: old},
		{ID: 51, Project: 2, Kind: ledger.KindUnit, Parent: 50, Title: "child of ended task", Status: ledger.EventLanded, Ended: true, EndedAt: old},
		{ID: 60, Project: 3, Kind: ledger.KindTask, Title: "third task", Status: ledger.EventCreated},
	}
	for _, item := range items {
		led.putItem(item)
	}
	led.putEvents(10, ledger.EventRecord{ID: 1, Item: 10, Event: ledger.EventCreated, At: old})
	led.putEvents(11, ledger.EventRecord{ID: 2, Item: 11, Event: ledger.EventCreated, At: old})
	var eventID ledger.EventID = 10
	eventFor := func(id ledger.ItemID, event ledger.Event) {
		eventID++
		led.putEvents(id, ledger.EventRecord{ID: eventID, Item: id, Event: event, At: old})
	}
	eventFor(20, ledger.EventCreated)
	eventFor(21, ledger.EventLanded)
	eventFor(22, ledger.EventCreated)
	eventFor(23, ledger.EventCreated)
	eventFor(30, ledger.EventCreated)
	eventFor(31, ledger.EventStarted)
	eventFor(32, ledger.EventCreated)
	eventFor(40, ledger.EventCreated)
	eventFor(41, ledger.EventCreated)
	eventFor(42, ledger.EventCreated)
	eventFor(50, ledger.EventCompleted)
	eventFor(51, ledger.EventLanded)
	eventFor(60, ledger.EventCreated)

	led.putDeps(10,
		ledger.Dependency{On: 20, Until: ledger.EventCompleted, Blocks: ledger.StepStart},
		ledger.Dependency{On: 20, Until: ledger.EventStarted, Blocks: ledger.StepStart},
		ledger.Dependency{On: 30, Until: ledger.EventLanded, Blocks: ledger.StepStart},
		ledger.Dependency{On: 40, Until: ledger.EventCompleted, Blocks: ledger.StepStart},
		ledger.Dependency{On: 50, Until: ledger.EventCompleted, Blocks: ledger.StepStart},
		ledger.Dependency{On: 60, Until: ledger.EventCompleted, Blocks: ledger.StepStart},
	)
	led.putDeps(11, ledger.Dependency{On: 11, Until: ledger.EventCompleted, Blocks: ledger.StepStart})

	in, _, tx := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now})
	wantOthers := []ledger.ItemID{20, 21, 22, 30, 31, 32, 40, 41, 50, 60}
	var gotOthers []ledger.ItemID
	for id := range in.Others {
		gotOthers = append(gotOthers, id)
	}
	slices.Sort(gotOthers)
	if !slices.Equal(gotOthers, wantOthers) {
		t.Errorf("Others = %v, want %v", gotOthers, wantOthers)
	}
	for _, id := range wantOthers {
		if _, ok := in.Others[id]; !ok {
			t.Errorf("Others missing %d", id)
		}
		if len(in.Events[id]) != 1 {
			t.Errorf("Events[%d] = %+v, want one loaded event", id, in.Events[id])
		}
	}
	for _, id := range []ledger.ItemID{23, 42, 51} {
		if _, ok := in.Others[id]; ok {
			t.Errorf("Others unexpectedly includes unreferenced item %d", id)
		}
		if len(in.Events[id]) != 0 {
			t.Errorf("Events[%d] = %+v, want none for unreferenced item", id, in.Events[id])
		}
	}
	if want := map[external.ProjectID]string{2: "example/lib", 3: "example/tool"}; !reflect.DeepEqual(in.Names, want) {
		t.Errorf("Names = %v, want %v", in.Names, want)
	}
	var listFilters []ledger.Filter
	for _, call := range gatherCallsByMethod(led.calls, "List") {
		listFilters = append(listFilters, call.Filter)
	}
	wantFilters := []ledger.Filter{
		{Project: 1},
		{Project: 2, Parent: 20},
		{Project: 2, Parent: 30},
		{Project: 3, Parent: 60},
	}
	if !reflect.DeepEqual(listFilters, wantFilters) {
		t.Errorf("List filters = %+v, want %+v", listFilters, wantFilters)
	}
	gatherAssertSameTx(t, tx, led, ext)
}

type gatherOtherChildrenFailLedger struct {
	*fakeLedger
	err error
}

func (l *gatherOtherChildrenFailLedger) List(tx *gorm.DB, filter ledger.Filter) ([]ledger.Item, error) {
	if filter.Parent != 0 {
		return nil, l.err
	}
	return l.fakeLedger.List(tx, filter)
}

// TestGatherOtherProjectChildrenError checks a child lookup failure fails gather.
func TestGatherOtherProjectChildrenError(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 3, 4, 5, 6, 0, time.UTC)
	sentinel := errors.New("child list failure")
	db, led, ext, svc := newGatherService(t, now)
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	other := external.Project{ID: 2, Name: "example/lib", Target: "main"}
	ext.putProject(project)
	ext.putProject(other)
	ext.putFacts(project.ID, external.Facts{ReadAt: map[external.Source]time.Time{
		external.SourceGitHub: now, external.SourceRemote: now, external.SourceClone: now,
	}})
	led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventCreated})
	led.putItem(ledger.Item{ID: 20, Project: 2, Kind: ledger.KindTask, Status: ledger.EventCreated})
	led.putEvents(10, ledger.EventRecord{ID: 1, Item: 10, Event: ledger.EventCreated, At: now})
	led.putDeps(10, ledger.Dependency{On: 20, Until: ledger.EventCompleted, Blocks: ledger.StepStart})
	svc.ledger = &gatherOtherChildrenFailLedger{fakeLedger: led, err: sentinel}
	if _, _, err := gatherTry(t, db, svc, gatherRequest{Project: project, Now: now}); !errors.Is(err, sentinel) {
		t.Fatalf("gather error = %v, want %v", err, sentinel)
	}
}

// TestGatherOtherProjectTaskCloseoutInput checks a gathered cross-project task
// snapshot feeds the task-closeout advisory.
func TestGatherOtherProjectTaskCloseoutInput(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 4, 5, 6, 7, 0, time.UTC)
	old := now.Add(-2 * time.Hour)
	db, led, ext, svc := newGatherService(t, now)
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	other := external.Project{ID: 2, Name: "example/lib", Target: "main"}
	ext.putProject(project)
	ext.putProject(other)
	ext.putFacts(project.ID, external.Facts{ReadAt: map[external.Source]time.Time{
		external.SourceGitHub: now, external.SourceRemote: now, external.SourceClone: now,
	}})
	led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "waiter one", Status: ledger.EventCreated})
	led.putItem(ledger.Item{ID: 11, Project: 1, Kind: ledger.KindUnit, Title: "waiter two", Status: ledger.EventCreated})
	led.putItem(ledger.Item{ID: 20, Project: 2, Kind: ledger.KindTask, Title: "other task", Status: ledger.EventCreated})
	led.putItem(ledger.Item{ID: 21, Project: 2, Kind: ledger.KindUnit, Parent: 20, Title: "other landed", Status: ledger.EventLanded, Ended: true, EndedAt: now.Add(-2 * time.Hour)})
	led.putItem(ledger.Item{ID: 22, Project: 2, Kind: ledger.KindUnit, Parent: 20, Title: "other completed", Status: ledger.EventCompleted, Ended: true, EndedAt: now.Add(-90 * time.Minute)})
	led.putEvents(10, ledger.EventRecord{ID: 1, Item: 10, Event: ledger.EventCreated, At: old})
	led.putEvents(11, ledger.EventRecord{ID: 2, Item: 11, Event: ledger.EventCreated, At: old})
	led.putEvents(20, ledger.EventRecord{ID: 3, Item: 20, Event: ledger.EventCreated, At: old})
	led.putEvents(21, ledger.EventRecord{ID: 4, Item: 21, Event: ledger.EventLanded, At: now.Add(-2 * time.Hour)})
	led.putEvents(22, ledger.EventRecord{ID: 5, Item: 22, Event: ledger.EventCompleted, At: now.Add(-90 * time.Minute)})
	for _, id := range []ledger.ItemID{10, 11} {
		deps := []ledger.Dependency{{On: 20, Until: ledger.EventCompleted, Blocks: ledger.StepStart}}
		led.putDeps(id, deps...)
		led.putBlocking(id, &ledger.Blocking{Step: ledger.StepStart, Dependencies: deps, Since: old})
	}
	rulesValue := advisoryRules(advCloseoutDefault)
	in, _, _ := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now, Rules: rulesValue})
	j := judgeAdvisories(in, newJudgeIndex(in))
	cand := advCandidateByKey(t, j, KindTaskCloseoutGate, "task/20")
	if cand.Project != 1 || cand.Item != 0 {
		t.Errorf("candidate = %+v, want local project-wide task-20 advisory", cand)
	}
	for _, want := range []string{"example/lib", "other task", "unit:21:4", "unit:22:5"} {
		if !strings.Contains(cand.Text, want) && !strings.Contains(cand.Basis, want) {
			t.Errorf("candidate missing %q: text %q basis %q", want, cand.Text, cand.Basis)
		}
	}
}

// TestGatherAgentLinks checks gather reads the project's active agent links once, in the shared transaction, and puts them in the judge input.
func TestGatherAgentLinks(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 9, 10, 11, 12, 13, 0, time.UTC)
	db, led, ext, svc := newGatherService(t, now)
	req := gatherConfigureAllCalls(led, ext, now)
	links := []ledger.AgentLink{
		{ID: 1, Project: req.Project.ID, Item: 10, Kind: ledger.LinkAgent, Ref: "a1b2c3"},
		{ID: 2, Project: req.Project.ID, Item: 10, Kind: ledger.LinkAgent, Ref: "a4d5e6"},
	}
	led.putAgentLinks(req.Project.ID, links...)

	in, _, tx := gatherRunTx(t, db, svc, req)

	calls := gatherCallsByMethod(led.calls, "AgentLinks")
	if len(calls) != 1 {
		t.Fatalf("AgentLinks calls = %+v, want exactly one", calls)
	}
	if calls[0].Tx != tx {
		t.Error("AgentLinks used a different transaction")
	}
	wantFilter := ledger.LinkFilter{Project: req.Project.ID, Kind: ledger.LinkAgent, Active: true}
	if !reflect.DeepEqual(calls[0].LinkFilter, wantFilter) {
		t.Errorf("AgentLinks filter = %+v, want %+v", calls[0].LinkFilter, wantFilter)
	}
	if !slices.Equal(in.AgentLinks, links) {
		t.Errorf("AgentLinks = %+v, want %+v", in.AgentLinks, links)
	}
}
