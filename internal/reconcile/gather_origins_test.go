package reconcile

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/reconcile/rules"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

func gatherOriginFacts(issues ...external.Issue) external.Facts {
	return external.Facts{
		Issues: issues,
		ReadAt: map[external.Source]time.Time{
			external.SourceGitHub: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
		},
	}
}

// TestGatherOriginCandidateBoundary checks the origin boundary, candidate
// filters and that Origins and Traces are skipped when no candidates remain.
func TestGatherOriginCandidateBoundary(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 10, 11, 12, 13, 14, 0, time.UTC)
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}

	t.Run("strictly greater than origins from", func(t *testing.T) {
		t.Parallel()
		db, led, ext, svc := newGatherService(t, now)
		for _, id := range []ledger.ItemID{99, 100, 101, 102} {
			led.putItem(ledger.Item{
				ID:      id,
				Project: project.ID,
				Kind:    ledger.KindUnit,
				Issue:   1,
				Title:   fmt.Sprintf("Bug unit %d", id),
				Status:  ledger.EventCreated,
			})
		}
		led.putOriginsFrom(100)
		ext.putFacts(project.ID, gatherOriginFacts(external.Issue{Number: 1, Type: "Bug"}))

		in, _, tx := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now})
		if in.OriginsFrom != 100 {
			t.Errorf("OriginsFrom = %d, want 100", in.OriginsFrom)
		}
		originsCalls := gatherCallsByMethod(led.calls, "Origins")
		if len(originsCalls) != 1 || !slices.Equal(originsCalls[0].Items, []ledger.ItemID{101, 102}) {
			t.Errorf("Origins calls = %+v, want [101 102]", originsCalls)
		}
		tracesCalls := gatherCallsByMethod(led.calls, "Traces")
		if len(tracesCalls) != 1 || !slices.Equal(tracesCalls[0].Items, []ledger.ItemID{101, 102}) {
			t.Errorf("Traces calls = %+v, want [101 102]", tracesCalls)
		}
		gatherAssertSameTx(t, tx, led, ext)
	})

	t.Run("kind issue and snapshot filters", func(t *testing.T) {
		t.Parallel()
		db, led, ext, svc := newGatherService(t, now)
		for _, item := range []ledger.Item{
			{ID: 110, Project: project.ID, Kind: ledger.KindTask, Issue: 1, Title: "task with bug issue", Status: ledger.EventCreated},
			{ID: 111, Project: project.ID, Kind: ledger.KindWorkItem, Issue: 1, Title: "work item with bug issue", Status: ledger.EventCreated},
			{ID: 112, Project: project.ID, Kind: ledger.KindUnit, Issue: 2, Title: "task type issue", Status: ledger.EventCreated},
			{ID: 113, Project: project.ID, Kind: ledger.KindUnit, Issue: 0, Title: "no issue", Status: ledger.EventCreated},
			{ID: 114, Project: project.ID, Kind: ledger.KindUnit, Issue: 3, Title: "missing snapshot", Status: ledger.EventCreated},
			{ID: 115, Project: project.ID, Kind: ledger.KindUnit, Issue: 4, Title: "bug fix", Status: ledger.EventCreated},
			{ID: 116, Project: project.ID, Kind: ledger.KindUnit, Issue: 5, Title: "lowercase bug", Status: ledger.EventCreated},
			{ID: 117, Project: project.ID, Kind: ledger.KindUnit, Issue: 1, Title: "another bug fix", Status: ledger.EventCreated},
		} {
			led.putItem(item)
		}
		led.putOriginsFrom(100)
		ext.putFacts(project.ID, gatherOriginFacts(
			external.Issue{Number: 1, Type: "Bug"},
			external.Issue{Number: 2, Type: "Task"},
			external.Issue{Number: 4, Type: "Bug"},
			external.Issue{Number: 5, Type: "bug"},
		))

		_, _, _ = gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now})
		originsCalls := gatherCallsByMethod(led.calls, "Origins")
		if len(originsCalls) != 1 || !slices.Equal(originsCalls[0].Items, []ledger.ItemID{115, 117}) {
			t.Errorf("Origins calls = %+v, want [115 117]", originsCalls)
		}
		tracesCalls := gatherCallsByMethod(led.calls, "Traces")
		if len(tracesCalls) != 1 || !slices.Equal(tracesCalls[0].Items, []ledger.ItemID{115, 117}) {
			t.Errorf("Traces calls = %+v, want [115 117]", tracesCalls)
		}
	})

	t.Run("no candidates after boundary skips origins and traces", func(t *testing.T) {
		t.Parallel()
		db, led, ext, svc := newGatherService(t, now)
		for _, id := range []ledger.ItemID{99, 100} {
			led.putItem(ledger.Item{
				ID:      id,
				Project: project.ID,
				Kind:    ledger.KindUnit,
				Issue:   1,
				Title:   "old bug",
				Status:  ledger.EventCreated,
			})
		}
		led.putOriginsFrom(100)
		ext.putFacts(project.ID, gatherOriginFacts(external.Issue{Number: 1, Type: "Bug"}))

		in, _, _ := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now})
		if in.OriginsFrom != 100 {
			t.Errorf("OriginsFrom = %d, want 100", in.OriginsFrom)
		}
		if calls := gatherCallsByMethod(led.calls, "OriginsFrom"); len(calls) != 1 {
			t.Errorf("OriginsFrom calls = %+v, want one", calls)
		}
		if calls := gatherCallsByMethod(led.calls, "Origins"); len(calls) != 0 {
			t.Errorf("Origins calls = %+v, want none", calls)
		}
		if calls := gatherCallsByMethod(led.calls, "Traces"); len(calls) != 0 {
			t.Errorf("Traces calls = %+v, want none", calls)
		}
		if len(in.Origins) != 0 || len(in.Traces) != 0 {
			t.Errorf("Origins = %v Traces = %v, want empty", in.Origins, in.Traces)
		}
	})

	t.Run("non bug candidates skip origins and traces", func(t *testing.T) {
		t.Parallel()
		db, led, ext, svc := newGatherService(t, now)
		led.putItem(ledger.Item{
			ID:      120,
			Project: project.ID,
			Kind:    ledger.KindUnit,
			Issue:   2,
			Title:   "task unit",
			Status:  ledger.EventCreated,
		})
		led.putOriginsFrom(100)
		ext.putFacts(project.ID, gatherOriginFacts(external.Issue{Number: 2, Type: "Task"}))

		_, _, _ = gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now})
		if calls := gatherCallsByMethod(led.calls, "OriginsFrom"); len(calls) != 1 {
			t.Errorf("OriginsFrom calls = %+v, want one", calls)
		}
		if calls := gatherCallsByMethod(led.calls, "Origins"); len(calls) != 0 {
			t.Errorf("Origins calls = %+v, want none", calls)
		}
		if calls := gatherCallsByMethod(led.calls, "Traces"); len(calls) != 0 {
			t.Errorf("Traces calls = %+v, want none", calls)
		}
	})
}

