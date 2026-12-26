package reconcile

import (
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

func cpRuleSet(rs ...rules.Content) *rules.Rules {
	if rs == nil {
		rs = []rules.Content{}
	}
	return &rules.Rules{Content: rs}
}

func cpBaselinePosition(t *testing.T, db *gorm.DB) (positionRow, bool) {
	t.Helper()
	var rows []positionRow
	if err := db.Where("name = ? AND project_id = ?", positionNameContent, 0).Find(&rows).Error; err != nil {
		t.Fatalf("load content position: %v", err)
	}
	if len(rows) == 0 {
		return positionRow{}, false
	}
	return rows[0], true
}

func cpExternalMethodCount(ext *fakeExternal, method string) int {
	ext.mu.Lock()
	defer ext.mu.Unlock()
	count := 0
	for _, call := range ext.calls {
		if call.Method == method {
			count++
		}
	}
	return count
}

func cpUpdateEvent(t *testing.T, led *fakeLedger, item ledger.ItemID, id ledger.EventID, mutate func(*ledger.EventRecord)) {
	t.Helper()
	led.mu.Lock()
	defer led.mu.Unlock()
	events := led.events[item]
	for i := range events {
		if events[i].ID == id {
			mutate(&events[i])
			led.events[item] = events
			return
		}
	}
	t.Fatalf("event %d not found on item %d", id, item)
}

func cpAppendEvents(led *fakeLedger, item ledger.ItemID, events ...ledger.EventRecord) {
	led.mu.Lock()
	defer led.mu.Unlock()
	led.events[item] = append(led.events[item], events...)
}

func cpDropEvent(t *testing.T, led *fakeLedger, item ledger.ItemID, id ledger.EventID) {
	t.Helper()
	led.mu.Lock()
	defer led.mu.Unlock()
	events := led.events[item]
	out := events[:0]
	found := false
	for _, event := range events {
		if event.ID == id {
			found = true
			continue
		}
		out = append(out, event)
	}
	if !found {
		t.Fatalf("event %d not found on item %d", id, item)
	}
	led.events[item] = out
}

func cpContentRows(rows []anomalyRow) []anomalyRow {
	out := make([]anomalyRow, 0, len(rows))
	for _, row := range rows {
		if row.Kind == KindContentIncorrect {
			out = append(out, row)
		}
	}
	return out
}

func cpContentRowByKey(t *testing.T, rows []anomalyRow, key string) anomalyRow {
	t.Helper()
	for _, row := range rows {
		if row.Key == key {
			return row
		}
	}
	t.Fatalf("no content anomaly with key %q in %+v", key, rows)
	return anomalyRow{}
}

// TestContentBaselineCheck checks the content baseline position across checks,
// content rule changes, restarts, write failures and immediate checks.
func TestContentBaselineCheck(t *testing.T) {
	t.Parallel()

	t.Run("first check records max across projects and checks only newer events", func(t *testing.T) {
		t.Parallel()
		now := checkBase
		f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 0})
		f.addProject(1, "example/app")
		f.addProject(2, "example/other")
		f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
		f.led.putOwners(1, 1)
		f.led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "unit ten", Status: ledger.EventStarted, Owner: 1})
		f.led.putEvents(10,
			ledger.EventRecord{ID: 10, Item: 10, Event: ledger.EventCreated, By: 1, ChangesStatus: true, At: now.Add(-3 * time.Hour)},
			ledger.EventRecord{ID: 20, Item: 10, Event: ledger.EventSubmitted, By: 1, At: now.Add(-2 * time.Hour)},
		)
		f.led.putItem(ledger.Item{ID: 20, Project: 2, Kind: ledger.KindUnit, Title: "other unit", Status: ledger.EventStarted, Owner: 2})
		f.led.putEvents(20, ledger.EventRecord{ID: 50, Item: 20, Event: ledger.EventSubmitted, By: 2, At: now.Add(-time.Hour)})

		r := cpRuleSet(rules.Content{Event: ledger.EventSubmitted, Require: []string{"reason"}, Tell: []rules.Role{rules.RoleOwner}})
		req := checkRequest{Project: 1, Now: now, Rules: r}
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("first check: %v", err)
		}
		if rows := cpContentRows(loadCheckAnomalies(t, f.db)); len(rows) != 0 {
			t.Fatalf("content anomalies on first check = %+v, want none", rows)
		}
		pos, ok := cpBaselinePosition(t, f.db)
		if !ok {
			t.Fatal("content baseline position missing after first check")
		}
		if pos.Seq != 50 || pos.ProjectID != 0 || pos.At != nil {
			t.Errorf("content baseline = %+v, want seq 50 with zero project and no time", pos)
		}
		if got := cpExternalMethodCount(f.ext, "List"); got != 1 {
			t.Errorf("external.List calls after first check = %d, want 1", got)
		}

		cpAppendEvents(f.led, 10, ledger.EventRecord{
			ID: 60, Item: 10, Event: ledger.EventSubmitted, By: 1, At: now.Add(-time.Minute),
		})
		later := now.Add(time.Minute)
		req.Now = later
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("second check: %v", err)
		}
		rows := cpContentRows(loadCheckAnomalies(t, f.db))
		if len(rows) != 1 || rows[0].Key != "event/60" {
			t.Fatalf("content anomalies after newer event = %+v, want event/60 only", rows)
		}
		if rows[0].RaisedAt == nil || !rows[0].RaisedAt.Equal(later) {
			t.Errorf("event/60 raised at %v, want %v", rows[0].RaisedAt, later)
		}
		if pos, ok := cpBaselinePosition(t, f.db); !ok || pos.Seq != 50 {
			t.Errorf("content baseline after second check = %+v (present=%v), want seq 50", pos, ok)
		}
		if got := cpExternalMethodCount(f.ext, "List"); got != 1 {
			t.Errorf("external.List calls after second check = %d, want 1", got)
		}
	})

	t.Run("content removed readded and restarted keeps the baseline", func(t *testing.T) {
		t.Parallel()
		now := checkBase
		f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 0})
		f.addProject(1, "example/app")
		f.addProject(2, "example/other")
		f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
		f.led.putOwners(1, 1)
		f.led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "unit ten", Status: ledger.EventStarted, Owner: 1})
		f.led.putEvents(10, ledger.EventRecord{ID: 20, Item: 10, Event: ledger.EventSubmitted, By: 1, At: now.Add(-2 * time.Hour)})
		f.led.putItem(ledger.Item{ID: 20, Project: 2, Kind: ledger.KindUnit, Title: "other unit", Status: ledger.EventStarted, Owner: 2})
		f.led.putEvents(20, ledger.EventRecord{ID: 40, Item: 20, Event: ledger.EventSubmitted, By: 2, At: now.Add(-time.Hour)})

		r := cpRuleSet(rules.Content{Event: ledger.EventSubmitted, Require: []string{"reason"}, Tell: []rules.Role{rules.RoleOwner}})
		req := checkRequest{Project: 1, Now: now, Rules: r}
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("content check: %v", err)
		}
		if pos, ok := cpBaselinePosition(t, f.db); !ok || pos.Seq != 40 {
			t.Fatalf("content baseline = %+v (present=%v), want seq 40", pos, ok)
		}
		listsBefore := cpExternalMethodCount(f.ext, "List")

		f.led.putChanges(ledger.Change{Seq: 3, Project: 1, Item: 10, Kind: ledger.ChangeEvent})
		later := now.Add(time.Minute)
		req.Now = later
		req.Rules = checkEmptyRules(t)
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("check without content key: %v", err)
		}
		if pos, ok := checkFlowPosition(t, f.db, 1); !ok || pos.Seq != 3 {
			t.Errorf("flow position after check without content key = %+v (present=%v), want seq 3", pos, ok)
		}
		if pos, ok := cpBaselinePosition(t, f.db); !ok || pos.Seq != 40 {
			t.Errorf("content baseline after removing content key = %+v (present=%v), want seq 40", pos, ok)
		}
		if got := cpExternalMethodCount(f.ext, "List"); got != listsBefore {
			t.Errorf("external.List calls without content key = %d, want %d", got, listsBefore)
		}

		cpAppendEvents(f.led, 10, ledger.EventRecord{
			ID: 60, Item: 10, Event: ledger.EventSubmitted, By: 1, At: now.Add(-30 * time.Minute),
		})
		later = later.Add(time.Minute)
		req.Now = later
		req.Rules = r
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("check after re-adding content key: %v", err)
		}
		rows := cpContentRows(loadCheckAnomalies(t, f.db))
		if len(rows) != 1 || rows[0].Key != "event/60" {
			t.Fatalf("content anomalies after re-adding content key = %+v, want event/60 only", rows)
		}
		if pos, ok := cpBaselinePosition(t, f.db); !ok || pos.Seq != 40 {
			t.Errorf("content baseline after re-adding content key = %+v (present=%v), want seq 40", pos, ok)
		}
		if got := cpExternalMethodCount(f.ext, "List"); got != listsBefore {
			t.Errorf("external.List calls after re-adding content key = %d, want %d", got, listsBefore)
		}

		later = later.Add(time.Minute)
		restarted := newService(f.db, f.ext, f.led, newFakeSessions(), Options{Clock: testclock.New(later), Interval: time.Minute, Grace: 0})
		restarted.notifier = f.notifier
		cpAppendEvents(f.led, 10, ledger.EventRecord{
			ID: 70, Item: 10, Event: ledger.EventSubmitted, By: 1, At: later.Add(-time.Second),
		})
		if err := restarted.check(t.Context(), checkRequest{Project: 1, Now: later, Rules: r}); err != nil {
			t.Fatalf("check after restart: %v", err)
		}
		rows = cpContentRows(loadCheckAnomalies(t, f.db))
		if len(rows) != 2 || cpContentRowByKey(t, rows, "event/60").ID == 0 || cpContentRowByKey(t, rows, "event/70").ID == 0 {
			t.Fatalf("content anomalies after restart = %+v, want event/60 and event/70", rows)
		}
		if pos, ok := cpBaselinePosition(t, f.db); !ok || pos.Seq != 40 {
			t.Errorf("content baseline after restart = %+v (present=%v), want seq 40", pos, ok)
		}
		if got := cpExternalMethodCount(f.ext, "List"); got != listsBefore {
			t.Errorf("external.List calls after restart = %d, want %d", got, listsBefore)
		}
	})

	t.Run("rules without content advance flow and write no baseline", func(t *testing.T) {
		t.Parallel()
		now := checkBase
		f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 0})
		f.addProject(1, "example/app")
		f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
		f.led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "unit ten", Status: ledger.EventStarted, Owner: 1})
		f.led.putEvents(10, ledger.EventRecord{ID: 10, Item: 10, Event: ledger.EventCreated, By: 1, At: now.Add(-time.Hour)})
		f.led.putChanges(ledger.Change{Seq: 4, Project: 1, Item: 10, Kind: ledger.ChangeEvent})

		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)}); err != nil {
			t.Fatalf("check without content key: %v", err)
		}
		if pos, ok := cpBaselinePosition(t, f.db); ok {
			t.Errorf("content baseline written without content key: %+v", pos)
		}
		if pos, ok := checkFlowPosition(t, f.db, 1); !ok || pos.Seq != 4 {
			t.Errorf("flow position = %+v (present=%v), want seq 4", pos, ok)
		}
		if got := cpExternalMethodCount(f.ext, "List"); got != 0 {
			t.Errorf("external.List calls without content key = %d, want 0", got)
		}
	})

	t.Run("failed write after baseline insert rolls back the baseline", func(t *testing.T) {
		t.Parallel()
		now := checkBase
		fault := dbtest.NewWriteFault()
		faultModule := core.Module{Name: "test-content-baseline-fault", Resources: []any{fault.Plugin()}}
		db := dbtest.Open(t, Module(Options{}), standInNoticeTableModule(t), faultModule)
		f := newCheckFixtureOnDB(t, db, now, Options{Interval: time.Minute, Grace: 0})
		f.addProject(1, "example/app")
		f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
		f.led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "unit ten", Status: ledger.EventStarted, Owner: 1})
		f.led.putEvents(10, ledger.EventRecord{ID: 10, Item: 10, Event: ledger.EventCreated, By: 1, At: now.Add(-time.Hour)})
		r := cpRuleSet(rules.Content{Event: ledger.EventCreated, Require: []string{"reason"}, Tell: []rules.Role{rules.RoleOwner}})
		req := checkRequest{Project: 1, Now: now, Rules: r}

		fault.Arm(2)
		err := f.svc.check(t.Context(), req)
		if !errors.Is(err, dbtest.ErrInjected) {
			t.Fatalf("check error = %v, want injected write failure", err)
		}
		if !fault.Fired() {
			t.Fatal("write fault did not fire")
		}
		if pos, ok := cpBaselinePosition(t, f.db); ok {
			t.Errorf("content baseline after failed check = %+v, want absent", pos)
		}
		if pos, ok := checkFlowPosition(t, f.db, 1); ok {
			t.Errorf("flow position after failed check = %+v, want absent", pos)
		}
	})

	t.Run("immediate check records baseline without flow position", func(t *testing.T) {
		t.Parallel()
		now := checkBase
		f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 0})
		f.addProject(1, "example/app")
		f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
		f.led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindTask, Title: "task ten", Status: ledger.EventCompleted, Ended: true, EndedAt: now.Add(-time.Hour), Owner: 1})
		f.led.putEvents(10, ledger.EventRecord{ID: 5, Item: 10, Event: ledger.EventCompleted, At: now.Add(-time.Hour)})
		f.led.putItem(ledger.Item{ID: 11, Parent: 10, Project: 1, Kind: ledger.KindUnit, Title: "unit eleven", Status: ledger.EventStarted, Owner: 1})
		f.led.putEvents(11, ledger.EventRecord{ID: 12, Item: 11, Event: ledger.EventCreated, By: 1, At: now.Add(-time.Hour)})

		r := cpRuleSet(rules.Content{Event: ledger.EventSubmitted, Require: []string{"reason"}, Tell: []rules.Role{rules.RoleOwner}})
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: r, Task: 10}); err != nil {
			t.Fatalf("immediate check: %v", err)
		}
		if pos, ok := cpBaselinePosition(t, f.db); !ok || pos.Seq != 12 {
			t.Errorf("content baseline after immediate check = %+v (present=%v), want seq 12", pos, ok)
		}
		if pos, ok := checkFlowPosition(t, f.db, 1); ok {
			t.Errorf("flow position after immediate check = %+v, want absent", pos)
		}
	})
}

