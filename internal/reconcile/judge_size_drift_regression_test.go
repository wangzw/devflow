package reconcile

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

func sdRegressionFixture(t *testing.T, title string, issue int, plan map[string]float64, size ledger.Size) (*judgeFixture, ledger.ItemID, ledger.EventID, ledger.EventID) {
	t.Helper()
	f := newJudgeFixture(judgeSharedNow())
	f.in.Rules = advisoryRules(advSizeDriftDefault)
	unit := f.item(ledger.KindUnit, 0, issue, title)
	dispatch := f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched, Metrics: plan})
	submitted := f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
	sdSetSize(f, submitted, size)
	return f, unit, dispatch, submitted
}

func sdCategorySize(code, test, docs, generated, codeFiles, testFiles, docsFiles, generatedFiles int) ledger.Size {
	return ledger.Size{
		State:     ledger.SizeReady,
		Code:      external.Lines{Added: code, Files: codeFiles},
		Test:      external.Lines{Added: test, Files: testFiles},
		Docs:      external.Lines{Added: docs, Files: docsFiles},
		Generated: external.Lines{Added: generated, Files: generatedFiles},
	}
}

func sdSize737() ledger.Size {
	return sdCategorySize(727, 10000, 10000, 10500, 1, 1, 1, 1)
}

func sdSize754() ledger.Size {
	return sdCategorySize(7359, 500, 500, 0, 1, 12, 10, 11)
}

func sdSize755() ledger.Size {
	return sdCategorySize(2636, 1000, 0, 0, 1, 5, 7, 7)
}

func sdRequireCandidate(t *testing.T, f *judgeFixture, unit ledger.ItemID, wantBasis string, wantFacts, notFacts []string, planEvent, submittedEvent ledger.EventID) candidate {
	t.Helper()
	j := advJudge(f)
	if len(j.Found) != 1 || advCountKind(j, KindSizeDrift) != 1 || len(j.Frozen) != 0 {
		t.Fatalf("judgement = %+v, want one size-drift candidate and no frozen keys", j)
	}
	cand := advCandidateByKey(t, j, KindSizeDrift, "item/"+fmt.Sprint(unit)+"/size-drift")
	if cand.Kind != KindSizeDrift || cand.Project != 1 || cand.Item != unit ||
		!slices.Equal(cand.Tell, []rules.Role{rules.RoleOwner}) || len(cand.Sources) != 0 || len(cand.Tips) != 0 {
		t.Errorf("candidate = %+v, want unit %d owner size-drift without sources or tips", cand, unit)
	}
	if cand.Basis != wantBasis {
		t.Errorf("Basis = %q, want %q", cand.Basis, wantBasis)
	}
	for _, want := range wantFacts {
		if !strings.Contains(cand.Text, want) {
			t.Errorf("Text = %q, want %q", cand.Text, want)
		}
	}
	for _, forbidden := range notFacts {
		if strings.Contains(cand.Text, forbidden) {
			t.Errorf("Text = %q, must not contain %q", cand.Text, forbidden)
		}
	}
	for _, forbidden := range []string{"should", "split", "session", "owner"} {
		if strings.Contains(cand.Text, forbidden) {
			t.Errorf("Text = %q, must not contain %q", cand.Text, forbidden)
		}
	}
	for _, want := range []string{
		"thresholds: ratio 2, min-code-lines 500, min-review-lines 1000, min-files 10",
		fmt.Sprintf("(plan event %d, submitted event %d)", planEvent, submittedEvent),
	} {
		if !strings.Contains(cand.Text, want) {
			t.Errorf("Text = %q, want %q", cand.Text, want)
		}
	}
	return cand
}

