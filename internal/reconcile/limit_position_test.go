package reconcile

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

const (
	lpPlanRulesYAML    = "limits:\n  - {limit: plan-work-items, max: 7}\n"
	lpOtherRulesYAML   = "limits:\n  - {limit: plan-work-items, max: 9}\n  - {limit: plan-code-lines, max: 100}\n"
	lpEmptyLimitsYAML  = "limits: []\n"
	lpInvalidRulesYAML = "limits:\n  - {limit: plan-work-items, max: 0}\n"
)

func lpParseRules(t *testing.T, extra string) *rules.Rules {
	t.Helper()
	parsed, err := rules.Parse([]byte(checkEmptyRulesYAML + extra))
	if err != nil {
		t.Fatalf("parse rules: %v", err)
	}
	return parsed
}

func lpBaselinePosition(t *testing.T, db *gorm.DB) (positionRow, bool) {
	t.Helper()
	var rows []positionRow
	if err := db.Where("name = ? AND project_id = ?", "limits", 0).Find(&rows).Error; err != nil {
		t.Fatalf("load limits position: %v", err)
	}
	if len(rows) == 0 {
		return positionRow{}, false
	}
	return rows[0], true
}

// TestLimitBaselineCheck checks the limits baseline across checks, rule
// changes, restarts, write failures, empty scheduled rounds and immediate checks.
func TestLimitBaselineCheck(t *testing.T) {
	t.Parallel()

	t.Run("first check records max across projects and later checks keep it", func(t *testing.T) {
		t.Parallel()
		now := checkBase
		f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 0})
		f.addProject(1, "example/app")
		f.addProject(2, "example/other")
		f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
		f.led.putOwners(1, 1)
		f.led.putOwners(2, 2)
		f.led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "unit ten", Status: ledger.EventStarted, Owner: 1})
		f.led.putEvents(10,
			ledger.EventRecord{ID: 10, Item: 10, Event: ledger.EventCreated, By: 1, At: now.Add(-3 * time.Hour)},
			ledger.EventRecord{ID: 20, Item: 10, Event: ledger.EventSubmitted, By: 1, At: now.Add(-2 * time.Hour)},
		)
		f.led.putItem(ledger.Item{ID: 20, Project: 2, Kind: ledger.KindUnit, Title: "other unit", Status: ledger.EventStarted, Owner: 2})
		f.led.putEvents(20, ledger.EventRecord{ID: 50, Item: 20, Event: ledger.EventSubmitted, By: 2, At: now.Add(-time.Hour)})

		r := lpParseRules(t, lpPlanRulesYAML)
		req := checkRequest{Project: 1, Now: now, Rules: r}
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("first check: %v", err)
		}
		pos, ok := lpBaselinePosition(t, f.db)
		if !ok {
			t.Fatal("limits baseline position missing after first check")
		}
		if pos.Seq != 50 || pos.ProjectID != 0 || pos.At != nil {
			t.Errorf("limits baseline = %+v, want seq 50 with zero project and no time", pos)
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
		if pos, ok := lpBaselinePosition(t, f.db); !ok || pos.Seq != 50 {
			t.Errorf("limits baseline after second check = %+v (present=%v), want seq 50", pos, ok)
		}
		if got := cpExternalMethodCount(f.ext, "List"); got != 1 {
			t.Errorf("external.List calls after second check = %d, want 1", got)
		}

		later = later.Add(time.Minute)
		req.Now = later
		req.Rules = lpParseRules(t, lpOtherRulesYAML)
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("check with changed limits rules: %v", err)
		}
		if pos, ok := lpBaselinePosition(t, f.db); !ok || pos.Seq != 50 {
			t.Errorf("limits baseline after changing rules = %+v (present=%v), want seq 50", pos, ok)
		}
		if got := cpExternalMethodCount(f.ext, "List"); got != 1 {
			t.Errorf("external.List calls after changing rules = %d, want 1", got)
		}

		later = later.Add(time.Minute)
		req.Now = later
		req.Rules = checkEmptyRules(t)
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("check after removing limits: %v", err)
		}
		if pos, ok := lpBaselinePosition(t, f.db); !ok || pos.Seq != 50 {
			t.Errorf("limits baseline after removing limits = %+v (present=%v), want seq 50", pos, ok)
		}
		if got := cpExternalMethodCount(f.ext, "List"); got != 1 {
			t.Errorf("external.List calls after removing limits = %d, want 1", got)
		}

		later = later.Add(time.Minute)
		req.Now = later
		req.Rules = r
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("check after re-adding limits: %v", err)
		}
		if pos, ok := lpBaselinePosition(t, f.db); !ok || pos.Seq != 50 {
			t.Errorf("limits baseline after re-adding limits = %+v (present=%v), want seq 50", pos, ok)
		}
		if got := cpExternalMethodCount(f.ext, "List"); got != 1 {
			t.Errorf("external.List calls after re-adding limits = %d, want 1", got)
		}

		later = later.Add(time.Minute)
		restarted := newService(f.db, f.ext, f.led, newFakeSessions(), Options{Clock: testclock.New(later), Interval: time.Minute, Grace: 0})
		restarted.notifier = f.notifier
		if err := restarted.check(t.Context(), checkRequest{Project: 1, Now: later, Rules: r}); err != nil {
			t.Fatalf("check after restart: %v", err)
		}
		if pos, ok := lpBaselinePosition(t, f.db); !ok || pos.Seq != 50 {
			t.Errorf("limits baseline after restart = %+v (present=%v), want seq 50", pos, ok)
		}
		if got := cpExternalMethodCount(f.ext, "List"); got != 1 {
			t.Errorf("external.List calls after restart = %d, want 1", got)
		}
	})

	t.Run("empty limits list counts as present", func(t *testing.T) {
		t.Parallel()
		now := checkBase
		f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 0})
		f.addProject(1, "example/app")
		f.addProject(2, "example/other")
		f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
		f.led.putOwners(1, 1)
		f.led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "unit ten", Status: ledger.EventStarted, Owner: 1})
		f.led.putEvents(10, ledger.EventRecord{ID: 20, Item: 10, Event: ledger.EventCreated, By: 1, At: now.Add(-time.Hour)})
		f.led.putItem(ledger.Item{ID: 20, Project: 2, Kind: ledger.KindUnit, Title: "other unit", Status: ledger.EventStarted, Owner: 2})
		f.led.putEvents(20, ledger.EventRecord{ID: 50, Item: 20, Event: ledger.EventCreated, By: 2, At: now.Add(-time.Hour)})

		r := lpParseRules(t, lpEmptyLimitsYAML)
		if r.Limits == nil {
			t.Fatal("parsed empty limits is nil, want non-nil empty slice")
		}
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: r}); err != nil {
			t.Fatalf("check with empty limits list: %v", err)
		}
		if pos, ok := lpBaselinePosition(t, f.db); !ok || pos.Seq != 50 {
			t.Errorf("limits baseline with empty limits list = %+v (present=%v), want seq 50", pos, ok)
		}
		if got := cpExternalMethodCount(f.ext, "List"); got != 1 {
			t.Errorf("external.List calls with empty limits list = %d, want 1", got)
		}
	})

	t.Run("rules without limits or invalid rules write no baseline", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name         string
			rules        *rules.Rules
			rulesProblem string
		}{
			{name: "no limits key", rules: checkEmptyRules(t)},
			{name: "invalid startup rules", rules: nil, rulesProblem: "invalid rules file"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				now := checkBase
				f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 0})
				f.addProject(1, "example/app")
				f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
				f.led.putOwners(1, 1)
				f.led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "unit ten", Status: ledger.EventStarted, Owner: 1})
				f.led.putEvents(10, ledger.EventRecord{ID: 20, Item: 10, Event: ledger.EventCreated, By: 1, At: now.Add(-time.Hour)})

				req := checkRequest{Project: 1, Now: now, Rules: tc.rules, RulesProblem: tc.rulesProblem}
				if err := f.svc.check(t.Context(), req); err != nil {
					t.Fatalf("check: %v", err)
				}
				if pos, ok := lpBaselinePosition(t, f.db); ok {
					t.Errorf("limits baseline written = %+v, want absent", pos)
				}
				if got := cpExternalMethodCount(f.ext, "List"); got != 0 {
					t.Errorf("external.List calls = %d, want 0", got)
				}
			})
		}
	})

	t.Run("empty project scheduled rounds record zero only with limits", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name        string
			extra       string
			preexisting *int64
			wantPresent bool
			wantSeq     int64
		}{
			{name: "limits writes zero", extra: lpPlanRulesYAML, wantPresent: true, wantSeq: 0},
			{name: "empty limits list writes zero", extra: lpEmptyLimitsYAML, wantPresent: true, wantSeq: 0},
			{name: "no limits key writes nothing", extra: "", wantPresent: false},
			{name: "invalid rules write nothing", extra: lpInvalidRulesYAML, wantPresent: false},
			{name: "existing position is kept", extra: lpPlanRulesYAML, preexisting: lpSeqPtr(70), wantPresent: true, wantSeq: 70},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				rulesPath := filepath.Join(t.TempDir(), "rules.yaml")
				writeRules(t, rulesPath, checkEmptyRulesYAML+tc.extra)
				f := newRunnerFixture(t, checkBase, time.Minute, 0, rulesPath)
				if tc.preexisting != nil {
					if err := f.db.Create(&positionRow{Name: "limits", ProjectID: 0, Seq: *tc.preexisting}).Error; err != nil {
						t.Fatalf("insert limits position: %v", err)
					}
				}
				startRunner(t, f.svc)
				waitRunnerIdle(t, f.svc)

				pos, ok := lpBaselinePosition(t, f.db)
				if ok != tc.wantPresent {
					t.Fatalf("limits baseline = %+v (present=%v), want present=%v", pos, ok, tc.wantPresent)
				}
				if tc.wantPresent && (pos.Seq != tc.wantSeq || pos.ProjectID != 0) {
					t.Errorf("limits baseline = %+v, want seq %d with zero project", pos, tc.wantSeq)
				}
			})
		}
	})

	t.Run("registered empty project records zero baseline before first event", func(t *testing.T) {
		t.Parallel()
		now := checkBase
		f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 0})
		f.addProject(1, "example/app")
		f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
		f.led.putOwners(1, 1)
		r := lpParseRules(t, lpPlanRulesYAML)
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: r}); err != nil {
			t.Fatalf("first check: %v", err)
		}
		pos, ok := lpBaselinePosition(t, f.db)
		if !ok || pos.Seq != 0 || pos.ProjectID != 0 || pos.At != nil {
			t.Fatalf("limits baseline after empty first check = %+v (present=%v), want seq 0 with zero project and no time", pos, ok)
		}

		f.led.putItem(ledger.Item{
			ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "unit ten", Issue: 10, Owner: 1, Status: ledger.EventDispatched,
		})
		f.led.putEvents(10,
			ledger.EventRecord{ID: 9, Item: 10, Event: ledger.EventCreated, By: 1, At: now.Add(-2 * time.Minute)},
			ledger.EventRecord{
				ID: 10, Item: 10, Event: ledger.EventDispatched, By: 1, At: now.Add(-time.Minute),
				Metrics: map[string]float64{rules.LimitPlanWorkItems: 10},
			},
		)
		later := now.Add(time.Minute)
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: later, Rules: r}); err != nil {
			t.Fatalf("second check: %v", err)
		}
		if pos, ok := lpBaselinePosition(t, f.db); !ok || pos.Seq != 0 {
			t.Errorf("limits baseline after second check = %+v (present=%v), want seq 0", pos, ok)
		}
		var overLimit int
		for _, row := range loadCheckAnomalies(t, f.db) {
			if row.Kind == KindOverLimit && row.Key == "item/10/limit/plan-work-items" {
				overLimit++
				if row.ItemID == nil || ledger.ItemID(*row.ItemID) != 10 {
					t.Errorf("anomaly item = %v, want 10", row.ItemID)
				}
			}
		}
		if overLimit != 1 {
			t.Errorf("over-limit anomalies for unit 10 = %d, want 1", overLimit)
		}
	})

	t.Run("empty project rollback writes no limits baseline", func(t *testing.T) {
		t.Parallel()
		now := checkBase
		f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 0})
		earlier := now.Add(-time.Minute)
		if err := f.db.Create(&positionRow{Name: positionNameAlive, ProjectID: 0, At: &earlier}).Error; err != nil {
			t.Fatalf("insert alive position: %v", err)
		}
		rolledBack, err := checkRolledBack(f.db, now)
		if err != nil || !rolledBack {
			t.Fatalf("checkRolledBack = (%v, %v), want (true, nil)", rolledBack, err)
		}
		r := lpParseRules(t, lpPlanRulesYAML)
		if err := f.svc.recordEmptyLimitsBaseline(t.Context(), now, r); err != nil {
			t.Fatalf("recordEmptyLimitsBaseline: %v", err)
		}
		if pos, ok := lpBaselinePosition(t, f.db); ok {
			t.Errorf("limits baseline on rollback = %+v, want absent", pos)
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

		r := lpParseRules(t, lpPlanRulesYAML)
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: r, Task: 10}); err != nil {
			t.Fatalf("immediate check: %v", err)
		}
		if pos, ok := lpBaselinePosition(t, f.db); !ok || pos.Seq != 12 {
			t.Errorf("limits baseline after immediate check = %+v (present=%v), want seq 12", pos, ok)
		}
		if pos, ok := checkFlowPosition(t, f.db, 1); ok {
			t.Errorf("flow position after immediate check = %+v, want absent", pos)
		}
	})

	t.Run("failed write after baseline insert rolls back baseline", func(t *testing.T) {
		t.Parallel()
		now := checkBase
		fault := dbtest.NewWriteFault()
		faultModule := core.Module{Name: "test-limits-baseline-fault", Resources: []any{fault.Plugin()}}
		db := dbtest.Open(t, Module(Options{}), standInNoticeTableModule(t), faultModule)
		f := newCheckFixtureOnDB(t, db, now, Options{Interval: time.Minute, Grace: 0})
		f.addProject(1, "example/app")
		f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
		f.led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "unit ten", Status: ledger.EventStarted, Owner: 1})
		f.led.putEvents(10, ledger.EventRecord{ID: 10, Item: 10, Event: ledger.EventCreated, By: 1, At: now.Add(-time.Hour)})
		r := lpParseRules(t, lpPlanRulesYAML)
		req := checkRequest{Project: 1, Now: now, Rules: r}

		fault.Arm(2)
		err := f.svc.check(t.Context(), req)
		if !errors.Is(err, dbtest.ErrInjected) {
			t.Fatalf("check error = %v, want injected write failure", err)
		}
		if !fault.Fired() {
			t.Fatal("write fault did not fire")
		}
		if pos, ok := lpBaselinePosition(t, f.db); ok {
			t.Errorf("limits baseline after failed check = %+v, want absent", pos)
		}
		if pos, ok := checkFlowPosition(t, f.db, 1); ok {
			t.Errorf("flow position after failed check = %+v, want absent", pos)
		}
	})

	t.Run("every failed write leaves no limits baseline", func(t *testing.T) {
		t.Parallel()
		now := checkBase
		fault := dbtest.NewWriteFault()
		faultModule := core.Module{Name: "test-limits-baseline-each-fault", Resources: []any{fault.Plugin()}}
		db := dbtest.Open(t, Module(Options{}), standInNoticeTableModule(t), faultModule)
		f := newCheckFixtureOnDB(t, db, now, Options{Interval: time.Minute, Grace: 0})
		f.addProject(1, "example/app")
		f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
		f.led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "unit ten", Status: ledger.EventStarted, Owner: 1})
		f.led.putEvents(10, ledger.EventRecord{ID: 10, Item: 10, Event: ledger.EventCreated, By: 1, At: now.Add(-time.Hour)})
		r := lpParseRules(t, lpPlanRulesYAML)
		req := checkRequest{Project: 1, Now: now, Rules: r}

		dbtest.FailEachWrite(t, f.db, fault, func() error {
			return f.svc.check(t.Context(), req)
		})
		if pos, ok := lpBaselinePosition(t, f.db); !ok || pos.Seq != 10 {
			t.Errorf("limits baseline after successful retry = %+v (present=%v), want seq 10", pos, ok)
		}
	})
}