// TestGatherOriginResults checks Origins and Traces results for candidate units
// are stored in the judge input and exclude non-candidates.
func TestGatherOriginResults(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 10, 11, 12, 13, 14, 0, time.UTC)
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	db, led, ext, svc := newGatherService(t, now)
	for _, id := range []ledger.ItemID{99, 101, 102} {
		led.putItem(ledger.Item{
			ID:      id,
			Project: project.ID,
			Kind:    ledger.KindUnit,
			Issue:   1,
			Title:   "bug fix",
			Status:  ledger.EventCreated,
		})
	}
	for _, id := range []ledger.ItemID{12, 18} {
		led.putItem(ledger.Item{
			ID:      id,
			Project: project.ID,
			Kind:    ledger.KindUnit,
			Issue:   0,
			Title:   "helper unit",
			Status:  ledger.EventCompleted,
		})
	}
	led.putOriginsFrom(100)
	ext.putFacts(project.ID, gatherOriginFacts(external.Issue{Number: 1, Type: "Bug"}))

	originAt := time.Date(2026, 9, 1, 2, 3, 4, 5, time.UTC)
	tracedAt := time.Date(2026, 9, 2, 3, 4, 5, 6, time.UTC)
	origin101 := ledger.DefectOrigin{Item: 101, Items: []ledger.ItemID{18}, At: originAt}
	origin102 := ledger.DefectOrigin{Item: 102, Unknown: "logs incomplete", At: originAt.Add(time.Minute)}
	trace99 := ledger.OriginTrace{Event: 500, Item: 99, Current: true, State: ledger.TraceReady, TracedAt: tracedAt}
	trace101 := ledger.OriginTrace{
		Event: 501, Item: 101, Current: true, State: ledger.TraceReady, TracedAt: tracedAt,
		Lines: []ledger.TraceLine{{Fix: "1d0abcd", Commit: "77e1234", Unit: 12, Lines: 6}},
	}
	trace102 := ledger.OriginTrace{Event: 502, Item: 102, Current: true, State: ledger.TracePending, TracedAt: tracedAt}
	led.putOrigin(99, ledger.DefectOrigin{Item: 99, Items: []ledger.ItemID{17}, At: originAt})
	led.putOrigin(101, origin101)
	led.putOrigin(102, origin102)
	led.putTraces(99, trace99)
	led.putTraces(101, trace101)
	led.putTraces(102, trace102)

	in, _, tx := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now})
	if in.OriginsFrom != 100 {
		t.Errorf("OriginsFrom = %d, want 100", in.OriginsFrom)
	}
	wantOrigins := map[ledger.ItemID]ledger.DefectOrigin{101: origin101, 102: origin102}
	if !reflect.DeepEqual(in.Origins, wantOrigins) {
		t.Errorf("Origins = %+v, want %+v", in.Origins, wantOrigins)
	}
	wantTraces := map[ledger.ItemID][]ledger.OriginTrace{
		101: {trace101},
		102: {trace102},
	}
	if !reflect.DeepEqual(in.Traces, wantTraces) {
		t.Errorf("Traces = %+v, want %+v", in.Traces, wantTraces)
	}
	gatherAssertSameTx(t, tx, led, ext)
}