// TestContentBaselineGather checks baseline lookups, errors, and content size gathering.
func TestContentBaselineGather(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 8, 9, 10, 11, 12, 0, time.UTC)
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	other := external.Project{ID: 2, Name: "example/other", Target: "main"}
	r := cpRuleSet(rules.Content{Event: ledger.EventSubmitted, Require: []string{"reason"}, Tell: []rules.Role{rules.RoleOwner}})

	newFixture := func(t *testing.T) (*gorm.DB, *fakeLedger, *fakeExternal, *service) {
		t.Helper()
		db, led, ext, svc := newGatherService(t, now)
		ext.putProject(project)
		ext.putProject(other)
		led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventStarted})
		led.putItem(ledger.Item{ID: 20, Project: 2, Kind: ledger.KindUnit, Status: ledger.EventStarted})
		led.putEvents(10,
			ledger.EventRecord{ID: 10, Item: 10, Event: ledger.EventCreated, By: 1},
			ledger.EventRecord{ID: 20, Item: 10, Event: ledger.EventSubmitted, By: 1},
		)
		led.putEvents(20,
			ledger.EventRecord{ID: 30, Item: 20, Event: ledger.EventCreated, By: 2},
			ledger.EventRecord{ID: 50, Item: 20, Event: ledger.EventSubmitted, By: 2},
		)
		return db, led, ext, svc
	}

	t.Run("first content gather scans each registered project", func(t *testing.T) {
		t.Parallel()
		db, led, ext, svc := newFixture(t)
		in, _, tx := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now, Rules: r})
		if in.ContentBaseline != 50 {
			t.Errorf("ContentBaseline = %d, want 50", in.ContentBaseline)
		}
		if got := cpExternalMethodCount(ext, "List"); got != 1 {
			t.Errorf("external.List calls = %d, want 1", got)
		}
		eventsCalls := gatherCallsByMethod(led.calls, "EventsSince")
		sawOther := false
		for _, call := range eventsCalls {
			if call.Project == 2 {
				sawOther = true
			}
		}
		if !sawOther {
			t.Errorf("EventsSince calls = %+v, want project 2 baseline scan", eventsCalls)
		}
		gatherAssertSameTx(t, tx, led, ext)

		if err := db.Create(&positionRow{Name: positionNameContent, ProjectID: 0, Seq: 7}).Error; err != nil {
			t.Fatalf("insert content position: %v", err)
		}
		in, _, _ = gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now, Rules: r})
		if in.ContentBaseline != 7 {
			t.Errorf("ContentBaseline with saved position = %d, want 7", in.ContentBaseline)
		}
		if got := cpExternalMethodCount(ext, "List"); got != 1 {
			t.Errorf("external.List calls after saved position = %d, want 1", got)
		}
	})

	t.Run("no content section or no content key skips baseline scan", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			rules *rules.Rules
		}{
			{name: "invalid rules", rules: nil},
			{name: "no content key", rules: &rules.Rules{}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				db, _, ext, svc := newFixture(t)
				in, _, _ := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now, Rules: tc.rules})
				if in.ContentBaseline != 0 {
					t.Errorf("ContentBaseline = %d, want 0", in.ContentBaseline)
				}
				if got := cpExternalMethodCount(ext, "List"); got != 0 {
					t.Errorf("external.List calls = %d, want 0", got)
				}
			})
		}
	})

	t.Run("no content rules skip content size lookups", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			rules *rules.Rules
		}{
			{name: "invalid rules", rules: nil},
			{name: "no content key", rules: &rules.Rules{}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				db, led, _, svc := newFixture(t)
				in, _, _ := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now, Rules: tc.rules})
				if len(in.Sizes) != 0 {
					t.Errorf("Sizes = %+v, want empty", in.Sizes)
				}
				if got := len(gatherCallsByMethod(led.calls, "SizeOf")); got != 0 {
					t.Errorf("SizeOf calls = %d, want 0", got)
				}
				if got := len(gatherCallsByMethod(led.calls, "SizeOfMany")); got != 0 {
					t.Errorf("SizeOfMany calls = %d, want 0", got)
				}
			})
		}
	})

	t.Run("empty content list counts as present", func(t *testing.T) {
		t.Parallel()
		db, _, ext, svc := newFixture(t)
		in, _, _ := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now, Rules: cpRuleSet()})
		if in.ContentBaseline != 50 {
			t.Errorf("ContentBaseline = %d, want 50", in.ContentBaseline)
		}
		if got := cpExternalMethodCount(ext, "List"); got != 1 {
			t.Errorf("external.List calls = %d, want 1", got)
		}
	})

	t.Run("zero saved position counts as existing", func(t *testing.T) {
		t.Parallel()
		db, _, ext, svc := newFixture(t)
		if err := db.Create(&positionRow{Name: positionNameContent, ProjectID: 0, Seq: 0}).Error; err != nil {
			t.Fatalf("insert zero content position: %v", err)
		}
		in, _, _ := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now, Rules: r})
		if in.ContentBaseline != 0 {
			t.Errorf("ContentBaseline = %d, want 0", in.ContentBaseline)
		}
		if got := cpExternalMethodCount(ext, "List"); got != 0 {
			t.Errorf("external.List calls = %d, want 0", got)
		}
	})

	t.Run("list error fails gather", func(t *testing.T) {
		t.Parallel()
		sentinel := errors.New("list failure")
		db, _, ext, svc := newFixture(t)
		ext.failOn("List", sentinel)
		_, _, err := gatherTry(t, db, svc, gatherRequest{Project: project, Now: now, Rules: r})
		if !errors.Is(err, sentinel) {
			t.Fatalf("gather error = %v, want %v", err, sentinel)
		}
	})

	t.Run("gather fills sizes for checked items only", func(t *testing.T) {
		t.Parallel()
		db, led, ext, svc := newFixture(t)
		led.putItem(ledger.Item{ID: 11, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventLanded, Ended: true, EndedAt: now.Add(-time.Hour)})
		led.putEvents(11, ledger.EventRecord{ID: 101, Item: 11, Event: ledger.EventSubmitted, By: 1})
		led.putItem(ledger.Item{ID: 12, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventLanded, Ended: true, EndedAt: now.Add(-time.Hour)})
		led.putEvents(12, ledger.EventRecord{ID: 102, Item: 12, Event: ledger.EventLanded})
		led.putItem(ledger.Item{ID: 13, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventStarted})
		led.putEvents(13, ledger.EventRecord{ID: 103, Item: 13, Event: ledger.EventSubmitted, By: 1})
		led.putItem(ledger.Item{ID: 14, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventStarted})
		led.putEvents(14, ledger.EventRecord{ID: 104, Item: 14, Event: ledger.EventSubmitted, By: 1})
		led.putItem(ledger.Item{ID: 15, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventStarted})
		led.putEvents(15, ledger.EventRecord{ID: 105, Item: 15, Event: ledger.EventStarted, By: 1})
		led.putSize(101, ledger.Size{State: ledger.SizeReady})
		led.putSize(102, ledger.Size{State: ledger.SizeUnavailable})
		led.putSize(104, ledger.Size{State: ledger.SizePending})
		led.putSize(105, ledger.Size{State: ledger.SizeReady})
		if err := db.Create(&positionRow{Name: positionNameFlow, ProjectID: project.ID, Seq: 1}).Error; err != nil {
			t.Fatalf("insert flow position: %v", err)
		}
		led.putChanges(ledger.Change{Seq: 2, Project: 1, Item: 12, Kind: ledger.ChangeEvent})

		in, _, tx := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now, Rules: cpRuleSet()})
		wantSizes := map[ledger.EventID]ledger.Size{
			102: {State: ledger.SizeUnavailable},
			104: {State: ledger.SizePending},
		}
		if !reflect.DeepEqual(in.Sizes, wantSizes) {
			t.Errorf("Sizes = %+v, want %+v", in.Sizes, wantSizes)
		}
		calls := gatherCallsByMethod(led.calls, "SizeOfMany")
		if len(calls) != 1 {
			t.Fatalf("SizeOfMany calls = %d, want 1", len(calls))
		}
		if !slices.Equal(calls[0].EventIDs, []ledger.EventID{20, 102, 103, 104}) {
			t.Errorf("SizeOfMany events = %v, want [20 102 103 104]", calls[0].EventIDs)
		}
		if calls[0].Tx != tx {
			t.Errorf("SizeOfMany tx = %v, want gather transaction %v", calls[0].Tx, tx)
		}
		if got := len(gatherCallsByMethod(led.calls, "SizeOf")); got != 0 {
			t.Errorf("SizeOf calls = %d, want 0", got)
		}
		gatherAssertSameTx(t, tx, led, ext)
	})

	t.Run("content size error fails gather", func(t *testing.T) {
		t.Parallel()
		sentinel := errors.New("content size failure")
		db, led, _, svc := newFixture(t)
		svc.ledger = &partialSizeLedger{
			fakeLedger: led,
			sizes: map[ledger.EventID]ledger.Size{
				20: {State: ledger.SizeReady},
				99: {State: ledger.SizeReady},
			},
			err: sentinel,
		}
		_, _, err := gatherTry(t, db, svc, gatherRequest{Project: project, Now: now, Rules: r})
		if !errors.Is(err, sentinel) {
			t.Fatalf("gather error = %v, want %v", err, sentinel)
		}
		if wrapped := errors.Unwrap(err); wrapped == nil || errors.Unwrap(wrapped) != nil {
			t.Errorf("gather error = %v, want %v wrapped once", err, sentinel)
		}
		calls := gatherCallsByMethod(led.calls, "SizeOfMany")
		if len(calls) != 1 || !slices.Equal(calls[0].EventIDs, []ledger.EventID{20}) {
			t.Errorf("SizeOfMany calls = %+v, want one for event 20", calls)
		}
		if got := len(gatherCallsByMethod(led.calls, "SizeOf")); got != 0 {
			t.Errorf("SizeOf calls = %d, want 0", got)
		}
	})

	t.Run("content size error returns sentinel without partial sizes", func(t *testing.T) {
		t.Parallel()
		sentinel := errors.New("content size failure")
		db, led, _, svc := newGatherService(t, now)
		svc.ledger = &partialSizeLedger{
			fakeLedger: led,
			sizes: map[ledger.EventID]ledger.Size{
				20: {State: ledger.SizeReady},
				99: {State: ledger.SizeReady},
			},
			err: sentinel,
		}
		in := judgeInput{
			Rules: r,
			Items: []ledger.Item{{ID: 10, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventStarted}},
			Events: map[ledger.ItemID][]ledger.EventRecord{
				10: {
					{ID: 20, Item: 10, Event: ledger.EventSubmitted},
					{ID: 21, Item: 10, Event: ledger.EventCreated},
				},
			},
			Sizes: map[ledger.EventID]ledger.Size{},
		}
		var txUsed *gorm.DB
		err := dbtx.Read(t.Context(), db, func(tx *gorm.DB) error {
			txUsed = tx
			gotErr := svc.gatherContentSizes(tx, &in)
			if !errors.Is(gotErr, sentinel) || errors.Unwrap(gotErr) != nil {
				t.Errorf("gatherContentSizes error = %v, want unchanged %v", gotErr, sentinel)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("read transaction: %v", err)
		}
		if len(in.Sizes) != 0 {
			t.Errorf("Sizes on error = %+v, want empty", in.Sizes)
		}
		calls := gatherCallsByMethod(led.calls, "SizeOfMany")
		if len(calls) != 1 || !slices.Equal(calls[0].EventIDs, []ledger.EventID{20}) {
			t.Errorf("SizeOfMany calls = %+v, want one for event 20", calls)
		}
		if len(calls) == 1 && calls[0].Tx != txUsed {
			t.Errorf("SizeOfMany tx = %v, want gather transaction %v", calls[0].Tx, txUsed)
		}
	})
}

// TestContentRecheckTriggers checks that event corrections, size updates,
// deletions and live content anomalies put their items into Recheck.
func TestContentRecheckTriggers(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 8, 10, 9, 10, 11, 0, time.UTC)
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	db, led, _, svc := newGatherService(t, now)
	if err := db.Create(&positionRow{Name: positionNameFlow, ProjectID: project.ID, Seq: 1}).Error; err != nil {
		t.Fatalf("insert flow position: %v", err)
	}
	led.putChanges(
		ledger.Change{Seq: 2, Project: 1, Item: 20, Kind: ledger.ChangeEventCorrected},
		ledger.Change{Seq: 3, Project: 1, Item: 21, Kind: ledger.ChangeEventSized},
		ledger.Change{Seq: 4, Project: 1, Item: 22, Kind: ledger.ChangeEventDeleted},
		ledger.Change{Seq: 5, Project: 1, Item: 23, Kind: ledger.ChangeEvent},
	)
	raised := now.Add(-time.Hour)
	dismissed := now.Add(-30 * time.Minute)
	cleared := now.Add(-20 * time.Minute)
	for _, row := range []anomalyRow{
		{ProjectID: 1, Kind: KindContentIncorrect, Key: "event/30", ItemID: itemIDPointer(30), Since: raised, RaisedAt: &raised},
		{ProjectID: 1, Kind: KindContentIncorrect, Key: "event/31", ItemID: itemIDPointer(31), Since: raised, DismissedAt: &dismissed, Tell: `["owner"]`, Basis: listTestBasis(t, "missing:reason")},
		{ProjectID: 1, Kind: KindContentIncorrect, Key: "event/32", ItemID: itemIDPointer(32), Since: raised, Tell: `["owner"]`, Basis: listTestBasis(t, "missing:reason")},
		{ProjectID: 1, Kind: KindContentIncorrect, Key: "event/33", ItemID: itemIDPointer(33), Since: raised, DismissedAt: &dismissed, ClearedAt: &cleared, Tell: `["owner"]`, Basis: listTestBasis(t, "missing:reason")},
		{ProjectID: 1, Kind: KindPreviousMismatch, Key: "event/34", ItemID: itemIDPointer(34), Since: raised, RaisedAt: &raised},
		{ProjectID: 1, Kind: KindPreviousMismatch, Key: "event/35", ItemID: itemIDPointer(35), Since: raised},
		{ProjectID: 1, Kind: KindPreviousMismatch, Key: "event/36", ItemID: itemIDPointer(36), Since: raised, RaisedAt: &raised, DismissedAt: &dismissed},
		{ProjectID: 1, Kind: KindPreviousMismatch, Key: "event/37", ItemID: itemIDPointer(37), Since: raised, RaisedAt: &raised, ClearedAt: &cleared},
	} {
		gatherInsertAnomaly(t, db, row)
	}

	in, seq, _ := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now})
	if seq != 5 {
		t.Errorf("seq = %d, want 5", seq)
	}
	want := map[ledger.ItemID]bool{20: true, 21: true, 22: true, 23: true, 30: true, 31: true, 32: true, 34: true}
	if !reflect.DeepEqual(in.Recheck, want) {
		t.Errorf("Recheck = %v, want %v", in.Recheck, want)
	}
}