func lpSeqPtr(seq int64) *int64 {
	return &seq
}

// TestLimitBaselinePositionWrite checks the limits baseline row keeps its first
// value and stays independent of the content baseline row.
func TestLimitBaselinePositionWrite(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}))
	if err := db.Create(&positionRow{Name: "content", ProjectID: 0, Seq: 99}).Error; err != nil {
		t.Fatalf("insert content position: %v", err)
	}
	if baseline, ok, err := readLimitsBaseline(db); err != nil || ok || baseline != 0 {
		t.Fatalf("read missing limits baseline = (%d, %v, %v), want (0, false, nil)", baseline, ok, err)
	}
	if err := writeLimitsBaseline(db, 40); err != nil {
		t.Fatalf("write first limits baseline: %v", err)
	}
	if err := writeLimitsBaseline(db, 70); err != nil {
		t.Fatalf("write second limits baseline: %v", err)
	}
	baseline, ok, err := readLimitsBaseline(db)
	if err != nil || !ok || baseline != 40 {
		t.Fatalf("read limits baseline = (%d, %v, %v), want (40, true, nil)", baseline, ok, err)
	}
	pos, ok := lpBaselinePosition(t, db)
	if !ok || pos.Seq != 40 || pos.ProjectID != 0 || pos.At != nil {
		t.Errorf("limits baseline row = %+v (present=%v), want seq 40 with zero project and no time", pos, ok)
	}
	var content []positionRow
	if err := db.Where("name = ? AND project_id = ?", "content", 0).Find(&content).Error; err != nil {
		t.Fatalf("load content position: %v", err)
	}
	if len(content) != 1 || content[0].Seq != 99 {
		t.Errorf("content position = %+v, want unchanged seq 99", content)
	}
}
