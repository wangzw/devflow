package reconcile

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

type partialSizeLedger struct {
	*fakeLedger
	sizes map[ledger.EventID]ledger.Size
	err   error
}

func (l *partialSizeLedger) SizeOfMany(tx *gorm.DB, events []ledger.EventID) (map[ledger.EventID]ledger.Size, error) {
	l.mu.Lock()
	l.calls = append(l.calls, ledgerStandInCall{Method: "SizeOfMany", Tx: tx, EventIDs: slices.Clone(events)})
	l.mu.Unlock()
	return l.sizes, l.err
}

// TestLimitBaselineGather checks limits baseline lookups and their errors during gather.
func TestLimitBaselineGather(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 8, 9, 10, 11, 12, 0, time.UTC)
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	other := external.Project{ID: 2, Name: "example/other", Target: "main"}
	rPlan := lpParseRules(t, lpPlanRulesYAML)
	rEmpty := lpParseRules(t, lpEmptyLimitsYAML)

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

	t.Run("first limits gather scans each registered project", func(t *testing.T) {
		t.Parallel()
		db, led, ext, svc := newFixture(t)
		in, _, tx := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now, Rules: rPlan})
		if in.LimitsBaseline != 50 {
			t.Errorf("LimitsBaseline = %d, want 50", in.LimitsBaseline)
		}
		if got := cpExternalMethodCount(ext, "List"); got != 1 {
			t.Errorf("external.List calls = %d, want 1", got)
		}
		sawOther := false
		for _, call := range gatherCallsByMethod(led.calls, "EventsSince") {
			if call.Project == 2 {
				sawOther = true
			}
		}
		if !sawOther {
			t.Errorf("EventsSince calls = %+v, want project 2 baseline scan", gatherCallsByMethod(led.calls, "EventsSince"))
		}
		gatherAssertSameTx(t, tx, led, ext)
	})

	t.Run("empty limits list counts as present", func(t *testing.T) {
		t.Parallel()
		db, _, ext, svc := newFixture(t)
		in, _, _ := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now, Rules: rEmpty})
		if in.LimitsBaseline != 50 {
			t.Errorf("LimitsBaseline = %d, want 50", in.LimitsBaseline)
		}
		if got := cpExternalMethodCount(ext, "List"); got != 1 {
			t.Errorf("external.List calls = %d, want 1", got)
		}
	})

	t.Run("no limits key or invalid rules skip scan", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			rules *rules.Rules
		}{
			{name: "invalid rules", rules: nil},
			{name: "no limits key", rules: checkEmptyRules(t)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				db, _, ext, svc := newFixture(t)
				in, _, _ := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now, Rules: tc.rules})
				if in.LimitsBaseline != 0 {
					t.Errorf("LimitsBaseline = %d, want 0", in.LimitsBaseline)
				}
				if got := cpExternalMethodCount(ext, "List"); got != 0 {
					t.Errorf("external.List calls = %d, want 0", got)
				}
			})
		}
	})

	t.Run("saved or zero limits position skips scan", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			seq  int64
		}{
			{name: "saved position", seq: 7},
			{name: "zero saved position", seq: 0},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				db, _, ext, svc := newFixture(t)
				if err := db.Create(&positionRow{Name: "limits", ProjectID: 0, Seq: tc.seq}).Error; err != nil {
					t.Fatalf("insert limits position: %v", err)
				}
				in, _, _ := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now, Rules: rPlan})
				if in.LimitsBaseline != ledger.EventID(tc.seq) {
					t.Errorf("LimitsBaseline with saved position %d = %d, want %d", tc.seq, in.LimitsBaseline, tc.seq)
				}
				if got := cpExternalMethodCount(ext, "List"); got != 0 {
					t.Errorf("external.List calls with saved position %d = %d, want 0", tc.seq, got)
				}
			})
		}
	})

	t.Run("provided limits baseline skips scan", func(t *testing.T) {
		t.Parallel()
		db, _, ext, svc := newFixture(t)
		baseline := ledger.EventID(15)
		in, _, _ := gatherRunTx(t, db, svc, gatherRequest{
			Project: project, Now: now, Rules: rPlan, LimitsBaseline: &baseline,
		})
		if in.LimitsBaseline != 15 {
			t.Errorf("LimitsBaseline = %d, want 15", in.LimitsBaseline)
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
		_, _, err := gatherTry(t, db, svc, gatherRequest{Project: project, Now: now, Rules: rPlan})
		if !errors.Is(err, sentinel) {
			t.Fatalf("gather error = %v, want %v", err, sentinel)
		}
	})
}