// TestGatherOriginReadErrors checks a failure in any origin read fails gather
// and check without changing the database.
func TestGatherOriginReadErrors(t *testing.T) {
	t.Parallel()

	now := checkBase
	sentinel := errors.New("origin stand-in failure")
	for _, method := range []string{"OriginsFrom", "Origins", "Traces"} {
		t.Run(method+" gather", func(t *testing.T) {
			t.Parallel()
			project := external.Project{ID: 1, Name: "example/app", Target: "main"}
			db, led, ext, svc := newGatherService(t, now)
			led.putOriginsFrom(10)
			led.putItem(ledger.Item{ID: 11, Project: project.ID, Kind: ledger.KindUnit, Issue: 1, Title: "Bug fix", Status: ledger.EventCreated})
			ext.putFacts(project.ID, gatherOriginFacts(external.Issue{Number: 1, Type: "Bug"}))
			led.failOn(method, sentinel)

			_, _, err := gatherTry(t, db, svc, gatherRequest{Project: project, Now: now})
			if !errors.Is(err, sentinel) {
				t.Fatalf("gather error = %v, want wrapped stand-in failure", err)
			}
		})

		t.Run(method+" check", func(t *testing.T) {
			t.Parallel()
			f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 20 * time.Minute})
			f.addProject(1, "example/app")
			f.led.putOwners(1, 101)
			f.led.putOriginsFrom(10)
			f.led.putItem(ledger.Item{ID: 11, Project: 1, Kind: ledger.KindUnit, Issue: 1, Title: "Bug fix", Status: ledger.EventCreated, Owner: 101})
			f.ext.putFacts(1, gatherOriginFacts(external.Issue{Number: 1, Type: "Bug", Open: true, Title: "Bug fix"}))
			raised := now.Add(-time.Minute)
			seed := anomalyRow{
				ProjectID: 1,
				Kind:      KindIssueLeftOpen,
				Key:       "item/77",
				ItemID:    itemIDPointer(77),
				Since:     raised,
				Text:      "seed",
				Tell:      listTestTell(t, rules.RoleOwner),
				Basis:     listTestBasis(t, ""),
				RaisedAt:  &raised,
			}
			if err := f.db.Create(&seed).Error; err != nil {
				t.Fatalf("insert seed anomaly: %v", err)
			}
			f.led.failOn(method, sentinel)
			before := dbtest.Dump(t, f.db)

			err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)})
			if !errors.Is(err, sentinel) {
				t.Fatalf("check error = %v, want wrapped stand-in failure", err)
			}
			if after := dbtest.Dump(t, f.db); after != before {
				t.Errorf("database changed after failed check:\nbefore: %s\nafter:  %s", before, after)
			}
			if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
				t.Errorf("notices after failed check = %+v, want none", notices)
			}
		})
	}
}