func cpCheckFixture(t *testing.T, now time.Time, baseline ledger.EventID) *checkFixture {
	t.Helper()
	f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 0})
	f.addProject(1, "example/app")
	f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
	f.led.putOwners(1, 1)
	if err := f.db.Create(&positionRow{Name: positionNameContent, ProjectID: 0, Seq: int64(baseline)}).Error; err != nil {
		t.Fatalf("insert content position: %v", err)
	}
	return f
}

// TestContentWorkItemRecheckParent checks changes on work items also put their
// parent units into Recheck.
func TestContentWorkItemRecheckParent(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 8, 10, 9, 10, 11, 0, time.UTC)
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	db, led, _, svc := newGatherService(t, now)
	led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventLanded, Ended: true})
	led.putItem(ledger.Item{ID: 11, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventLanded, Ended: true})
	led.putItem(ledger.Item{ID: 20, Parent: 10, Project: 1, Kind: ledger.KindWorkItem, Status: ledger.EventWithdrawn})
	led.putItem(ledger.Item{ID: 21, Parent: 11, Project: 1, Kind: ledger.KindWorkItem, Status: ledger.EventStarted})
	led.putChanges(
		ledger.Change{Seq: 1, Project: 1, Item: 20, Kind: ledger.ChangeEvent},
		ledger.Change{Seq: 2, Project: 1, Item: 21, Kind: ledger.ChangeEventDeleted},
	)

	in, seq, _ := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now})
	if seq != 2 {
		t.Errorf("seq = %d, want 2", seq)
	}
	want := map[ledger.ItemID]bool{10: true, 11: true, 20: true, 21: true}
	if !reflect.DeepEqual(in.Recheck, want) {
		t.Errorf("Recheck = %v, want %v", in.Recheck, want)
	}
}

