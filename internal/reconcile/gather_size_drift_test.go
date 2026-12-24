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

// TestGatherSizeDriftSizes checks which submissions gather collects sizes for
// when the size-drift advisory is configured.
func TestGatherSizeDriftSizes(t *testing.T) {
	t.Parallel()

	const (
		sizeDriftYAML = "advisories:\n  - {check: size-drift, ratio: 2, min-code-lines: 500, min-review-lines: 1000, min-files: 10}\n"
		limitOnlyYAML = "limits:\n  - {limit: submitted-code-lines, max: 3000}\n"
		otherAdvisory = "advisories:\n  - {check: parallelism, min-ready: 4, max-active: 1, min-age: 1h}\n"
	)
	now := time.Date(2026, 8, 11, 9, 10, 11, 0, time.UTC)
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	rDrift := lpParseRules(t, sizeDriftYAML)
	rLimit := lpParseRules(t, limitOnlyYAML)
	rBoth := lpParseRules(t, limitOnlyYAML+sizeDriftYAML)
	rOther := lpParseRules(t, otherAdvisory)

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
	sizeCalls := func(led *fakeLedger) []ledgerStandInCall {
		return gatherCallsByMethod(led.calls, "SizeOfMany")
	}
	gotIDs := func(call ledgerStandInCall) []ledger.EventID {
		ids := slices.Clone(call.EventIDs)
		slices.Sort(ids)
		return ids
	}

	t.Run("reads latest submitted of open units regardless of baseline", func(t *testing.T) {
		t.Parallel()
		db, led, ext, svc := newFixture(t, 100)
		led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventStarted})
		led.putEvents(10,
			ledger.EventRecord{ID: 5, Item: 10, Event: ledger.EventDispatched},
			ledger.EventRecord{ID: 20, Item: 10, Event: ledger.EventSubmitted},
			ledger.EventRecord{ID: 30, Item: 10, Event: ledger.EventSubmitted},
		)
		led.putItem(ledger.Item{ID: 11, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventStarted})
		led.putEvents(11,
			ledger.EventRecord{ID: 8, Item: 11, Event: ledger.EventSubmitted},
			ledger.EventRecord{ID: 12, Item: 11, Event: ledger.EventReopened},
			ledger.EventRecord{ID: 15, Item: 11, Event: ledger.EventSubmitted},
			ledger.EventRecord{ID: 40, Item: 11, Event: ledger.EventSubmitted},
		)
		led.putItem(ledger.Item{ID: 12, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventReopened})
		led.putEvents(12,
			ledger.EventRecord{ID: 6, Item: 12, Event: ledger.EventSubmitted},
			ledger.EventRecord{ID: 9, Item: 12, Event: ledger.EventReopened},
		)
		led.putItem(ledger.Item{ID: 13, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventStarted})
		led.putEvents(13, ledger.EventRecord{ID: 7, Item: 13, Event: ledger.EventCreated})
		led.putItem(ledger.Item{ID: 14, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventLanded, Ended: true, EndedAt: now.Add(-time.Hour)})
		led.putEvents(14, ledger.EventRecord{ID: 50, Item: 14, Event: ledger.EventSubmitted})
		led.putItem(ledger.Item{ID: 15, Project: 1, Kind: ledger.KindTask, Status: ledger.EventStarted})
		led.putEvents(15, ledger.EventRecord{ID: 60, Item: 15, Event: ledger.EventSubmitted})
		led.putItem(ledger.Item{ID: 16, Parent: 10, Project: 1, Kind: ledger.KindWorkItem, Status: ledger.EventStarted})
		led.putEvents(16, ledger.EventRecord{ID: 70, Item: 16, Event: ledger.EventSubmitted})
		led.putItem(ledger.Item{ID: 18, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventStarted})
		led.putEvents(18,
			ledger.EventRecord{ID: 2, Item: 18, Event: ledger.EventDispatched},
			ledger.EventRecord{ID: 3, Item: 18, Event: ledger.EventSubmitted},
		)
		led.putItem(ledger.Item{ID: 19, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventStarted})
		led.putEvents(19,
			ledger.EventRecord{ID: 11, Item: 19, Event: ledger.EventSubmitted},
			ledger.EventRecord{ID: 13, Item: 19, Event: ledger.EventDispatched},
		)
		for _, id := range []ledger.EventID{3, 6, 8, 11, 15, 20, 30, 40, 50, 60, 70} {
			led.putSize(id, ready(999, 0))
		}
		want30 := ready(100, 20)
		want40 := ready(200, 0)
		want3 := ready(5, 1)
		want11 := ready(10, 2)
		led.putSize(30, want30)
		led.putSize(40, want40)
		led.putSize(3, want3)
		led.putSize(11, want11)

		in, _, tx := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now, Rules: rDrift})
		wantSizes := map[ledger.EventID]ledger.Size{30: want30, 40: want40, 3: want3, 11: want11}
		if !reflect.DeepEqual(in.Sizes, wantSizes) {
			t.Errorf("Sizes = %+v, want %+v", in.Sizes, wantSizes)
		}
		calls := sizeCalls(led)
		if len(calls) != 1 {
			t.Fatalf("SizeOfMany calls = %d, want 1", len(calls))
		}
		if ids := gotIDs(calls[0]); !slices.Equal(ids, []ledger.EventID{3, 11, 30, 40}) {
			t.Errorf("SizeOfMany events = %v, want [3 11 30 40]", ids)
		}
		if got := len(gatherCallsByMethod(led.calls, "SizeOf")); got != 0 {
			t.Errorf("SizeOf calls = %d, want 0", got)
		}
		gatherAssertSameTx(t, tx, led, ext)
	})

	t.Run("preserves all size states", func(t *testing.T) {
		t.Parallel()
		db, led, _, svc := newFixture(t, 10)
		want := map[ledger.EventID]ledger.Size{
			20: {State: ledger.SizePending},
			25: {State: ledger.SizeUnavailable},
			30: {State: ledger.SizeNoCommits},
			35: ready(120, 30),
		}
		for i, event := range []ledger.EventID{20, 25, 30, 35} {
			unit := ledger.ItemID(10 + i)
			led.putItem(ledger.Item{ID: unit, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventStarted})
			led.putEvents(unit, ledger.EventRecord{ID: event, Item: unit, Event: ledger.EventSubmitted})
			led.putSize(event, want[event])
		}

		in, _, _ := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now, Rules: rDrift})
		if !reflect.DeepEqual(in.Sizes, want) {
			t.Errorf("Sizes = %+v, want %+v", in.Sizes, want)
		}
		calls := sizeCalls(led)
		if len(calls) != 1 || !slices.Equal(gotIDs(calls[0]), []ledger.EventID{20, 25, 30, 35}) {
			t.Errorf("SizeOfMany calls = %+v, want one for [20 25 30 35]", calls)
		}
	})

	t.Run("merges deduplicated drift and limit events into one call", func(t *testing.T) {
		t.Parallel()
		db, led, _, svc := newFixture(t, 10)
		led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventStarted})
		led.putEvents(10, ledger.EventRecord{ID: 20, Item: 10, Event: ledger.EventSubmitted})
		led.putItem(ledger.Item{ID: 11, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventReopened})
		led.putEvents(11,
			ledger.EventRecord{ID: 15, Item: 11, Event: ledger.EventSubmitted},
			ledger.EventRecord{ID: 16, Item: 11, Event: ledger.EventReopened},
		)
		led.putItem(ledger.Item{ID: 12, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventStarted})
		led.putEvents(12,
			ledger.EventRecord{ID: 5, Item: 12, Event: ledger.EventSubmitted},
			ledger.EventRecord{ID: 8, Item: 12, Event: ledger.EventReopened},
			ledger.EventRecord{ID: 25, Item: 12, Event: ledger.EventSubmitted},
		)
		led.putItem(ledger.Item{ID: 13, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventStarted})
		led.putEvents(13, ledger.EventRecord{ID: 6, Item: 13, Event: ledger.EventSubmitted})
		led.putItem(ledger.Item{ID: 14, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventStarted})
		led.putEvents(14, ledger.EventRecord{ID: 10, Item: 14, Event: ledger.EventSubmitted})
		want := make(map[ledger.EventID]ledger.Size)
		for _, id := range []ledger.EventID{6, 10, 15, 20, 25} {
			size := ready(int(id), 0)
			led.putSize(id, size)
			want[id] = size
		}

		in, _, _ := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now, Rules: rBoth})
		if !reflect.DeepEqual(in.Sizes, want) {
			t.Errorf("Sizes = %+v, want %+v", in.Sizes, want)
		}
		calls := sizeCalls(led)
		if len(calls) != 1 {
			t.Fatalf("SizeOfMany calls = %d, want 1", len(calls))
		}
		if ids := gotIDs(calls[0]); !slices.Equal(ids, []ledger.EventID{6, 10, 15, 20, 25}) {
			t.Errorf("SizeOfMany events = %v, want [6 10 15 20 25]", ids)
		}
	})

	t.Run("limit only keeps baseline filtering", func(t *testing.T) {
		t.Parallel()
		db, led, _, svc := newFixture(t, 10)
		led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventStarted})
		led.putEvents(10,
			ledger.EventRecord{ID: 5, Item: 10, Event: ledger.EventSubmitted},
			ledger.EventRecord{ID: 20, Item: 10, Event: ledger.EventSubmitted},
		)
		led.putItem(ledger.Item{ID: 11, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventStarted})
		led.putEvents(11, ledger.EventRecord{ID: 8, Item: 11, Event: ledger.EventSubmitted})
		led.putItem(ledger.Item{ID: 12, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventStarted})
		led.putEvents(12, ledger.EventRecord{ID: 12, Item: 12, Event: ledger.EventSubmitted})
		want20 := ready(20, 0)
		want12 := ready(12, 0)
		led.putSize(20, want20)
		led.putSize(12, want12)

		in, _, _ := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now, Rules: rLimit})
		wantSizes := map[ledger.EventID]ledger.Size{20: want20, 12: want12}
		if !reflect.DeepEqual(in.Sizes, wantSizes) {
			t.Errorf("Sizes = %+v, want %+v", in.Sizes, wantSizes)
		}
		calls := sizeCalls(led)
		if len(calls) != 1 || !slices.Equal(gotIDs(calls[0]), []ledger.EventID{12, 20}) {
			t.Errorf("SizeOfMany calls = %+v, want one for [12 20]", calls)
		}
	})

	t.Run("no size-drift and no limits skips size lookup", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			rules *rules.Rules
		}{
			{name: "invalid rules", rules: nil},
			{name: "no limits or advisories", rules: checkEmptyRules(t)},
			{name: "other advisory only", rules: rOther},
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
				if got := len(sizeCalls(led)); got != 0 {
					t.Errorf("SizeOfMany calls = %d, want 0", got)
				}
			})
		}
	})

	t.Run("size error fails gather", func(t *testing.T) {
		t.Parallel()
		sentinel := errors.New("size failure")
		db, led, ext, svc := newGatherService(t, now)
		ext.putProject(project)
		led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Status: ledger.EventStarted})
		led.putEvents(10, ledger.EventRecord{ID: 20, Item: 10, Event: ledger.EventSubmitted})
		svc.ledger = &partialSizeLedger{
			fakeLedger: led,
			sizes: map[ledger.EventID]ledger.Size{
				20: ready(3500, 0),
				99: ready(100, 0),
			},
			err: sentinel,
		}
		in, _, err := gatherTry(t, db, svc, gatherRequest{Project: project, Now: now, Rules: rDrift})
		if !errors.Is(err, sentinel) {
			t.Fatalf("gather error = %v, want %v", err, sentinel)
		}
		if len(in.Sizes) != 0 {
			t.Errorf("Sizes on error = %+v, want empty", in.Sizes)
		}
		calls := sizeCalls(led)
		if len(calls) != 1 || !slices.Equal(calls[0].EventIDs, []ledger.EventID{20}) {
			t.Errorf("SizeOfMany calls = %+v, want one for event 20", calls)
		}
	})

	t.Run("size error leaves no partial sizes", func(t *testing.T) {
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
			Rules: rDrift,
			Items: []ledger.Item{{ID: 10, Project: 1, Kind: ledger.KindUnit}},
			Events: map[ledger.ItemID][]ledger.EventRecord{
				10: {{ID: 20, Item: 10, Event: ledger.EventSubmitted}},
			},
			Sizes: map[ledger.EventID]ledger.Size{},
		}
		err := dbtx.Read(t.Context(), db, func(tx *gorm.DB) error {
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
		calls := sizeCalls(led)
		if len(calls) != 1 || !slices.Equal(calls[0].EventIDs, []ledger.EventID{20}) {
			t.Errorf("SizeOfMany calls = %+v, want one for event 20", calls)
		}
	})
}