// TestGatherOriginOtherProjects checks referenced units of other projects are
// loaded into Others and Names and named in the conflict text.
func TestGatherOriginOtherProjects(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 10, 11, 12, 13, 14, 0, time.UTC)
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	db, led, ext, svc := newGatherService(t, now)
	ext.putProject(project)
	ext.putProject(external.Project{ID: 2, Name: "example/lib", Target: "main"})

	items := []ledger.Item{
		{ID: 75, Project: 1, Kind: ledger.KindUnit, Issue: 65, Title: "Fix export rounding", Status: ledger.EventSubmitted, Owner: 101},
		{ID: 18, Project: 1, Kind: ledger.KindUnit, Issue: 47, Title: "Old export path", Status: ledger.EventCompleted},
		{ID: 12, Project: 1, Kind: ledger.KindUnit, Issue: 41, Title: "Rounding helper", Status: ledger.EventCompleted},
		{ID: 19, Project: 2, Kind: ledger.KindUnit, Issue: 48, Title: "Shared helper", Status: ledger.EventCompleted},
		{ID: 21, Project: 2, Kind: ledger.KindUnit, Issue: 49, Title: "Writer helper", Status: ledger.EventCompleted},
		{ID: 22, Project: 2, Kind: ledger.KindUnit, Issue: 50, Title: "Unreferenced helper", Status: ledger.EventCompleted},
	}
	for _, item := range items {
		led.putItem(item)
	}
	led.putOriginsFrom(10)
	originAt := time.Date(2026, 9, 3, 4, 5, 6, 789012345, time.UTC)
	tracedAt := time.Date(2026, 9, 4, 5, 6, 7, 890123456, time.UTC)
	led.putOrigin(75, ledger.DefectOrigin{Item: 75, Items: []ledger.ItemID{19}, At: originAt})
	led.putTraces(75, ledger.OriginTrace{
		Event: 501, Item: 75, Current: true, State: ledger.TraceReady, TracedAt: tracedAt,
		Lines: []ledger.TraceLine{
			{Fix: "1d0abcd", Commit: "77e1234", Unit: 12, Lines: 6},
			{Fix: "1d0abcd", Commit: "99a0000", Unit: 21, Lines: 2},
			{Fix: "1d0abcd", Commit: "0000000", Unit: 0, Lines: 5},
		},
	})
	ext.putFacts(1, gatherOriginFacts(external.Issue{Number: 65, Title: "Fix export rounding", Open: true, Type: "Bug"}))

	in, _, tx := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now})
	wantOthers := map[ledger.ItemID]ledger.Item{
		19: items[3],
		21: items[4],
	}
	if !reflect.DeepEqual(in.Others, wantOthers) {
		t.Errorf("Others = %+v, want %+v", in.Others, wantOthers)
	}
	wantNames := map[external.ProjectID]string{2: "example/lib"}
	if !reflect.DeepEqual(in.Names, wantNames) {
		t.Errorf("Names = %v, want %v", in.Names, wantNames)
	}
	if got := gatherCallItems(led.calls, "Events"); !slices.Equal(got, []ledger.ItemID{19, 21}) {
		t.Errorf("Events items = %v, want [19 21]", got)
	}
	gatherAssertSameTx(t, tx, led, ext)

	j := judgeOrigins(in, newJudgeIndex(in))
	if len(j.Frozen) != 0 {
		t.Fatalf("Frozen = %+v, want none", j.Frozen)
	}
	c := jfFindCandidate(t, j, KindOriginConflict, "item/75")
	wantText := "Unit 75 (example/app#65 Fix export rounding): introduced by Unit 19 (example/lib#48 Shared helper); " +
		"code trace of fix 1d0abcd: 6 lines from 77e1234 of Unit 12 (example/app#41 Rounding helper), " +
		"2 lines from 99a0000 of Unit 21 (example/lib#49 Writer helper)"
	if c.Text != wantText {
		t.Errorf("Text = %q, want %q", c.Text, wantText)
	}
}