// TestContentWorkItemCountWithdrawnUnit reproduces a unit that matched its plan
// report before the unit and all its work items were withdrawn. The later
// recheck and ContentQuality must not produce work-items findings for it.
func TestContentWorkItemCountWithdrawnUnit(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := cpCheckFixture(t, now, 5)
	f.svc.ledger = &qualityLedger{fakeLedger: f.led, deleted: make(map[ledger.EventID]bool)}
	if err := f.db.Create(&positionRow{Name: positionNameFlow, ProjectID: 1, Seq: 5}).Error; err != nil {
		t.Fatalf("insert flow position: %v", err)
	}
	f.led.putItem(ledger.Item{
		ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "withdrawn unit",
		Status: ledger.EventDispatched, Owner: 1,
	})
	f.led.putEvents(10,
		ledger.EventRecord{ID: 10, Item: 10, Event: ledger.EventCreated, By: 1, At: now.Add(-4 * time.Hour)},
		ledger.EventRecord{ID: 20, Item: 10, Event: ledger.EventDispatched, By: 1, Metrics: map[string]float64{"plan-declared-items": 2}, At: now.Add(-3 * time.Hour)},
	)
	started := func(id ledger.ItemID) ledger.Item {
		return ledger.Item{ID: id, Parent: 10, Project: 1, Kind: ledger.KindWorkItem, Status: ledger.EventStarted}
	}
	f.led.putItem(started(21))
	f.led.putItem(started(22))
	f.led.putEvents(21, ledger.EventRecord{ID: 30, Item: 21, Event: ledger.EventCreated, By: 1, At: now.Add(-3 * time.Hour)})
	f.led.putEvents(22, ledger.EventRecord{ID: 31, Item: 22, Event: ledger.EventCreated, By: 1, At: now.Add(-3 * time.Hour)})

	r := cpRuleSet()
	f.svc.setActiveRules(r)
	req := checkRequest{Project: 1, Now: now, Rules: r}
	if err := f.svc.check(t.Context(), req); err != nil {
		t.Fatalf("first check: %v", err)
	}
	if rows := cpContentRows(loadCheckAnomalies(t, f.db)); len(rows) != 0 {
		t.Fatalf("content anomalies before withdrawal = %+v, want none", rows)
	}

	f.led.putItem(ledger.Item{
		ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "withdrawn unit",
		Status: ledger.EventWithdrawn, Ended: true, EndedAt: now.Add(-time.Hour), Owner: 1,
	})
	f.led.putItem(ledger.Item{ID: 21, Parent: 10, Project: 1, Kind: ledger.KindWorkItem, Status: ledger.EventWithdrawn})
	f.led.putItem(ledger.Item{ID: 22, Parent: 10, Project: 1, Kind: ledger.KindWorkItem, Status: ledger.EventWithdrawn})
	cpAppendEvents(f.led, 10, ledger.EventRecord{ID: 50, Item: 10, Event: ledger.EventWithdrawn, By: 1, Note: "drop unit", At: now.Add(-time.Hour)})
	cpAppendEvents(f.led, 21, ledger.EventRecord{ID: 51, Item: 21, Event: ledger.EventWithdrawn, By: 1, Note: "drop one", At: now.Add(-time.Hour)})
	cpAppendEvents(f.led, 22, ledger.EventRecord{ID: 52, Item: 22, Event: ledger.EventWithdrawn, By: 1, Note: "drop two", At: now.Add(-time.Hour)})
	f.led.putChanges(
		ledger.Change{Seq: 6, Project: 1, Item: 10, Kind: ledger.ChangeEvent},
		ledger.Change{Seq: 7, Project: 1, Item: 21, Kind: ledger.ChangeEvent},
		ledger.Change{Seq: 8, Project: 1, Item: 22, Kind: ledger.ChangeEvent},
	)
	req.Now = now.Add(time.Minute)
	if err := f.svc.check(t.Context(), req); err != nil {
		t.Fatalf("second check: %v", err)
	}
	if rows := cpContentRows(loadCheckAnomalies(t, f.db)); len(rows) != 0 {
		t.Fatalf("content anomalies after withdrawal = %+v, want none", rows)
	}
	quality, err := f.svc.ContentQuality(f.db, 1, now.Add(-10*time.Hour))
	if err != nil {
		t.Fatalf("ContentQuality: %v", err)
	}
	if quality.Required != 0 || quality.Mismatched != 0 {
		t.Errorf("ContentQuality = %+v, want no Required or Mismatched from the withdrawn unit", quality)
	}
}

// TestContentWorkItemCountEndedUnitRecheck checks work item changes recheck an
// ended unit without raising a work-items finding, while active unit rechecks
// still raise it and other content checks on rechecked ended units remain.
func TestContentWorkItemCountEndedUnitRecheck(t *testing.T) {
	t.Parallel()

	started := func(id ledger.ItemID) ledger.Item {
		return ledger.Item{ID: id, Parent: 10, Project: 1, Kind: ledger.KindWorkItem, Status: ledger.EventStarted}
	}
	type workItemChange struct {
		name     string
		declared float64
		initial  func(f *checkFixture)
		after    func(t *testing.T, f *checkFixture) ledger.Change
	}
	cases := []workItemChange{
		{
			name:     "created work item",
			declared: 2,
			initial: func(f *checkFixture) {
				f.led.putItem(started(21))
				f.led.putItem(started(22))
			},
			after: func(_ *testing.T, f *checkFixture) ledger.Change {
				f.led.putItem(started(23))
				return ledger.Change{Seq: 6, Project: 1, Item: 23, Kind: ledger.ChangeEvent}
			},
		},
		{
			name:     "withdrawn work item",
			declared: 3,
			initial: func(f *checkFixture) {
				f.led.putItem(started(21))
				f.led.putItem(started(22))
				f.led.putItem(started(23))
			},
			after: func(_ *testing.T, f *checkFixture) ledger.Change {
				f.led.putItem(ledger.Item{ID: 23, Parent: 10, Project: 1, Kind: ledger.KindWorkItem, Status: ledger.EventWithdrawn})
				return ledger.Change{Seq: 6, Project: 1, Item: 23, Kind: ledger.ChangeEvent}
			},
		},
		{
			name:     "reopened work item",
			declared: 2,
			initial: func(f *checkFixture) {
				f.led.putItem(started(21))
				f.led.putItem(started(22))
				f.led.putItem(ledger.Item{ID: 23, Parent: 10, Project: 1, Kind: ledger.KindWorkItem, Status: ledger.EventWithdrawn})
			},
			after: func(_ *testing.T, f *checkFixture) ledger.Change {
				f.led.putItem(ledger.Item{ID: 23, Parent: 10, Project: 1, Kind: ledger.KindWorkItem, Status: ledger.EventReopened})
				return ledger.Change{Seq: 6, Project: 1, Item: 23, Kind: ledger.ChangeEvent}
			},
		},
		{
			name:     "deleted withdrawal event",
			declared: 2,
			initial: func(f *checkFixture) {
				f.led.putItem(started(21))
				f.led.putItem(started(22))
				f.led.putItem(ledger.Item{ID: 23, Parent: 10, Project: 1, Kind: ledger.KindWorkItem, Status: ledger.EventWithdrawn})
				f.led.putEvents(23,
					ledger.EventRecord{ID: 71, Item: 23, Event: ledger.EventCreated, By: 1},
					ledger.EventRecord{ID: 72, Item: 23, Event: ledger.EventWithdrawn, By: 1, Note: "drop"},
				)
			},
			after: func(t *testing.T, f *checkFixture) ledger.Change {
				t.Helper()
				f.led.putItem(ledger.Item{ID: 23, Parent: 10, Project: 1, Kind: ledger.KindWorkItem, Status: ledger.EventCreated})
				cpDropEvent(t, f.led, 23, 72)
				return ledger.Change{Seq: 6, Project: 1, Item: 23, Kind: ledger.ChangeEventDeleted, Ref: 72}
			},
		},
	}
	newFixture := func(t *testing.T, status ledger.Event, ended bool, tc workItemChange) (*checkFixture, checkRequest) {
		t.Helper()
		now := checkBase
		f := cpCheckFixture(t, now, 5)
		f.svc.ledger = &qualityLedger{fakeLedger: f.led, deleted: make(map[ledger.EventID]bool)}
		if err := f.db.Create(&positionRow{Name: positionNameFlow, ProjectID: 1, Seq: 5}).Error; err != nil {
			t.Fatalf("insert flow position: %v", err)
		}
		events := []ledger.EventRecord{
			{ID: 10, Item: 10, Event: ledger.EventCreated, By: 1, At: now.Add(-4 * time.Hour)},
			{ID: 20, Item: 10, Event: ledger.EventDispatched, By: 1, Metrics: map[string]float64{"plan-declared-items": tc.declared}, At: now.Add(-3 * time.Hour)},
		}
		if ended {
			end := ledger.EventRecord{ID: 50, Item: 10, Event: status, At: now.Add(-time.Hour)}
			switch status {
			case ledger.EventLanded:
				end.Base = "base"
			case ledger.EventCompleted:
				end.Note = "done"
			case ledger.EventWithdrawn:
				end.Note = "withdrawn"
			}
			events = append(events,
				ledger.EventRecord{ID: 30, Item: 10, Event: ledger.EventSubmitted, By: 1, Commit: "sub", Base: "base", At: now.Add(-2 * time.Hour)},
				ledger.EventRecord{ID: 40, Item: 10, Event: ledger.EventApproved, By: 1, Reason: "ok", At: now.Add(-90 * time.Minute)},
				end,
			)
			f.led.putItem(ledger.Item{
				ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "ended unit",
				Status: status, Ended: true, EndedAt: now.Add(-time.Hour), Owner: 1,
			})
		} else {
			events = append(events, ledger.EventRecord{ID: 30, Item: 10, Event: ledger.EventStarted, By: 1, At: now.Add(-time.Hour)})
			f.led.putItem(ledger.Item{
				ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "active unit",
				Status: ledger.EventStarted, Owner: 1,
			})
		}
		f.led.putEvents(10, events...)
		tc.initial(f)
		r := cpRuleSet()
		f.svc.setActiveRules(r)
		return f, checkRequest{Project: 1, Now: now, Rules: r}
	}

	for _, status := range []ledger.Event{ledger.EventLanded, ledger.EventCompleted, ledger.EventWithdrawn} {
		status := status
		for _, tc := range cases {
			tc := tc
			t.Run("ended "+string(status)+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				f, req := newFixture(t, status, true, tc)
				if err := f.svc.check(t.Context(), req); err != nil {
					t.Fatalf("first check: %v", err)
				}
				if rows := cpContentRows(loadCheckAnomalies(t, f.db)); len(rows) != 0 {
					t.Fatalf("content anomalies before work item change = %+v, want none", rows)
				}

				f.led.putChanges(tc.after(t, f))
				req.Now = checkBase.Add(time.Minute)
				if err := f.svc.check(t.Context(), req); err != nil {
					t.Fatalf("second check: %v", err)
				}
				if rows := cpContentRows(loadCheckAnomalies(t, f.db)); len(rows) != 0 {
					t.Fatalf("content anomalies after work item change = %+v, want none", rows)
				}
				quality, err := f.svc.ContentQuality(f.db, 1, checkBase.Add(-10*time.Hour))
				if err != nil {
					t.Fatalf("ContentQuality: %v", err)
				}
				if quality != (Quality{}) {
					t.Errorf("ContentQuality = %+v, want zero for ended unit", quality)
				}
			})
		}
	}

	t.Run("active unit rechecks raise work-items finding", func(t *testing.T) {
		t.Parallel()
		for _, tc := range cases {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				f, req := newFixture(t, ledger.EventStarted, false, tc)
				if err := f.svc.check(t.Context(), req); err != nil {
					t.Fatalf("first check: %v", err)
				}
				if rows := cpContentRows(loadCheckAnomalies(t, f.db)); len(rows) != 0 {
					t.Fatalf("content anomalies before work item change = %+v, want none", rows)
				}

				f.led.putChanges(tc.after(t, f))
				req.Now = checkBase.Add(time.Minute)
				if err := f.svc.check(t.Context(), req); err != nil {
					t.Fatalf("second check: %v", err)
				}
				rows := cpContentRows(loadCheckAnomalies(t, f.db))
				if len(rows) != 1 {
					t.Fatalf("content anomalies after work item change = %+v, want one", rows)
				}
				row := rows[0]
				if row.Key != "event/20" || row.ItemID == nil || *row.ItemID != 10 || row.RaisedAt == nil || row.ClearedAt != nil {
					t.Errorf("content anomaly = %+v, want raised live event/20 for unit 10", row)
				}
				if !strings.Contains(row.Basis, "work-items") {
					t.Errorf("Basis = %q, want work-items", row.Basis)
				}
				quality, err := f.svc.ContentQuality(f.db, 1, checkBase.Add(-10*time.Hour))
				if err != nil {
					t.Fatalf("ContentQuality: %v", err)
				}
				if quality != (Quality{Required: 1, Mismatched: 1}) {
					t.Errorf("ContentQuality = %+v, want Required 1 Mismatched 1", quality)
				}
				if len(rows) != quality.Missing+quality.Mismatched {
					t.Errorf("live content anomalies = %d, want Missing+Mismatched = %d", len(rows), quality.Missing+quality.Mismatched)
				}
			})
		}
	})

	t.Run("other content finding on rechecked ended unit remains", func(t *testing.T) {
		t.Parallel()
		now := checkBase
		f := cpCheckFixture(t, now, 5)
		f.svc.ledger = &qualityLedger{fakeLedger: f.led, deleted: make(map[ledger.EventID]bool)}
		if err := f.db.Create(&positionRow{Name: positionNameFlow, ProjectID: 1, Seq: 5}).Error; err != nil {
			t.Fatalf("insert flow position: %v", err)
		}
		f.led.putItem(ledger.Item{
			ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "ended unit",
			Status: ledger.EventCompleted, Ended: true, EndedAt: now.Add(-time.Hour), Owner: 1,
		})
		f.led.putEvents(10,
			ledger.EventRecord{ID: 10, Item: 10, Event: ledger.EventCreated, By: 1, At: now.Add(-4 * time.Hour)},
			ledger.EventRecord{ID: 20, Item: 10, Event: ledger.EventDispatched, By: 1, Metrics: map[string]float64{"plan-declared-items": 3}, At: now.Add(-3 * time.Hour)},
			ledger.EventRecord{ID: 30, Item: 10, Event: ledger.EventSubmitted, By: 1, Commit: "sub", Base: "base", At: now.Add(-2 * time.Hour)},
			ledger.EventRecord{ID: 40, Item: 10, Event: ledger.EventApproved, By: 1, At: now.Add(-90 * time.Minute)},
			ledger.EventRecord{ID: 50, Item: 10, Event: ledger.EventCompleted, Note: "done", At: now.Add(-time.Hour)},
		)
		f.led.putItem(started(21))
		f.led.putItem(started(22))
		r := cpRuleSet(rules.Content{Event: ledger.EventApproved, Require: []string{"reason"}, Tell: []rules.Role{rules.RoleOwner}})
		f.svc.setActiveRules(r)
		req := checkRequest{Project: 1, Now: now, Rules: r}
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("first check: %v", err)
		}
		if rows := cpContentRows(loadCheckAnomalies(t, f.db)); len(rows) != 0 {
			t.Fatalf("content anomalies before work item change = %+v, want none", rows)
		}

		f.led.putItem(started(23))
		f.led.putChanges(ledger.Change{Seq: 6, Project: 1, Item: 23, Kind: ledger.ChangeEvent})
		req.Now = now.Add(time.Minute)
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("second check: %v", err)
		}
		rows := cpContentRows(loadCheckAnomalies(t, f.db))
		if len(rows) != 1 {
			t.Fatalf("content anomalies after work item change = %+v, want only the missing reason", rows)
		}
		row := rows[0]
		if row.Key != "event/40" || row.ItemID == nil || *row.ItemID != 10 {
			t.Errorf("content anomaly = %+v, want event/40 for unit 10", row)
		}
		if !strings.Contains(row.Basis, "missing:reason") || strings.Contains(row.Basis, "work-items") {
			t.Errorf("Basis = %q, want missing:reason without work-items", row.Basis)
		}
		quality, err := f.svc.ContentQuality(f.db, 1, now.Add(-10*time.Hour))
		if err != nil {
			t.Fatalf("ContentQuality: %v", err)
		}
		if quality != (Quality{Required: 1, Missing: 1}) {
			t.Errorf("ContentQuality = %+v, want Required 1 Missing 1", quality)
		}
	})
}