// TestGatherLimitSizes checks which submissions gather collects sizes for and
// how SizeOfMany calls and failures behave.
func TestGatherLimitSizes(t *testing.T) {
	t.Parallel()

	const submittedLimitsYAML = "limits:\n  - {limit: submitted-code-lines, max: 3000}\n"
	now := time.Date(2026, 8, 10, 9, 10, 11, 0, time.UTC)
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	rSubmitted := lpParseRules(t, submittedLimitsYAML)

	ready := func(added, deleted int) ledger.Size {
		return ledger.Size{
			State: ledger.SizeReady,
			Code:  external.Lines{Added: added, Deleted: deleted},
		}
	}

	newFixture := func(t *testing.T, baseline ledger.EventID) (*gorm.DB, *fakeLedger, *fakeExternal, *service) {
		t.Helper()
		db, led, ext, svc := newGatherService(t, now)
		ext.putProject(project)
		if err := db.Create(&positionRow{Name: "limits", ProjectID: 0, Seq: int64(baseline)}).Error; err != nil {
			t.Fatalf("insert limits position: %v", err)
		}
		return db, led, ext, svc
	}

	t.Run("selects last qualifying submission per open unit in ledger order", func(t *testing.T) {
		t.Parallel()
		db, led, ext, svc := newFixture(t, 10)
		led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventStarted})
		led.putEvents(10,
			ledger.EventRecord{ID: 5, Item: 10, Event: ledger.EventSubmitted, By: 1},
			ledger.EventRecord{ID: 12, Item: 10, Event: ledger.EventSubmitted, By: 1},
			ledger.EventRecord{ID: 20, Item: 10, Event: ledger.EventSubmitted, By: 1},
			ledger.EventRecord{ID: 25, Item: 10, Event: ledger.EventApproved, By: 1},
		)
		led.putItem(ledger.Item{ID: 11, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventStarted})
		led.putEvents(11,
			ledger.EventRecord{ID: 60, Item: 11, Event: ledger.EventSubmitted, Backfilled: true},
			ledger.EventRecord{ID: 35, Item: 11, Event: ledger.EventSubmitted},
		)
		led.putItem(ledger.Item{ID: 12, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventStarted})
		led.putEvents(12,
			ledger.EventRecord{ID: 26, Item: 12, Event: ledger.EventSubmitted},
			ledger.EventRecord{ID: 70, Item: 12, Event: ledger.EventSubmitted, Backfilled: true},
		)
		led.putItem(ledger.Item{ID: 13, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventLanded, Ended: true, EndedAt: now.Add(-time.Hour)})
		led.putEvents(13, ledger.EventRecord{ID: 30, Item: 13, Event: ledger.EventSubmitted})
		led.putItem(ledger.Item{ID: 14, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventStarted})
		led.putEvents(14,
			ledger.EventRecord{ID: 8, Item: 14, Event: ledger.EventSubmitted},
			ledger.EventRecord{ID: 9, Item: 14, Event: ledger.EventSubmitted},
		)
		led.putItem(ledger.Item{ID: 15, Project: 1, Kind: ledger.KindTask, Status: ledger.EventStarted})
		led.putEvents(15, ledger.EventRecord{ID: 32, Item: 15, Event: ledger.EventSubmitted})
		led.putItem(ledger.Item{ID: 16, Parent: 10, Project: 1, Kind: ledger.KindWorkItem, Status: ledger.EventStarted})
		led.putEvents(16, ledger.EventRecord{ID: 34, Item: 16, Event: ledger.EventSubmitted})
		led.putItem(ledger.Item{ID: 17, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventStarted})
		led.putEvents(17, ledger.EventRecord{ID: 40, Item: 17, Event: ledger.EventLanded})
		led.putItem(ledger.Item{ID: 18, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventStarted})
		led.putEvents(18,
			ledger.EventRecord{ID: 22, Item: 18, Event: ledger.EventSubmitted},
			ledger.EventRecord{ID: 7, Item: 18, Event: ledger.EventSubmitted},
		)

		for _, id := range []ledger.EventID{5, 12, 60, 26, 30, 8, 9, 32, 34, 40, 7} {
			led.putSize(id, ready(999, 0))
		}
		want20 := ready(100, 20)
		want22 := ready(200, 0)
		want35 := ledger.Size{State: ledger.SizePending}
		want70 := ready(3000, 200)
		led.putSize(20, want20)
		led.putSize(22, want22)
		led.putSize(35, want35)
		led.putSize(70, want70)

		in, _, tx := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now, Rules: rSubmitted})
		wantSizes := map[ledger.EventID]ledger.Size{20: want20, 22: want22, 35: want35, 70: want70}
		if !reflect.DeepEqual(in.Sizes, wantSizes) {
			t.Errorf("Sizes = %+v, want %+v", in.Sizes, wantSizes)
		}
		calls := gatherCallsByMethod(led.calls, "SizeOfMany")
		if len(calls) != 1 {
			t.Fatalf("SizeOfMany calls = %d, want 1", len(calls))
		}
		gotIDs := slices.Clone(calls[0].EventIDs)
		slices.Sort(gotIDs)
		if !slices.Equal(gotIDs, []ledger.EventID{20, 22, 35, 70}) {
			t.Errorf("SizeOfMany events = %v, want [20 22 35 70]", gotIDs)
		}
		if got := len(gatherCallsByMethod(led.calls, "SizeOf")); got != 0 {
			t.Errorf("SizeOf calls = %d, want 0", got)
		}
		gatherAssertSameTx(t, tx, led, ext)
	})

	t.Run("deleted submission falls back to earlier event", func(t *testing.T) {
		t.Parallel()
		db, led, _, svc := newFixture(t, 10)
		led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventStarted})
		led.putEvents(10,
			ledger.EventRecord{ID: 12, Item: 10, Event: ledger.EventSubmitted},
			ledger.EventRecord{ID: 30, Item: 10, Event: ledger.EventSubmitted},
		)
		want12 := ready(10, 0)
		want30 := ready(50, 0)
		led.putSize(12, want12)
		led.putSize(30, want30)
		svc.ledger = &qualityLedger{fakeLedger: led, deleted: map[ledger.EventID]bool{30: true}}

		in, _, _ := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now, Rules: rSubmitted})
		wantSizes := map[ledger.EventID]ledger.Size{12: want12}
		if !reflect.DeepEqual(in.Sizes, wantSizes) {
			t.Errorf("Sizes = %+v, want %+v", in.Sizes, wantSizes)
		}
		calls := gatherCallsByMethod(led.calls, "SizeOfMany")
		if len(calls) != 1 || !slices.Equal(calls[0].EventIDs, []ledger.EventID{12}) {
			t.Errorf("SizeOfMany calls = %+v, want one for event 12", calls)
		}
	})

	t.Run("size error fails gatherLimitSizes without partial sizes", func(t *testing.T) {
		t.Parallel()
		sentinel := errors.New("size failure")
		db, led, _, svc := newGatherService(t, now)
		svc.ledger = &partialSizeLedger{
			fakeLedger: led,
			sizes: map[ledger.EventID]ledger.Size{
				20: ready(3500, 0),
				99: ready(100, 0),
			},
			err: sentinel,
		}
		in := judgeInput{
			Rules:          rSubmitted,
			LimitsBaseline: 10,
			Items:          []ledger.Item{{ID: 10, Project: 1, Kind: ledger.KindUnit}},
			Events: map[ledger.ItemID][]ledger.EventRecord{
				10: {{ID: 20, Item: 10, Event: ledger.EventSubmitted}},
			},
			Sizes: map[ledger.EventID]ledger.Size{},
		}
		var txUsed *gorm.DB
		err := dbtx.Read(t.Context(), db, func(tx *gorm.DB) error {
			txUsed = tx
			gotErr := svc.gatherLimitSizes(tx, &in)
			if !errors.Is(gotErr, sentinel) || errors.Unwrap(gotErr) != nil {
				t.Errorf("gatherLimitSizes error = %v, want unchanged %v", gotErr, sentinel)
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

	t.Run("size error fails check without writing", func(t *testing.T) {
		t.Parallel()
		sentinel := errors.New("size failure")
		f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 0})
		f.addProject(1, "example/app")
		f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
		f.led.putOwners(1, 1)
		if err := f.db.Create(&positionRow{Name: "limits", ProjectID: 0, Seq: 5}).Error; err != nil {
			t.Fatalf("insert limits position: %v", err)
		}
		f.led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "unit ten", Status: ledger.EventStarted, Owner: 1})
		f.led.putEvents(10,
			ledger.EventRecord{ID: 10, Item: 10, Event: ledger.EventCreated, By: 1, At: now.Add(-2 * time.Hour)},
			ledger.EventRecord{ID: 20, Item: 10, Event: ledger.EventSubmitted, By: 1, At: now.Add(-time.Hour)},
		)
		f.led.putSize(20, ready(3500, 0))
		f.led.failOn("SizeOfMany", sentinel)
		r := lpParseRules(t, submittedLimitsYAML)
		err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: r})
		if !errors.Is(err, sentinel) {
			t.Fatalf("check error = %v, want %v", err, sentinel)
		}
		if pos, ok := lpBaselinePosition(t, f.db); !ok || pos.Seq != 5 {
			t.Errorf("limits baseline after failed check = %+v (present=%v), want seq 5", pos, ok)
		}
		if pos, ok := checkFlowPosition(t, f.db, 1); ok {
			t.Errorf("flow position after failed check = %+v, want absent", pos)
		}
	})

	t.Run("no submitted rule skips size lookup", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			rules *rules.Rules
		}{
			{name: "invalid rules", rules: nil},
			{name: "no limits key", rules: checkEmptyRules(t)},
			{name: "empty limits list", rules: lpParseRules(t, lpEmptyLimitsYAML)},
			{name: "plan limits only", rules: lpParseRules(t, lpPlanRulesYAML)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				db, led, _, svc := newFixture(t, 10)
				led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventStarted})
				led.putEvents(10, ledger.EventRecord{ID: 20, Item: 10, Event: ledger.EventSubmitted})
				led.putSize(20, ready(3500, 0))
				in, _, _ := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now, Rules: tc.rules})
				if len(in.Sizes) != 0 {
					t.Errorf("Sizes = %+v, want empty", in.Sizes)
				}
				if got := len(gatherCallsByMethod(led.calls, "SizeOfMany")); got != 0 {
					t.Errorf("SizeOfMany calls = %d, want 0", got)
				}
			})
		}
	})

	t.Run("no qualifying events skips size lookup", func(t *testing.T) {
		t.Parallel()
		db, led, _, svc := newFixture(t, 10)
		led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventStarted})
		led.putEvents(10, ledger.EventRecord{ID: 5, Item: 10, Event: ledger.EventSubmitted})
		led.putItem(ledger.Item{ID: 11, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventLanded, Ended: true, EndedAt: now.Add(-time.Hour)})
		led.putEvents(11, ledger.EventRecord{ID: 20, Item: 11, Event: ledger.EventSubmitted})
		led.putItem(ledger.Item{ID: 12, Project: 1, Kind: ledger.KindTask, Status: ledger.EventStarted})
		led.putEvents(12, ledger.EventRecord{ID: 30, Item: 12, Event: ledger.EventSubmitted})
		led.putSize(5, ready(1, 0))
		led.putSize(20, ready(2, 0))
		led.putSize(30, ready(3, 0))

		in, _, _ := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now, Rules: rSubmitted})
		if len(in.Sizes) != 0 {
			t.Errorf("Sizes = %+v, want empty", in.Sizes)
		}
		if got := len(gatherCallsByMethod(led.calls, "SizeOfMany")); got != 0 {
			t.Errorf("SizeOfMany calls = %d, want 0", got)
		}
	})

	t.Run("computed baseline from registered projects filters submissions", func(t *testing.T) {
		t.Parallel()
		db, led, ext, svc := newGatherService(t, now)
		ext.putProject(project)
		other := external.Project{ID: 2, Name: "example/other", Target: "main"}
		ext.putProject(other)
		led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventStarted})
		led.putItem(ledger.Item{ID: 20, Project: 2, Kind: ledger.KindUnit, Status: ledger.EventStarted})
		led.putEvents(10, ledger.EventRecord{ID: 20, Item: 10, Event: ledger.EventSubmitted})
		led.putEvents(20, ledger.EventRecord{ID: 50, Item: 20, Event: ledger.EventCreated})
		led.putSize(20, ready(3500, 0))

		in, _, _ := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now, Rules: rSubmitted})
		if in.LimitsBaseline != 50 {
			t.Errorf("LimitsBaseline = %d, want 50", in.LimitsBaseline)
		}
		if len(in.Sizes) != 0 {
			t.Errorf("Sizes = %+v, want empty", in.Sizes)
		}
		if got := len(gatherCallsByMethod(led.calls, "SizeOfMany")); got != 0 {
			t.Errorf("SizeOfMany calls = %d, want 0", got)
		}
		if got := cpExternalMethodCount(ext, "List"); got != 1 {
			t.Errorf("external.List calls = %d, want 1", got)
		}
	})

	t.Run("provided baseline overrides saved position", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name     string
			provided ledger.EventID
			selected bool
		}{
			{name: "smaller baseline selects submission", provided: 5, selected: true},
			{name: "larger baseline filters submission", provided: 30, selected: false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				db, led, _, svc := newFixture(t, 10)
				led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventStarted})
				led.putEvents(10, ledger.EventRecord{ID: 20, Item: 10, Event: ledger.EventSubmitted})
				want := ready(3500, 0)
				led.putSize(20, want)
				baseline := tc.provided

				in, _, _ := gatherRunTx(t, db, svc, gatherRequest{
					Project: project, Now: now, Rules: rSubmitted, LimitsBaseline: &baseline,
				})
				if in.LimitsBaseline != tc.provided {
					t.Errorf("LimitsBaseline = %d, want %d", in.LimitsBaseline, tc.provided)
				}
				calls := gatherCallsByMethod(led.calls, "SizeOfMany")
				if tc.selected {
					if wantSizes := map[ledger.EventID]ledger.Size{20: want}; !reflect.DeepEqual(in.Sizes, wantSizes) {
						t.Errorf("Sizes = %+v, want %+v", in.Sizes, wantSizes)
					}
					if len(calls) != 1 || !slices.Equal(calls[0].EventIDs, []ledger.EventID{20}) {
						t.Errorf("SizeOfMany calls = %+v, want one for event 20", calls)
					}
				} else {
					if len(in.Sizes) != 0 {
						t.Errorf("Sizes = %+v, want empty", in.Sizes)
					}
					if len(calls) != 0 {
						t.Errorf("SizeOfMany calls = %+v, want none", calls)
					}
				}
			})
		}
	})
}