// TestCheckOriginScheduledAndImmediate checks a scheduled check watches all
// bug-fix units while an immediate check only processes its task scope.
func TestCheckOriginScheduledAndImmediate(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 20 * time.Minute})
	f.addProject(1, "example/app")
	f.led.putOwners(1, 101)
	f.led.putOriginsFrom(10)
	for _, item := range []ledger.Item{
		{ID: 10, Project: 1, Kind: ledger.KindTask, Title: "task ten", Status: ledger.EventCompleted, Ended: true, EndedAt: now.Add(-time.Hour), Owner: 101},
		{ID: 20, Project: 1, Kind: ledger.KindTask, Title: "task twenty", Status: ledger.EventCompleted, Ended: true, EndedAt: now.Add(-time.Hour), Owner: 102},
		{ID: 11, Parent: 10, Project: 1, Kind: ledger.KindUnit, Issue: 1, Title: "Fix export rounding", Status: ledger.EventSubmitted, Owner: 101},
		{ID: 21, Parent: 20, Project: 1, Kind: ledger.KindUnit, Issue: 2, Title: "Fix import encoding", Status: ledger.EventStarted, Owner: 102},
		{ID: 31, Project: 1, Kind: ledger.KindUnit, Issue: 3, Title: "Fix date parsing", Status: ledger.EventSubmitted, Owner: 103},
		{ID: 12, Project: 1, Kind: ledger.KindUnit, Issue: 41, Title: "Rounding helper", Status: ledger.EventCompleted},
		{ID: 18, Project: 1, Kind: ledger.KindUnit, Issue: 47, Title: "Old export path", Status: ledger.EventCompleted},
	} {
		f.led.putItem(item)
	}
	f.ext.putFacts(1, external.Facts{
		Issues: []external.Issue{
			{Number: 1, Title: "Fix export rounding", Open: true, Type: "Bug"},
			{Number: 2, Title: "Fix import encoding", Open: true, Type: "Bug"},
			{Number: 3, Title: "Fix date parsing", Open: true, Type: "Bug"},
		},
		ReadAt: checkReadAt(now.Add(-time.Minute)),
	})
	r := checkEmptyRules(t)

	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: r}); err != nil {
		t.Fatalf("scheduled check: %v", err)
	}
	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 3 {
		t.Fatalf("scheduled anomalies = %d, want 3: %+v", len(rows), rows)
	}
	before := make(map[ledger.ItemID]anomalyRow, len(rows))
	for _, row := range rows {
		if row.Kind != KindOriginUnrecorded {
			t.Errorf("scheduled anomaly kind = %q key = %q, want origin-unrecorded", row.Kind, row.Key)
		}
		if row.RaisedAt != nil || row.NotifiedAt != nil {
			t.Errorf("scheduled watching row = %+v, want unraised and unnotified", row)
		}
		if !row.Since.Equal(now) {
			t.Errorf("scheduled watching row since = %v, want %v", row.Since, now)
		}
		before[row.itemID()] = row
	}
	for _, item := range []ledger.ItemID{11, 21, 31} {
		if _, ok := before[item]; !ok {
			t.Errorf("scheduled anomalies missing item %d: %+v", item, rows)
		}
	}
	if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
		t.Fatalf("scheduled notices = %+v, want none", notices)
	}

	originAt := now.Add(-30 * time.Minute)
	tracedAt := now.Add(-20 * time.Minute)
	f.led.putOrigin(11, ledger.DefectOrigin{Item: 11, Items: []ledger.ItemID{18}, At: originAt})
	f.led.putTraces(11, ledger.OriginTrace{
		Event: 501, Item: 11, Current: true, State: ledger.TraceReady, TracedAt: tracedAt,
		Lines: []ledger.TraceLine{{Fix: "1d0abcd", Commit: "77e1234", Unit: 12, Lines: 6}},
	})

	secondNow := now.Add(time.Minute)
	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: secondNow, Rules: r, Task: 10}); err != nil {
		t.Fatalf("immediate check: %v", err)
	}
	rows = loadCheckAnomalies(t, f.db)
	if len(rows) != 3 {
		t.Fatalf("anomalies after immediate = %d, want 3: %+v", len(rows), rows)
	}
	var conflict anomalyRow
	var conflictFound bool
	kept := make(map[ledger.ItemID]anomalyRow)
	for _, row := range rows {
		if row.Kind == KindOriginConflict {
			conflict = row
			conflictFound = true
			continue
		}
		kept[row.itemID()] = row
	}
	if !conflictFound {
		t.Fatalf("anomalies after immediate = %+v, want origin-conflict", rows)
	}
	if conflict.ItemID == nil || conflict.itemID() != 11 || conflict.Key != "item/11" || conflict.RaisedAt == nil || !conflict.RaisedAt.Equal(secondNow) || conflict.NotifiedAt == nil || !conflict.NotifiedAt.Equal(secondNow) {
		t.Errorf("conflict row = %+v, want raised and notified at %v for item 11", conflict, secondNow)
	}
	wantText := "Unit 11 (example/app#1 Fix export rounding): introduced by Unit 18 (example/app#47 Old export path); " +
		"code trace of fix 1d0abcd: 6 lines from 77e1234 of Unit 12 (example/app#41 Rounding helper)"
	if conflict.Text != wantText {
		t.Errorf("conflict Text = %q, want %q", conflict.Text, wantText)
	}
	for _, item := range []ledger.ItemID{21, 31} {
		row, ok := kept[item]
		if !ok {
			t.Errorf("out-of-scope row for item %d disappeared: %+v", item, rows)
			continue
		}
		if !reflect.DeepEqual(row, before[item]) {
			t.Errorf("out-of-scope row for item %d changed:\nbefore: %+v\nafter:  %+v", item, before[item], row)
		}
	}
	notices := loadStandInNotices(t, f.db)
	if len(notices) != 1 {
		t.Fatalf("immediate notices = %+v, want one", notices)
	}
	if notices[0].Event != notify.EventAnomaly || notices[0].ItemID != 11 || !slices.Equal(noticeRowRecipients(t, notices[0]), []session.SessionID{101}) {
		t.Errorf("immediate notice = event %q item %d recipients %v, want anomaly item 11 to owner 101",
			notices[0].Event, notices[0].ItemID, noticeRowRecipients(t, notices[0]))
	}
}