func cpReadySize(added, deleted int, foreign ledger.ItemID) ledger.Size {
	return ledger.Size{
		State:       ledger.SizeReady,
		Code:        external.Lines{Added: added, Deleted: deleted},
		ForeignItem: foreign,
	}
}

// contentSizeErrorLedger returns zero from SizeOf and an error from SizeOfMany
// so tests cover both swallowed single reads and propagated chunked reads.
type contentSizeErrorLedger struct {
	*fakeLedger
	err error
}

func (l *contentSizeErrorLedger) SizeOf(tx *gorm.DB, event ledger.EventID) ledger.Size {
	l.mu.Lock()
	l.calls = append(l.calls, ledgerStandInCall{Method: "SizeOf", Tx: tx, EventID: event})
	l.mu.Unlock()
	return ledger.Size{}
}

func (l *contentSizeErrorLedger) SizeOfMany(tx *gorm.DB, events []ledger.EventID) (map[ledger.EventID]ledger.Size, error) {
	l.mu.Lock()
	l.calls = append(l.calls, ledgerStandInCall{Method: "SizeOfMany", Tx: tx, EventIDs: slices.Clone(events)})
	l.mu.Unlock()
	return nil, l.err
}

// TestContentTriggersCheck checks event-driven content rechecks, dismissed
// basis comparison, rule removal, freezing and size states through check.
func TestContentTriggersCheck(t *testing.T) {
	t.Parallel()

	t.Run("event-sized after landing raises base-late", func(t *testing.T) {
		t.Parallel()
		now := checkBase
		f := cpCheckFixture(t, now, 5)
		f.led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "unit ten", Status: ledger.EventLanded, Ended: true, EndedAt: now.Add(-time.Hour), Owner: 1, Assignee: 2})
		f.led.putEvents(10,
			ledger.EventRecord{ID: 10, Item: 10, Event: ledger.EventCreated, By: 1, At: now.Add(-3 * time.Hour)},
			ledger.EventRecord{ID: 20, Item: 10, Event: ledger.EventSubmitted, By: 1, Commit: "sub", Base: "base", At: now.Add(-2 * time.Hour)},
			ledger.EventRecord{ID: 30, Item: 10, Event: ledger.EventLanded, At: now.Add(-time.Hour)},
		)
		f.led.putSize(20, cpReadySize(10, 0, 0))
		f.led.putSize(30, ledger.Size{State: ledger.SizePending})
		f.led.putChanges(ledger.Change{Seq: 6, Project: 1, Item: 10, Kind: ledger.ChangeEvent})

		req := checkRequest{Project: 1, Now: now, Rules: cpRuleSet()}
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("first check: %v", err)
		}
		if rows := cpContentRows(loadCheckAnomalies(t, f.db)); len(rows) != 0 {
			t.Fatalf("content anomalies with pending landing size = %+v, want none", rows)
		}

		f.led.putSize(30, cpReadySize(200, 0, 0))
		f.led.putChanges(
			ledger.Change{Seq: 6, Project: 1, Item: 10, Kind: ledger.ChangeEvent},
			ledger.Change{Seq: 7, Project: 1, Item: 10, Kind: ledger.ChangeEventSized},
		)
		later := now.Add(time.Minute)
		req.Now = later
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("check after event-sized: %v", err)
		}
		rows := cpContentRows(loadCheckAnomalies(t, f.db))
		if len(rows) != 1 {
			t.Fatalf("content anomalies after event-sized = %+v, want one", rows)
		}
		row := rows[0]
		if row.Key != "event/20" || row.Basis != `{"basis":"base-late","tips":[]}` {
			t.Errorf("base-late row key=%q basis=%q, want event/20 base-late", row.Key, row.Basis)
		}
		if row.RaisedAt == nil || !row.RaisedAt.Equal(later) {
			t.Errorf("base-late raised at %v, want %v", row.RaisedAt, later)
		}
		if !strings.Contains(row.Text, "submitted event 20 changed 10 code lines") || !strings.Contains(row.Text, "landed event 30 changed 200 code lines") {
			t.Errorf("base-late text = %q, want both sizes", row.Text)
		}
	})

	t.Run("event-sized after submission raises base-early", func(t *testing.T) {
		t.Parallel()
		now := checkBase
		f := cpCheckFixture(t, now, 5)
		f.led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "unit ten", Status: ledger.EventStarted, Owner: 1, Assignee: 2})
		f.led.putItem(ledger.Item{ID: 11, Project: 1, Kind: ledger.KindUnit, Title: "foreign unit", Status: ledger.EventStarted, Owner: 1})
		f.led.putEvents(10,
			ledger.EventRecord{ID: 10, Item: 10, Event: ledger.EventCreated, By: 1, At: now.Add(-3 * time.Hour)},
			ledger.EventRecord{ID: 20, Item: 10, Event: ledger.EventSubmitted, By: 1, Commit: "sub", Base: "base", At: now.Add(-2 * time.Hour)},
		)
		f.led.putSize(20, ledger.Size{State: ledger.SizePending})
		req := checkRequest{Project: 1, Now: now, Rules: cpRuleSet()}
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("first check: %v", err)
		}
		if rows := cpContentRows(loadCheckAnomalies(t, f.db)); len(rows) != 0 {
			t.Fatalf("content anomalies with pending submission size = %+v, want none", rows)
		}
		f.led.putSize(20, cpReadySize(10, 0, 11))
		f.led.putChanges(ledger.Change{Seq: 6, Project: 1, Item: 10, Kind: ledger.ChangeEventSized})
		later := now.Add(time.Minute)
		req.Now = later
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("check after event-sized: %v", err)
		}
		rows := cpContentRows(loadCheckAnomalies(t, f.db))
		if len(rows) != 1 || rows[0].Key != "event/20" || !strings.Contains(rows[0].Basis, `"basis":"base-early:11"`) {
			t.Fatalf("content anomalies after event-sized = %+v, want base-early on event/20", rows)
		}
	})

	t.Run("event-corrected updates then clears", func(t *testing.T) {
		t.Parallel()
		now := checkBase
		f := cpCheckFixture(t, now, 5)
		f.led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "unit ten", Status: ledger.EventLanded, Ended: true, EndedAt: now.Add(-time.Hour), Owner: 1})
		f.led.putEvents(10,
			ledger.EventRecord{ID: 10, Item: 10, Event: ledger.EventCreated, By: 1, At: now.Add(-3 * time.Hour)},
			ledger.EventRecord{ID: 20, Item: 10, Event: ledger.EventSubmitted, By: 1, At: now.Add(-2 * time.Hour)},
		)
		f.led.putChanges(ledger.Change{Seq: 6, Project: 1, Item: 10, Kind: ledger.ChangeEvent})
		r := cpRuleSet(rules.Content{Event: ledger.EventSubmitted, Require: []string{"reason", "causes"}, Tell: []rules.Role{rules.RoleOwner}})
		req := checkRequest{Project: 1, Now: now, Rules: r}
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("first check: %v", err)
		}
		rows := cpContentRows(loadCheckAnomalies(t, f.db))
		if len(rows) != 1 || rows[0].Key != "event/20" || !strings.Contains(rows[0].Basis, "missing:causes;missing:reason") {
			t.Fatalf("content anomalies = %+v, want missing causes and reason on event/20", rows)
		}
		originalID := rows[0].ID

		cpUpdateEvent(t, f.led, 10, 20, func(e *ledger.EventRecord) { e.Reason = "because" })
		f.led.putChanges(
			ledger.Change{Seq: 6, Project: 1, Item: 10, Kind: ledger.ChangeEvent},
			ledger.Change{Seq: 7, Project: 1, Item: 10, Kind: ledger.ChangeEventCorrected, Ref: 20},
		)
		later := now.Add(time.Minute)
		req.Now = later
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("check after correcting reason: %v", err)
		}
		rows = cpContentRows(loadCheckAnomalies(t, f.db))
		if len(rows) != 1 || rows[0].ID != originalID || rows[0].ClearedAt != nil {
			t.Fatalf("content anomaly after partial correction = %+v, want same row %d", rows, originalID)
		}
		if !strings.Contains(rows[0].Basis, `"basis":"missing:causes"`) || strings.Contains(rows[0].Text, "missing reason") {
			t.Errorf("updated row basis=%q text=%q, want causes only", rows[0].Basis, rows[0].Text)
		}

		cpUpdateEvent(t, f.led, 10, 20, func(e *ledger.EventRecord) {
			e.Causes = []ledger.Cause{{Kind: "event", ID: 10}}
		})
		f.led.putChanges(
			ledger.Change{Seq: 6, Project: 1, Item: 10, Kind: ledger.ChangeEvent},
			ledger.Change{Seq: 7, Project: 1, Item: 10, Kind: ledger.ChangeEventCorrected, Ref: 20},
			ledger.Change{Seq: 8, Project: 1, Item: 10, Kind: ledger.ChangeEventCorrected, Ref: 20},
		)
		later = later.Add(time.Minute)
		req.Now = later
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("check after correcting causes: %v", err)
		}
		rows = cpContentRows(loadCheckAnomalies(t, f.db))
		if len(rows) != 1 || rows[0].ClearedAt == nil || !rows[0].ClearedAt.Equal(later) {
			t.Fatalf("content anomaly after full correction = %+v, want cleared at %v", rows, later)
		}
	})

	t.Run("event-deleted clears content anomaly", func(t *testing.T) {
		t.Parallel()
		now := checkBase
		f := cpCheckFixture(t, now, 5)
		f.led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "unit ten", Status: ledger.EventLanded, Ended: true, EndedAt: now.Add(-time.Hour), Owner: 1})
		f.led.putEvents(10,
			ledger.EventRecord{ID: 10, Item: 10, Event: ledger.EventCreated, By: 1, At: now.Add(-3 * time.Hour)},
			ledger.EventRecord{ID: 20, Item: 10, Event: ledger.EventSubmitted, By: 1, At: now.Add(-2 * time.Hour)},
		)
		f.led.putChanges(ledger.Change{Seq: 6, Project: 1, Item: 10, Kind: ledger.ChangeEvent})
		req := checkRequest{Project: 1, Now: now, Rules: cpRuleSet(rules.Content{Event: ledger.EventSubmitted, Require: []string{"reason"}, Tell: []rules.Role{rules.RoleOwner}})}
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("first check: %v", err)
		}
		if rows := cpContentRows(loadCheckAnomalies(t, f.db)); len(rows) != 1 || rows[0].Key != "event/20" || rows[0].ClearedAt != nil {
			t.Fatalf("content anomalies = %+v, want live event/20", rows)
		}
		cpDropEvent(t, f.led, 10, 20)
		f.led.putChanges(
			ledger.Change{Seq: 6, Project: 1, Item: 10, Kind: ledger.ChangeEvent},
			ledger.Change{Seq: 7, Project: 1, Item: 10, Kind: ledger.ChangeEventDeleted, Ref: 20},
		)
		later := now.Add(time.Minute)
		req.Now = later
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("check after deletion: %v", err)
		}
		rows := cpContentRows(loadCheckAnomalies(t, f.db))
		if len(rows) != 1 || rows[0].ClearedAt == nil || !rows[0].ClearedAt.Equal(later) {
			t.Fatalf("content anomalies after deletion = %+v, want cleared at %v", rows, later)
		}
	})

	t.Run("rule removal clears current and dismissed content anomalies", func(t *testing.T) {
		t.Parallel()
		now := checkBase
		f := cpCheckFixture(t, now, 5)
		for _, tc := range []struct{ item, event ledger.ItemID }{{10, 20}, {11, 30}} {
			f.led.putItem(ledger.Item{ID: tc.item, Project: 1, Kind: ledger.KindUnit, Title: fmt.Sprintf("unit %d", tc.item), Status: ledger.EventLanded, Ended: true, EndedAt: now.Add(-time.Hour), Owner: 1})
			f.led.putEvents(tc.item, ledger.EventRecord{ID: ledger.EventID(tc.event), Item: tc.item, Event: ledger.EventSubmitted, By: 1, At: now.Add(-2 * time.Hour)})
		}
		f.led.putChanges(
			ledger.Change{Seq: 6, Project: 1, Item: 10, Kind: ledger.ChangeEvent},
			ledger.Change{Seq: 7, Project: 1, Item: 11, Kind: ledger.ChangeEvent},
		)
		req := checkRequest{Project: 1, Now: now, Rules: cpRuleSet(rules.Content{Event: ledger.EventSubmitted, Require: []string{"reason"}, Tell: []rules.Role{rules.RoleOwner}})}
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("first check: %v", err)
		}
		rows := cpContentRows(loadCheckAnomalies(t, f.db))
		if len(rows) != 2 {
			t.Fatalf("content anomalies = %+v, want two", rows)
		}
		dismissed := now.Add(30 * time.Second)
		var dismissedID AnomalyID
		for _, row := range rows {
			if row.Key == "event/20" {
				dismissedID = row.ID
				if err := f.db.Model(&anomalyRow{}).Where("id = ?", row.ID).Updates(map[string]any{
					"dismissed_at":    dismissed,
					"dismissed_basis": row.Basis,
				}).Error; err != nil {
					t.Fatalf("mark anomaly dismissed: %v", err)
				}
			}
		}
		second := now.Add(time.Minute)
		req.Now = second
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("second check: %v", err)
		}
		rows = cpContentRows(loadCheckAnomalies(t, f.db))
		if len(rows) != 2 {
			t.Fatalf("content anomalies with same rules = %+v, want two", rows)
		}
		for _, row := range rows {
			if row.ClearedAt != nil {
				t.Errorf("row %s cleared while rule still present: %+v", row.Key, row)
			}
			if row.ID == dismissedID && row.DismissedAt == nil {
				t.Errorf("dismissed row lost dismissed_at: %+v", row)
			}
		}

		third := second.Add(time.Minute)
		req.Now = third
		req.Rules = cpRuleSet()
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("check after removing content rule: %v", err)
		}
		rows = cpContentRows(loadCheckAnomalies(t, f.db))
		if len(rows) != 2 {
			t.Fatalf("content anomalies after rule removal = %+v, want two cleared rows", rows)
		}
		for _, row := range rows {
			if row.ClearedAt == nil || !row.ClearedAt.Equal(third) {
				t.Errorf("row %s after rule removal = %+v, want cleared at %v", row.Key, row, third)
			}
		}
	})

	t.Run("invalid rules freeze content and hold flow position", func(t *testing.T) {
		t.Parallel()
		now := checkBase
		f := cpCheckFixture(t, now, 5)
		f.led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "unit ten", Status: ledger.EventLanded, Ended: true, EndedAt: now.Add(-time.Hour), Owner: 1})
		f.led.putEvents(10, ledger.EventRecord{ID: 20, Item: 10, Event: ledger.EventSubmitted, By: 1, At: now.Add(-2 * time.Hour)})
		f.led.putChanges(ledger.Change{Seq: 10, Project: 1, Item: 10, Kind: ledger.ChangeEvent})
		if err := f.db.Create(&positionRow{Name: positionNameFlow, ProjectID: 1, Seq: 5}).Error; err != nil {
			t.Fatalf("insert flow position: %v", err)
		}
		existing := gatherInsertAnomaly(t, f.db, anomalyRow{
			ProjectID: 1, Kind: KindContentIncorrect, Key: "event/20", ItemID: itemIDPointer(10),
			Since: now.Add(-2 * time.Minute), Text: "existing", RaisedAt: cpTimePtr(now.Add(-time.Minute)),
			Tell: `["owner"]`, Basis: listTestBasis(t, "missing:reason"),
		})
		req := checkRequest{Project: 1, Now: now, Rules: nil, RulesProblem: "invalid rules file"}
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("check with invalid rules: %v", err)
		}
		if pos, ok := checkFlowPosition(t, f.db, 1); !ok || pos.Seq != 5 {
			t.Errorf("flow position with invalid rules = %+v (present=%v), want 5", pos, ok)
		}
		rows := cpContentRows(loadCheckAnomalies(t, f.db))
		if len(rows) != 1 || rows[0].ID != existing.ID || rows[0].ClearedAt != nil || rows[0].Text != existing.Text {
			t.Errorf("content anomaly while frozen = %+v, want unchanged %+v", rows, existing)
		}

		later := now.Add(time.Minute)
		req.Now = later
		req.Rules = checkEmptyRules(t)
		req.RulesProblem = ""
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("check with valid rules without content: %v", err)
		}
		if pos, ok := checkFlowPosition(t, f.db, 1); !ok || pos.Seq != 10 {
			t.Errorf("flow position with valid rules = %+v (present=%v), want 10", pos, ok)
		}
		rows = cpContentRows(loadCheckAnomalies(t, f.db))
		if len(rows) != 1 || rows[0].ClearedAt == nil || !rows[0].ClearedAt.Equal(later) {
			t.Errorf("content anomaly after content removed = %+v, want cleared at %v", rows, later)
		}
	})

	t.Run("external unreadable does not freeze content", func(t *testing.T) {
		t.Parallel()
		now := checkBase
		f := cpCheckFixture(t, now, 5)
		f.ext.putFacts(1, external.Facts{})
		f.led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "unit ten", Status: ledger.EventStarted, Owner: 1})
		f.led.putEvents(10, ledger.EventRecord{ID: 20, Item: 10, Event: ledger.EventSubmitted, By: 1, At: now.Add(-2 * time.Hour)})
		req := checkRequest{Project: 1, Now: now, Rules: cpRuleSet(rules.Content{Event: ledger.EventSubmitted, Require: []string{"reason"}, Tell: []rules.Role{rules.RoleOwner}})}
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("check with unreadable sources: %v", err)
		}
		rows := cpContentRows(loadCheckAnomalies(t, f.db))
		if len(rows) != 1 || rows[0].Key != "event/20" {
			t.Fatalf("content anomalies with unreadable sources = %+v, want event/20", rows)
		}
	})

	t.Run("pending size skips only size dependent checks", func(t *testing.T) {
		t.Parallel()
		now := checkBase
		f := cpCheckFixture(t, now, 5)
		f.led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "unit ten", Status: ledger.EventStarted, Owner: 1, Assignee: 2})
		f.led.putItem(ledger.Item{ID: 11, Project: 1, Kind: ledger.KindUnit, Title: "unit eleven", Status: ledger.EventStarted, Owner: 1, Assignee: 2})
		f.led.putItem(ledger.Item{ID: 12, Project: 1, Kind: ledger.KindUnit, Title: "foreign unit", Status: ledger.EventStarted, Owner: 1})
		f.led.putEvents(10,
			ledger.EventRecord{ID: 10, Item: 10, Event: ledger.EventCreated, By: 1, At: now.Add(-3 * time.Hour)},
			ledger.EventRecord{ID: 20, Item: 10, Event: ledger.EventSubmitted, By: 1, At: now.Add(-2 * time.Hour)},
		)
		f.led.putEvents(11,
			ledger.EventRecord{ID: 11, Item: 11, Event: ledger.EventCreated, By: 1, At: now.Add(-3 * time.Hour)},
			ledger.EventRecord{ID: 30, Item: 11, Event: ledger.EventSubmitted, By: 1, Reason: "done", At: now.Add(-2 * time.Hour)},
		)
		f.led.putSize(20, ledger.Size{State: ledger.SizePending})
		f.led.putSize(30, cpReadySize(10, 0, 12))
		req := checkRequest{Project: 1, Now: now, Rules: cpRuleSet(rules.Content{Event: ledger.EventSubmitted, Require: []string{"reason"}, Tell: []rules.Role{rules.RoleOwner}})}
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("check: %v", err)
		}
		rows := cpContentRows(loadCheckAnomalies(t, f.db))
		if len(rows) != 2 {
			t.Fatalf("content anomalies = %+v, want two", rows)
		}
		ev20 := cpContentRowByKey(t, rows, "event/20")
		if ev20.Basis != `{"basis":"missing:reason","tips":[]}` {
			t.Errorf("event/20 basis = %q, want missing:reason only", ev20.Basis)
		}
		ev30 := cpContentRowByKey(t, rows, "event/30")
		if ev30.Basis != `{"basis":"base-early:12","tips":[]}` {
			t.Errorf("event/30 basis = %q, want base-early:12", ev30.Basis)
		}
	})

	t.Run("dismissed content basis shrinks, grows and clears", func(t *testing.T) {
		t.Parallel()
		now := checkBase
		f := cpCheckFixture(t, now, 5)
		f.led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "unit ten", Status: ledger.EventStarted, Owner: 1})
		f.led.putEvents(10,
			ledger.EventRecord{ID: 10, Item: 10, Event: ledger.EventCreated, By: 1, At: now.Add(-20 * time.Minute)},
			ledger.EventRecord{ID: 20, Item: 10, Event: ledger.EventSubmitted, By: 1, At: now.Add(-10 * time.Minute)},
		)
		r := cpRuleSet(rules.Content{Event: ledger.EventSubmitted, Require: []string{"reason", "causes"}, Tell: []rules.Role{rules.RoleOwner}})
		req := checkRequest{Project: 1, Now: now, Rules: r}
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("first check: %v", err)
		}
		rows := cpContentRows(loadCheckAnomalies(t, f.db))
		if len(rows) != 1 {
			t.Fatalf("content anomalies = %+v, want one", rows)
		}
		original := rows[0]
		dismissed := now.Add(30 * time.Second)
		if err := f.db.Model(&anomalyRow{}).Where("id = ?", original.ID).Updates(map[string]any{
			"dismissed_at":    dismissed,
			"dismissed_basis": original.Basis,
		}).Error; err != nil {
			t.Fatalf("dismiss anomaly: %v", err)
		}

		cpUpdateEvent(t, f.led, 10, 20, func(e *ledger.EventRecord) {
			e.Causes = []ledger.Cause{{Kind: "event", ID: 10}}
		})
		second := now.Add(time.Minute)
		req.Now = second
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("second check: %v", err)
		}
		rows = cpContentRows(loadCheckAnomalies(t, f.db))
		if len(rows) != 1 || rows[0].ID != original.ID || rows[0].ClearedAt != nil {
			t.Fatalf("content anomaly after shrinking basis = %+v, want unchanged %d", rows, original.ID)
		}
		if rows[0].Text != original.Text || rows[0].Basis != original.Basis {
			t.Errorf("shrunk basis changed row: text %q basis %q, want unchanged", rows[0].Text, rows[0].Basis)
		}

		cpUpdateEvent(t, f.led, 10, 20, func(e *ledger.EventRecord) {
			e.OccurredAt = now.Add(-40 * time.Minute)
		})
		third := second.Add(time.Minute)
		req.Now = third
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("third check: %v", err)
		}
		rows = cpContentRows(loadCheckAnomalies(t, f.db))
		if len(rows) != 2 {
			t.Fatalf("content anomalies after new finding = %+v, want old cleared and new row", rows)
		}
		var oldRow, newRow anomalyRow
		for _, row := range rows {
			if row.ID == original.ID {
				oldRow = row
			} else {
				newRow = row
			}
		}
		if oldRow.ClearedAt == nil || !oldRow.ClearedAt.Equal(third) {
			t.Errorf("old row = %+v, want cleared at %v", oldRow, third)
		}
		if newRow.ID == 0 || newRow.Key != "event/20" || newRow.ClearedAt != nil || newRow.RaisedAt == nil || !newRow.RaisedAt.Equal(third) {
			t.Errorf("new row = %+v, want raised new event/20 at %v", newRow, third)
		}
		if !strings.Contains(newRow.Basis, "missing:reason;occurred-before-event:10") {
			t.Errorf("new row basis = %q, want missing:reason and occurred-before-event:10", newRow.Basis)
		}

		cpUpdateEvent(t, f.led, 10, 20, func(e *ledger.EventRecord) {
			e.Reason = "because"
			e.OccurredAt = time.Time{}
		})
		fourth := third.Add(time.Minute)
		req.Now = fourth
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("fourth check: %v", err)
		}
		rows = cpContentRows(loadCheckAnomalies(t, f.db))
		for _, row := range rows {
			if row.ClearedAt == nil {
				t.Errorf("row %d not cleared after fixing all findings: %+v", row.ID, row)
			}
		}
	})

	t.Run("content size read failure keeps anomaly baselines and position", func(t *testing.T) {
		t.Parallel()
		now := checkBase
		f := cpCheckFixture(t, now, 5)
		f.led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "unit ten", Status: ledger.EventStarted, Owner: 1, Assignee: 2})
		f.led.putItem(ledger.Item{ID: 11, Project: 1, Kind: ledger.KindUnit, Title: "foreign unit", Status: ledger.EventStarted, Owner: 1})
		f.led.putEvents(10,
			ledger.EventRecord{ID: 10, Item: 10, Event: ledger.EventCreated, By: 1, At: now.Add(-3 * time.Hour)},
			ledger.EventRecord{ID: 20, Item: 10, Event: ledger.EventSubmitted, By: 1, Commit: "sub", Base: "base", At: now.Add(-2 * time.Hour)},
		)
		f.led.putSize(20, cpReadySize(10, 0, 11))
		f.led.putChanges(ledger.Change{Seq: 6, Project: 1, Item: 10, Kind: ledger.ChangeEvent})
		req := checkRequest{Project: 1, Now: now, Rules: cpRuleSet()}
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("first check: %v", err)
		}
		rows := cpContentRows(loadCheckAnomalies(t, f.db))
		if len(rows) != 1 || rows[0].Key != "event/20" || !strings.Contains(rows[0].Basis, `"basis":"base-early:11"`) || rows[0].ClearedAt != nil {
			t.Fatalf("content anomalies after first check = %+v, want raised base-early on event/20", rows)
		}
		raised := rows[0]
		if pos, ok := checkFlowPosition(t, f.db, 1); !ok || pos.Seq != 6 {
			t.Fatalf("flow position after first check = %+v (present=%v), want 6", pos, ok)
		}
		baseline, ok := cpBaselinePosition(t, f.db)
		if !ok || baseline.Seq != 5 {
			t.Fatalf("content baseline after first check = %+v (present=%v), want 5", baseline, ok)
		}
		notices := f.notifier.callCount()

		sentinel := errors.New("content size read failure")
		f.svc.ledger = &contentSizeErrorLedger{fakeLedger: f.led, err: sentinel}
		f.led.putChanges(
			ledger.Change{Seq: 6, Project: 1, Item: 10, Kind: ledger.ChangeEvent},
			ledger.Change{Seq: 7, Project: 1, Item: 10, Kind: ledger.ChangeEvent},
		)
		second := now.Add(time.Minute)
		req.Now = second
		err := f.svc.check(t.Context(), req)
		if !errors.Is(err, sentinel) {
			t.Errorf("check with content size read failure = %v, want %v", err, sentinel)
		} else if wrapped := errors.Unwrap(err); wrapped == nil || errors.Unwrap(wrapped) != nil {
			t.Errorf("check error = %v, want %v wrapped once", err, sentinel)
		}
		after := cpContentRows(loadCheckAnomalies(t, f.db))
		if !reflect.DeepEqual(after, rows) {
			t.Errorf("content anomalies after failed check = %+v, want unchanged %+v", after, rows)
		}
		if pos, ok := cpBaselinePosition(t, f.db); !ok || !reflect.DeepEqual(pos, baseline) {
			t.Errorf("content baseline after failed check = %+v (present=%v), want %+v", pos, ok, baseline)
		}
		if pos, ok := checkFlowPosition(t, f.db, 1); !ok || pos.Seq != 6 {
			t.Errorf("flow position after failed check = %+v (present=%v), want 6", pos, ok)
		}
		if got := f.notifier.callCount(); got != notices {
			t.Errorf("notices after failed check = %d, want %d", got, notices)
		}

		if errors.Is(err, sentinel) {
			f.svc.ledger = f.led
			third := second.Add(time.Minute)
			req.Now = third
			if err := f.svc.check(t.Context(), req); err != nil {
				t.Fatalf("check after content sizes recover: %v", err)
			}
			recovered := cpContentRows(loadCheckAnomalies(t, f.db))
			if len(recovered) != 1 || recovered[0].ID != raised.ID || recovered[0].ClearedAt != nil {
				t.Errorf("content anomalies after recovery = %+v, want kept %+v", recovered, raised)
			}
			if pos, ok := checkFlowPosition(t, f.db, 1); !ok || pos.Seq != 7 {
				t.Errorf("flow position after recovery = %+v (present=%v), want 7", pos, ok)
			}
		}
	})
}