// TestSizeDriftRegressionShapes checks size-drift against the historical #737,
// #754 and #755 shapes, the dimension and threshold boundaries, and a read-only
// ledger snapshot around a check.
func TestSizeDriftRegressionShapes(t *testing.T) {
	t.Parallel()

	t.Run("historical shapes", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name     string
			title    string
			issue    int
			plan     map[string]float64
			size     ledger.Size
			suffix   string
			want     []string
			notFacts []string
		}{
			{
				name:   "737 code and review drift",
				title:  "Export to CSV",
				issue:  737,
				plan:   sdPlanMetrics(200, 200, 20),
				size:   sdSize737(),
				suffix: ";code:200:727;review:200:30500;files:20:4",
				want: []string{
					"Unit 1 (example/app#737 Export to CSV)",
					"plan estimated 200 code lines, submitted changed 727",
					"plan estimated 200 review lines, submitted changed 30500",
				},
				notFacts: []string{"plan estimated 20 files"},
			},
			{
				name:   "754 code and files drift",
				title:  "Now view",
				issue:  754,
				plan:   sdPlanMetrics(1670, 1000, 12),
				size:   sdSize754(),
				suffix: ";code:1670:7359;review:1000:1000;files:12:34",
				want: []string{
					"Unit 1 (example/app#754 Now view)",
					"plan estimated 1670 code lines, submitted changed 7359",
					"plan estimated 12 files, submitted changed 34",
				},
				notFacts: []string{"review lines, submitted changed"},
			},
			{
				name:   "755 code drift",
				title:  "Work view",
				issue:  755,
				plan:   sdPlanMetrics(900, 1000, 20),
				size:   sdSize755(),
				suffix: ";code:900:2636;review:1000:1000;files:20:20",
				want: []string{
					"Unit 1 (example/app#755 Work view)",
					"plan estimated 900 code lines, submitted changed 2636",
				},
				notFacts: []string{"review lines, submitted changed", "files, submitted changed"},
			},
		}
		for _, tc := range cases {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				f, unit, dispatch, submitted := sdRegressionFixture(t, tc.title, tc.issue, tc.plan, tc.size)
				wantBasis := "plan:" + fmt.Sprint(dispatch) + ";submitted:" + fmt.Sprint(submitted) + tc.suffix
				sdRequireCandidate(t, f, unit, wantBasis, tc.want, tc.notFacts, dispatch, submitted)
			})
		}
	})

	t.Run("each dimension triggers alone", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name     string
			plan     map[string]float64
			size     ledger.Size
			suffix   string
			want     string
			notFacts []string
		}{
			{
				name:     "code only",
				plan:     sdPlanMetrics(200, 1000, 50),
				size:     sdCategorySize(727, 1000, 0, 0, 1, 5, 7, 7),
				suffix:   ";code:200:727;review:1000:1000;files:50:20",
				want:     "plan estimated 200 code lines, submitted changed 727",
				notFacts: []string{"review lines, submitted changed", "files, submitted changed"},
			},
			{
				name:     "review only",
				plan:     sdPlanMetrics(1000, 200, 50),
				size:     sdCategorySize(727, 10000, 10000, 10500, 1, 1, 1, 1),
				suffix:   ";code:1000:727;review:200:30500;files:50:4",
				want:     "plan estimated 200 review lines, submitted changed 30500",
				notFacts: []string{"code lines, submitted changed", "files, submitted changed"},
			},
			{
				name:     "files only",
				plan:     sdPlanMetrics(3000, 2000, 12),
				size:     sdCategorySize(2636, 500, 500, 0, 1, 12, 10, 11),
				suffix:   ";code:3000:2636;review:2000:1000;files:12:34",
				want:     "plan estimated 12 files, submitted changed 34",
				notFacts: []string{"code lines, submitted changed", "review lines, submitted changed"},
			},
		}
		for _, tc := range cases {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				f, unit, dispatch, submitted := sdRegressionFixture(t, "Dimension unit", 44, tc.plan, tc.size)
				wantBasis := "plan:" + fmt.Sprint(dispatch) + ";submitted:" + fmt.Sprint(submitted) + tc.suffix
				sdRequireCandidate(t, f, unit, wantBasis, []string{tc.want}, tc.notFacts, dispatch, submitted)
			})
		}
	})

	t.Run("threshold boundaries", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name       string
			plan       map[string]float64
			size       ledger.Size
			want       bool
			wantSuffix string
		}{
			{
				name: "actual below min floor",
				plan: map[string]float64{"plan-code-lines": 100},
				size: sdCategorySize(499, 0, 0, 0, 1, 0, 0, 0),
			},
			{
				name: "actual above floor but not above ratio product",
				plan: map[string]float64{"plan-code-lines": 400},
				size: sdCategorySize(700, 0, 0, 0, 1, 0, 0, 0),
			},
			{
				name: "actual equals ratio product",
				plan: map[string]float64{"plan-code-lines": 250},
				size: sdCategorySize(500, 0, 0, 0, 1, 0, 0, 0),
			},
			{
				name:       "actual one above ratio product",
				plan:       map[string]float64{"plan-code-lines": 250},
				size:       sdCategorySize(501, 0, 0, 0, 1, 0, 0, 0),
				want:       true,
				wantSuffix: ";code:250:501",
			},
			{
				name:       "zero plan at floor triggers",
				plan:       map[string]float64{"plan-code-lines": 0},
				size:       sdCategorySize(500, 0, 0, 0, 1, 0, 0, 0),
				want:       true,
				wantSuffix: ";code:0:500",
			},
			{
				name: "zero plan below floor does not trigger",
				plan: map[string]float64{"plan-code-lines": 0},
				size: sdCategorySize(499, 0, 0, 0, 1, 0, 0, 0),
			},
			{
				name: "review below floor",
				plan: map[string]float64{"plan-review-lines": 100},
				size: sdCategorySize(0, 999, 0, 0, 0, 1, 0, 0),
			},
			{
				name: "files below floor",
				plan: map[string]float64{"plan-files": 1},
				size: sdCategorySize(0, 0, 0, 0, 0, 0, 0, 9),
			},
			{
				name:       "files at floor and above ratio product",
				plan:       map[string]float64{"plan-files": 4},
				size:       sdCategorySize(0, 0, 0, 0, 2, 2, 3, 3),
				want:       true,
				wantSuffix: ";files:4:10",
			},
			{
				name: "missing all plan dimensions does not trigger",
				plan: map[string]float64{},
				size: sdCategorySize(9000, 9000, 9000, 9000, 20, 20, 20, 20),
			},
		}
		for _, tc := range cases {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				f, unit, dispatch, submitted := sdRegressionFixture(t, "Boundary unit", 44, tc.plan, tc.size)
				j := advJudge(f)
				if !tc.want {
					if len(j.Found) != 0 || len(j.Frozen) != 0 {
						t.Fatalf("judgement = %+v, want no candidates or frozen keys", j)
					}
					return
				}
				wantBasis := "plan:" + fmt.Sprint(dispatch) + ";submitted:" + fmt.Sprint(submitted) + tc.wantSuffix
				sdRequireCandidate(t, f, unit, wantBasis, nil, nil, dispatch, submitted)
			})
		}
	})

	t.Run("missing plan dimension is skipped", func(t *testing.T) {
		t.Parallel()
		f, unit, dispatch, submitted := sdRegressionFixture(t, "Old plan", 44,
			map[string]float64{"plan-code-lines": 200}, sdSize737())
		wantBasis := "plan:" + fmt.Sprint(dispatch) + ";submitted:" + fmt.Sprint(submitted) + ";code:200:727"
		sdRequireCandidate(t, f, unit, wantBasis,
			[]string{"plan estimated 200 code lines, submitted changed 727"},
			[]string{"review lines, submitted changed", "files, submitted changed"},
			dispatch, submitted)
	})

	t.Run("multiple exceeded dimensions in one anomaly", func(t *testing.T) {
		t.Parallel()
		f, unit, dispatch, submitted := sdRegressionFixture(t, "All dimensions", 44,
			sdPlanMetrics(200, 200, 12), sdCategorySize(727, 10000, 10000, 10500, 1, 12, 10, 11))
		wantBasis := "plan:" + fmt.Sprint(dispatch) + ";submitted:" + fmt.Sprint(submitted) + ";code:200:727;review:200:30500;files:12:34"
		sdRequireCandidate(t, f, unit, wantBasis,
			[]string{
				"plan estimated 200 code lines, submitted changed 727",
				"plan estimated 200 review lines, submitted changed 30500",
				"plan estimated 12 files, submitted changed 34",
			}, nil, dispatch, submitted)
	})

	t.Run("read-only ledger snapshot", func(t *testing.T) {
		t.Parallel()
		now := checkBase
		f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 0})
		f.addProject(1, "example/app")
		f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
		f.led.putOwners(1, 101)
		f.led.putItem(ledger.Item{
			ID: 20, Project: 1, Kind: ledger.KindTask, Title: "Parent task",
			Owner: 301, Status: ledger.EventCompleted, StatusAt: now.Add(-4 * time.Hour),
			Ended: true, EndedAt: now.Add(-4 * time.Hour),
		})
		f.led.putEvents(20, ledger.EventRecord{
			ID: 9, Item: 20, Event: ledger.EventCompleted, ChangesStatus: true, At: now.Add(-4 * time.Hour),
		})
		shapes := []struct {
			id     ledger.ItemID
			issue  int
			title  string
			event  ledger.EventID
			plan   map[string]float64
			size   ledger.Size
			key    string
			facts  []string
			absent []string
		}{
			{
				id: 10, issue: 737, title: "Export to CSV", event: 100,
				plan: sdPlanMetrics(200, 200, 20), size: sdSize737(),
				key: "item/10/size-drift",
				facts: []string{
					"plan estimated 200 code lines, submitted changed 727",
					"plan estimated 200 review lines, submitted changed 30500",
					"(plan event 101, submitted event 102)",
				},
				absent: []string{"plan estimated 20 files"},
			},
			{
				id: 11, issue: 754, title: "Now view", event: 200,
				plan: sdPlanMetrics(1670, 1000, 12), size: sdSize754(),
				key: "item/11/size-drift",
				facts: []string{
					"plan estimated 1670 code lines, submitted changed 7359",
					"plan estimated 12 files, submitted changed 34",
					"(plan event 201, submitted event 202)",
				},
				absent: []string{"review lines, submitted changed"},
			},
			{
				id: 12, issue: 755, title: "Work view", event: 300,
				plan: sdPlanMetrics(900, 1000, 20), size: sdSize755(),
				key: "item/12/size-drift",
				facts: []string{
					"plan estimated 900 code lines, submitted changed 2636",
					"(plan event 301, submitted event 302)",
				},
				absent: []string{"review lines, submitted changed", "files, submitted changed"},
			},
		}
		for _, shape := range shapes {
			f.led.putItem(ledger.Item{
				ID: shape.id, Project: 1, Kind: ledger.KindUnit, Issue: shape.issue, Title: shape.title,
				Owner: 101, Status: ledger.EventSubmitted, StatusAt: now.Add(-time.Hour), StepStartedAt: now.Add(-time.Hour),
			})
			dispatch := shape.event + 1
			submitted := shape.event + 2
			f.led.putEvents(shape.id,
				ledger.EventRecord{ID: shape.event, Item: shape.id, Event: ledger.EventCreated, ChangesStatus: true, At: now.Add(-3 * time.Hour)},
				ledger.EventRecord{ID: dispatch, Item: shape.id, Event: ledger.EventDispatched, ChangesStatus: true, At: now.Add(-2 * time.Hour), Metrics: shape.plan},
				ledger.EventRecord{ID: submitted, Item: shape.id, Event: ledger.EventSubmitted, ChangesStatus: true, At: now.Add(-time.Hour)},
			)
			f.led.putSize(submitted, shape.size)
			f.led.putDeps(shape.id, ledger.Dependency{On: 20, Until: ledger.EventCompleted, Blocks: ledger.StepStart, Met: true})
		}

		r := checkEmptyRules(t)
		r.Advisories = []rules.Advisory{advSizeDriftDefault}
		wantLedger := sdLedgerState(f.led)
		wantExt := sdExternalState(f.ext)
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: r}); err != nil {
			t.Fatalf("check: %v", err)
		}
		sdAssertLedgerUnchanged(t, f.led, wantLedger)
		sdAssertExternalUnchanged(t, f.ext, wantExt)
		if f.led.decisionCalls != 0 {
			t.Errorf("decision calls = %d, want 0", f.led.decisionCalls)
		}

		rows := loadCheckAnomalies(t, f.db)
		if len(rows) != len(shapes) {
			t.Fatalf("anomalies = %+v, want %d size-drift rows", rows, len(shapes))
		}
		byKey := make(map[string]anomalyRow, len(rows))
		for _, row := range rows {
			if row.Kind != KindSizeDrift || row.ClearedAt != nil || row.DismissedAt != nil {
				t.Errorf("row = %+v, want active size-drift", row)
			}
			byKey[row.Key] = row
		}
		for _, shape := range shapes {
			row, ok := byKey[shape.key]
			if !ok {
				t.Errorf("missing anomaly key %q in %+v", shape.key, rows)
				continue
			}
			for _, want := range shape.facts {
				if !strings.Contains(row.Text, want) {
					t.Errorf("row %s text = %q, want %q", shape.key, row.Text, want)
				}
			}
			for _, forbidden := range shape.absent {
				if strings.Contains(row.Text, forbidden) {
					t.Errorf("row %s text = %q, must not contain %q", shape.key, row.Text, forbidden)
				}
			}
		}
	})
}