// TestCheckOriginGithubUnreadable checks unreadable github freezes the origin
// kinds and leaves existing anomaly rows unchanged.
func TestCheckOriginGithubUnreadable(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 20 * time.Minute})
	f.addProject(1, "example/app")
	f.led.putOwners(1, 101)
	f.led.putOriginsFrom(10)
	for _, item := range []ledger.Item{
		{ID: 73, Project: 1, Kind: ledger.KindUnit, Issue: 67, Title: "Fix date parsing", Status: ledger.EventSubmitted, Owner: 101},
		{ID: 74, Project: 1, Kind: ledger.KindUnit, Issue: 66, Title: "Fix import encoding", Status: ledger.EventSubmitted, Owner: 101},
		{ID: 75, Project: 1, Kind: ledger.KindUnit, Issue: 65, Title: "Fix export rounding", Status: ledger.EventSubmitted, Owner: 101},
		{ID: 18, Project: 1, Kind: ledger.KindUnit, Issue: 47, Title: "Old export path", Status: ledger.EventCompleted},
		{ID: 12, Project: 1, Kind: ledger.KindUnit, Issue: 41, Title: "Rounding helper", Status: ledger.EventCompleted},
	} {
		f.led.putItem(item)
	}
	f.led.putEvents(73,
		ledger.EventRecord{ID: 730, Item: 73, Event: ledger.EventCreated, ChangesStatus: true, At: now.Add(-40 * time.Minute)},
		ledger.EventRecord{ID: 731, Item: 73, Event: ledger.EventSubmitted, ChangesStatus: true, At: now.Add(-10 * time.Minute)},
	)
	f.led.putOrigin(73, ledger.DefectOrigin{Item: 73, Unknown: "logs incomplete", At: now.Add(-30 * time.Minute)})
	f.led.putOrigin(74, ledger.DefectOrigin{Item: 74, Items: []ledger.ItemID{18}, At: now.Add(-30 * time.Minute)})
	f.led.putTraces(74, ledger.OriginTrace{
		Event: 501, Item: 74, Current: true, State: ledger.TraceReady, TracedAt: now.Add(-20 * time.Minute),
		Lines: []ledger.TraceLine{{Fix: "1d0abcd", Commit: "77e1234", Unit: 12, Lines: 6}},
	})
	f.ext.putFacts(1, external.Facts{
		Issues: []external.Issue{
			{Number: 65, Title: "Fix export rounding", Open: true, Type: "Bug"},
			{Number: 66, Title: "Fix import encoding", Open: true, Type: "Bug"},
			{Number: 67, Title: "Fix date parsing", Open: true, Type: "Bug"},
		},
		ReadAt: map[external.Source]time.Time{
			external.SourceRemote: now.Add(-time.Minute),
			external.SourceClone:  now.Add(-time.Minute),
		},
	})

	raised := now.Add(-5 * time.Minute)
	notified := now.Add(-4 * time.Minute)
	tell := listTestTell(t, rules.RoleOwner)
	for _, row := range []anomalyRow{
		{
			ProjectID: 1, Kind: KindOriginUnknown, Key: "item/73", ItemID: itemIDPointer(73),
			Since: now.Add(-10 * time.Minute), Text: "old unknown text", Tell: tell,
			Basis: listTestBasis(t, "unknown:old"), RaisedAt: &raised, NotifiedAt: &notified,
		},
		{
			ProjectID: 1, Kind: KindOriginConflict, Key: "item/74", ItemID: itemIDPointer(74),
			Since: now.Add(-10 * time.Minute), Text: "old conflict text", Tell: tell,
			Basis: listTestBasis(t, "old-conflict-basis"), RaisedAt: &raised, NotifiedAt: &notified,
		},
		{
			ProjectID: 1, Kind: KindOriginUnrecorded, Key: "item/75", ItemID: itemIDPointer(75),
			Since: now.Add(-10 * time.Minute), Text: "old unrecorded text", Tell: tell,
			Basis: listTestBasis(t, ""), RaisedAt: &raised, NotifiedAt: &notified,
		},
	} {
		if err := f.db.Create(&row).Error; err != nil {
			t.Fatalf("insert origin anomaly %s: %v", row.Key, err)
		}
	}
	before := loadCheckAnomalies(t, f.db)

	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)}); err != nil {
		t.Fatalf("check: %v", err)
	}
	after := loadCheckAnomalies(t, f.db)
	if !reflect.DeepEqual(after, before) {
		t.Errorf("origin anomalies changed while frozen:\nbefore: %+v\nafter:  %+v", before, after)
	}
	if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
		t.Errorf("notices while frozen = %+v, want none", notices)
	}
	for _, method := range []string{"Origins", "Traces"} {
		calls := gatherCallsByMethod(f.led.calls, method)
		if len(calls) != 2 {
			t.Errorf("%s calls while frozen = %+v, want two prepare passes", method, calls)
			continue
		}
		for _, call := range calls {
			if !slices.Equal(call.Items, []ledger.ItemID{73, 74, 75}) {
				t.Errorf("%s call items = %v, want [73 74 75]", method, call.Items)
			}
		}
	}
}