func cpTimePtr(t time.Time) *time.Time {
	return &t
}

// TestContentListComparison checks basis-set comparison for content anomalies
// against dismissed rows and keeps the other kinds' comparison unchanged.
func TestContentListComparison(t *testing.T) {
	t.Parallel()

	now := listBase.Add(10 * time.Minute)
	dismissed := now.Add(-5 * time.Minute)
	raised := now.Add(-20 * time.Minute)

	contentDismissed := func(id AnomalyID, key, oldBasis string) anomalyRow {
		row := listTestRow(t, KindContentIncorrect, key, now.Add(-20*time.Minute))
		row.ID = id
		row.ItemID = itemIDPointer(10)
		row.Tell = listTestTell(t, rules.RoleOwner)
		row.RaisedAt = listTestTimePtr(raised)
		row.DismissedAt = listTestTimePtr(dismissed)
		row.DismissedBasis = listTestStringPtr(listTestBasis(t, oldBasis))
		return row
	}
	contentCand := func(key, basis string) candidate {
		return listTestCand(KindContentIncorrect, key, 10, "new text", basis, true, []rules.Role{rules.RoleOwner}, nil)
	}
	contentInput := func(rows []anomalyRow, cands ...candidate) listInput {
		return listInput{
			Now: now, Grace: 0, Project: 1,
			Rows: rows, Result: judgement{Found: cands},
		}
	}

	cases := []struct {
		name string
		in   listInput
		want []string
	}{
		{
			name: "dismissed content candidate shrinks keeps row",
			in: contentInput(
				[]anomalyRow{contentDismissed(1, "event/20", "missing:causes;missing:reason")},
				contentCand("event/20", "missing:causes"),
			),
			want: []string{"keep:1"},
		},
		{
			name: "dismissed content same identifiers in another order keeps row",
			in: contentInput(
				[]anomalyRow{contentDismissed(1, "event/20", "missing:causes;missing:reason")},
				contentCand("event/20", "missing:reason;missing:causes"),
			),
			want: []string{"keep:1"},
		},
		{
			name: "dismissed content candidate gains identifier clears and creates",
			in: contentInput(
				[]anomalyRow{contentDismissed(1, "event/20", "missing:reason")},
				contentCand("event/20", "missing:reason;work-items"),
			),
			want: []string{"clear:1", "create:content-incorrect:event/20:new text:missing:reason;work-items"},
		},
		{
			name: "dismissed content candidate absent clears row",
			in:   contentInput([]anomalyRow{contentDismissed(1, "event/20", "missing:reason")}),
			want: []string{"clear:1"},
		},
		{
			name: "dismissed content with empty stored basis and new finding clears",
			in: contentInput(
				[]anomalyRow{contentDismissed(1, "event/20", "")},
				contentCand("event/20", "missing:reason"),
			),
			want: []string{"clear:1", "create:content-incorrect:event/20:new text:missing:reason"},
		},
		{
			name: "dismissed non-content still compares basis text",
			in: func() listInput {
				row := listTestRow(t, KindIssueLeftOpen, "issue/1", now.Add(-20*time.Minute))
				row.ID = 1
				row.ItemID = itemIDPointer(10)
				row.RaisedAt = listTestTimePtr(raised)
				row.DismissedAt = listTestTimePtr(dismissed)
				row.DismissedBasis = listTestStringPtr(listTestBasis(t, "event:10;reopened:a"))
				cand := listTestCand(KindIssueLeftOpen, "issue/1", 10, "new text", "event:10", true, []rules.Role{rules.RoleOwner}, nil)
				return contentInput([]anomalyRow{row}, cand)
			}(),
			want: []string{"clear:1", "create:issue-left-open:issue/1:new text:event:10"},
		},
		{
			name: "current content candidate absent clears row",
			in: func() listInput {
				row := contentDismissed(1, "event/20", "missing:reason")
				row.DismissedAt = nil
				row.DismissedBasis = nil
				return contentInput([]anomalyRow{row})
			}(),
			want: []string{"clear:1"},
		},
		{
			name: "current content candidate updates row",
			in: func() listInput {
				row := contentDismissed(1, "event/20", "")
				row.DismissedAt = nil
				row.DismissedBasis = nil
				return contentInput([]anomalyRow{row}, contentCand("event/20", "missing:reason"))
			}(),
			want: []string{"update:1:event/20:new text"},
		},
		{
			name: "watching content candidate absent deletes row",
			in: func() listInput {
				row := contentDismissed(1, "event/20", "")
				row.DismissedAt = nil
				row.DismissedBasis = nil
				row.RaisedAt = nil
				return contentInput([]anomalyRow{row})
			}(),
			want: []string{"delete:1"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			actions, err := compareList(tc.in)
			if err != nil {
				t.Fatalf("compareList: %v", err)
			}
			if got := listTestSignatures(actions); !slices.Equal(got, tc.want) {
				t.Errorf("actions = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestContentRulesSnapshot checks the active rules snapshot updates only on
// successful refreshes and keeps the last valid rules otherwise.
func TestContentRulesSnapshot(t *testing.T) {
	t.Parallel()

	validContentA := rulesReloadValidA + "content:\n  - {event: submitted, require: [reason], tell: [assignee]}\n"
	validContentB := rulesReloadValidB + "content:\n  - {event: returned, require: [returned-items], tell: [owner]}\n"
	path := t.TempDir() + "/rules.yaml"
	writeRules(t, path, validContentA)
	svc := newService(nil, nil, nil, newFakeSessions(), Options{Rules: path})
	if svc.activeRulesSnapshot() != nil {
		t.Fatal("initial rules snapshot is non-nil")
	}

	first, problem := svc.refreshRules()
	if problem != "" || first == nil {
		t.Fatalf("first refresh = (%v, %q), want valid rules", first, problem)
	}
	if first.Content == nil {
		t.Fatal("first refresh rules have no content section")
	}
	if svc.activeRulesSnapshot() != first {
		t.Error("snapshot was not updated to the parsed rules")
	}

	backup := path + ".moved"
	if err := os.Rename(path, backup); err != nil {
		t.Fatalf("move rules file aside: %v", err)
	}
	for range 2 {
		got, _ := svc.refreshRules()
		if got != first {
			t.Fatal("missing-file refresh did not keep the previous valid rules")
		}
		if svc.activeRulesSnapshot() != first {
			t.Error("missing-file refresh changed the rules snapshot")
		}
	}
	if err := os.Rename(backup, path); err != nil {
		t.Fatalf("restore rules file: %v", err)
	}

	writeRules(t, path, rulesReloadInvalidMissing)
	for range 2 {
		got, _ := svc.refreshRules()
		if got != first {
			t.Fatal("invalid refresh did not keep the previous valid rules")
		}
		if svc.activeRulesSnapshot() != first {
			t.Error("invalid refresh changed the rules snapshot")
		}
	}

	writeRules(t, path, validContentB)
	next, problem := svc.refreshRules()
	if problem != "" || next == nil {
		t.Fatalf("recovered refresh = (%v, %q), want valid rules", next, problem)
	}
	if next.Content == nil {
		t.Fatal("recovered refresh rules have no content section")
	}
	if svc.activeRulesSnapshot() != next {
		t.Error("snapshot was not updated after recovery")
	}

	missingPath := path + ".absent"
	missing := newService(nil, nil, nil, newFakeSessions(), Options{Rules: missingPath})
	if missing.activeRulesSnapshot() != nil {
		t.Fatal("snapshot before any load is non-nil")
	}
	for range 2 {
		if got, _ := missing.refreshRules(); got != nil {
			t.Errorf("missing-file refresh returned %v, want nil", got)
		}
		if missing.activeRulesSnapshot() != nil {
			t.Error("missing-file refresh populated an empty rules snapshot")
		}
	}
}