// TestGatherOriginEmptyIssues checks OriginsFrom is called even when the issue
// snapshot is empty, and a failure there still fails gather.
func TestGatherOriginEmptyIssues(t *testing.T) {
	t.Parallel()

	project := external.Project{ID: 1, Name: "example/app", Target: "main"}

	t.Run("empty issues reads origins from", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, 10, 11, 12, 13, 14, 0, time.UTC)
		db, led, ext, svc := newGatherService(t, now)
		led.putItem(ledger.Item{
			ID:      130,
			Project: project.ID,
			Kind:    ledger.KindUnit,
			Issue:   1,
			Title:   "bug unit",
			Status:  ledger.EventCreated,
		})
		led.putOriginsFrom(100)
		ext.putFacts(project.ID, gatherOriginFacts())

		in, _, _ := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now})
		if calls := gatherCallsByMethod(led.calls, "OriginsFrom"); len(calls) != 1 {
			t.Errorf("OriginsFrom calls = %+v, want one", calls)
		}
		if in.OriginsFrom != 100 {
			t.Errorf("OriginsFrom = %d, want 100", in.OriginsFrom)
		}
		if calls := gatherCallsByMethod(led.calls, "Origins"); len(calls) != 0 {
			t.Errorf("Origins calls = %+v, want none", calls)
		}
	})

	t.Run("empty issues origins from failure", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, 10, 11, 12, 13, 14, 0, time.UTC)
		sentinel := errors.New("origins from stand-in failure")
		db, led, ext, svc := newGatherService(t, now)
		led.putItem(ledger.Item{
			ID:      131,
			Project: project.ID,
			Kind:    ledger.KindUnit,
			Issue:   1,
			Title:   "bug unit",
			Status:  ledger.EventCreated,
		})
		led.putOriginsFrom(100)
		ext.putFacts(project.ID, gatherOriginFacts())
		led.failOn("OriginsFrom", sentinel)

		_, _, err := gatherTry(t, db, svc, gatherRequest{Project: project, Now: now})
		if !errors.Is(err, sentinel) {
			t.Fatalf("gather error = %v, want wrapped stand-in failure", err)
		}
		if calls := gatherCallsByMethod(led.calls, "OriginsFrom"); len(calls) != 1 {
			t.Errorf("OriginsFrom calls = %+v, want one", calls)
		}
	})
}
