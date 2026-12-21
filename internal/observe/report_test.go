package observe

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/train"
)

func reportFloatPtr(value float64) *float64 { return &value }

func reportStringPtr(value string) *string { return &value }

// TestReportProjectTargetAndTotals checks full target projection, optional
// fields, raw JSON preservation and the empty report view wire shape.
func TestReportProjectTargetAndTotals(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	landedAt := t0.Add(-10 * time.Minute)
	voidedAt := t0.Add(-20 * time.Minute)
	since := t0.Add(-30 * time.Minute)
	closed := t0.Add(-5 * time.Minute)
	failureChecks := []train.FailureCheck{{
		Check:      "unit",
		AppID:      15368,
		Source:     "check_run",
		RunID:      viewsInt64Ptr(77),
		Job:        reportStringPtr("unit"),
		Tests:      []string{"TestObserveReport"},
		Conclusion: reportStringPtr("failure"),
	}}
	performance := train.ReportPerformance{
		Histograms: []train.ReportHistogram{{
			Name:       "devflow_check_run_duration_seconds",
			Labels:     map[string]string{"result": "passed"},
			Bounds:     []float64{1, 5},
			Counts:     []uint64{1, 2, 2},
			SumSeconds: 4.5,
			Count:      2,
			P50Seconds: 1,
			P90Seconds: 5,
			P99Seconds: 5,
		}},
		Jobs: []train.ReportJob{{
			Name:          "unit",
			Runs:          4,
			Passed:        3,
			Failed:        1,
			MedianSeconds: 2,
			P90Seconds:    4,
		}},
	}
	hasMore := train.ReportHasMore{Landed: true, Voided: true, Breakages: false}
	source := train.ReportResponse{
		Target: "main",
		From:   t0.Add(-time.Hour),
		To:     t0,
		Landed: []train.ReportLanded{{
			SegmentID:       9,
			Tag:             "issue-41",
			Base:            "b1",
			Head:            "h1",
			LandedAt:        landedAt,
			DurationSeconds: 7,
		}},
		Voided: []train.ReportVoided{{
			SegmentID:    10,
			Tag:          "issue-42",
			Reason:       "cancelled",
			ReasonDetail: "detail",
			VoidedAt:     voidedAt,
		}},
		Checks: train.ReportChecks{Runs: 4, Passed: 3, Failed: 1, MedianRunSeconds: 9},
		Rates: train.ReportRates{
			FirstPass:               reportFloatPtr(0.75),
			FirstPassNumerator:      3,
			FirstPassDenominator:    4,
			MedianTimeToLandSeconds: 11,
		},
		Breakages: []train.ReportBreakage{
			{Since: since, Failing: failureChecks, ClosedAt: &closed},
			{Since: since, Failing: []train.FailureCheck{}},
			{Since: since, Failing: nil},
		},
		Retries:       2,
		UrgentInserts: 1,
		Performance:   performance,
		HasMore:       hasMore,
	}

	projected := projectTargetReport("main", source)
	if projected.Target != "main" {
		t.Errorf("Target = %q, want main", projected.Target)
	}
	if len(projected.Landed) != 1 {
		t.Fatalf("len(Landed) = %d, want 1", len(projected.Landed))
	}
	landed := projected.Landed[0]
	if landed.SegmentID != 9 || landed.Tag != "issue-41" || landed.Base != "b1" || landed.Head != "h1" ||
		!landed.LandedAt.Equal(landedAt) || landed.DurationSeconds != 7 {
		t.Errorf("Landed[0] = %+v", landed)
	}
	if len(projected.Voided) != 1 {
		t.Fatalf("len(Voided) = %d, want 1", len(projected.Voided))
	}
	voided := projected.Voided[0]
	if voided.SegmentID != 10 || voided.Tag != "issue-42" || voided.Reason != "cancelled" ||
		voided.ReasonDetail != "detail" || !voided.VoidedAt.Equal(voidedAt) {
		t.Errorf("Voided[0] = %+v", voided)
	}
	if projected.Checks != (reportChecks{Runs: 4, Passed: 3, Failed: 1, MedianRunSeconds: 9}) {
		t.Errorf("Checks = %+v", projected.Checks)
	}
	if projected.Rates.FirstPass == nil || *projected.Rates.FirstPass != 0.75 ||
		projected.Rates.FirstPassNumerator != 3 || projected.Rates.FirstPassDenominator != 4 ||
		projected.Rates.MedianTimeToLandSeconds != 11 {
		t.Errorf("Rates = %+v", projected.Rates)
	}
	if projected.Retries != 2 || projected.UrgentInserts != 1 {
		t.Errorf("Retries/UrgentInserts = %d/%d, want 2/1", projected.Retries, projected.UrgentInserts)
	}
	if len(projected.Breakages) != 3 {
		t.Fatalf("len(Breakages) = %d, want 3", len(projected.Breakages))
	}
	if projected.Breakages[0].ClosedAt == nil || !projected.Breakages[0].ClosedAt.Equal(closed) {
		t.Errorf("Breakages[0].ClosedAt = %v, want %v", projected.Breakages[0].ClosedAt, closed)
	}
	if projected.Breakages[1].ClosedAt != nil {
		t.Errorf("Breakages[1].ClosedAt = %v, want nil", projected.Breakages[1].ClosedAt)
	}
	wantFailing, err := json.Marshal(failureChecks)
	if err != nil {
		t.Fatalf("marshal failure checks: %v", err)
	}
	if string(projected.Breakages[0].Failing) != string(wantFailing) {
		t.Errorf("Breakages[0].Failing = %s, want %s", projected.Breakages[0].Failing, wantFailing)
	}
	if string(projected.Breakages[1].Failing) != "[]" {
		t.Errorf("Breakages[1].Failing = %s, want []", projected.Breakages[1].Failing)
	}
	if string(projected.Breakages[2].Failing) != "null" {
		t.Errorf("Breakages[2].Failing = %s, want null", projected.Breakages[2].Failing)
	}
	wantPerformance, err := json.Marshal(performance)
	if err != nil {
		t.Fatalf("marshal performance: %v", err)
	}
	if string(projected.Performance) != string(wantPerformance) {
		t.Errorf("Performance = %s, want %s", projected.Performance, wantPerformance)
	}
	wantHasMore, err := json.Marshal(hasMore)
	if err != nil {
		t.Fatalf("marshal has_more: %v", err)
	}
	if string(projected.HasMore) != string(wantHasMore) {
		t.Errorf("HasMore = %s, want %s", projected.HasMore, wantHasMore)
	}

	closed = closed.Add(time.Hour)
	if !projected.Breakages[0].ClosedAt.Equal(t0.Add(-5 * time.Minute)) {
		t.Errorf("Breakages[0].ClosedAt aliases source: %v", projected.Breakages[0].ClosedAt)
	}
	performance.Jobs[0].Name = "changed"
	if string(projected.Performance) != string(wantPerformance) {
		t.Errorf("Performance aliases source: %s", projected.Performance)
	}

	noDenominator := projectTargetReport("main", train.ReportResponse{
		Target: "main",
		Rates:  train.ReportRates{FirstPass: reportFloatPtr(0.5), FirstPassDenominator: 0},
	})
	if noDenominator.Rates.FirstPass != nil {
		t.Errorf("FirstPass with zero denominator = %v, want nil", *noDenominator.Rates.FirstPass)
	}
	encoded, err := json.Marshal(noDenominator.Rates)
	if err != nil {
		t.Fatalf("marshal rates: %v", err)
	}
	if strings.Contains(string(encoded), `"first_pass"`) {
		t.Errorf("rates with zero denominator contains first_pass: %s", encoded)
	}
	missingRatio := projectTargetReport("main", train.ReportResponse{
		Target: "main",
		Rates:  train.ReportRates{FirstPassDenominator: 2},
	})
	if missingRatio.Rates.FirstPass == nil || *missingRatio.Rates.FirstPass != 0 {
		t.Errorf("FirstPass with nil ratio = %v, want non-nil 0", missingRatio.Rates.FirstPass)
	}

	empty := projectTargetReport("main", train.ReportResponse{Target: "main"})
	if empty.Landed == nil || len(empty.Landed) != 0 ||
		empty.Voided == nil || len(empty.Voided) != 0 ||
		empty.Breakages == nil || len(empty.Breakages) != 0 {
		t.Errorf("empty projected collections must be non-nil empty arrays: %+v", empty)
	}
	if empty.Rates.FirstPass != nil {
		t.Errorf("empty FirstPass = %v, want nil", *empty.Rates.FirstPass)
	}
	if !json.Valid(empty.Performance) || !json.Valid(empty.HasMore) {
		t.Errorf("empty raw JSON = %s / %s, want valid JSON", empty.Performance, empty.HasMore)
	}
	if raw := cloneRaw(nil); raw != nil {
		t.Errorf("cloneRaw(nil) = %v, want nil", raw)
	}
	if raw := cloneRaw(json.RawMessage{}); raw != nil {
		t.Errorf("cloneRaw(empty) = %v, want nil", raw)
	}
	originalRaw := json.RawMessage(`{"a":1}`)
	clonedRaw := cloneRaw(originalRaw)
	originalRaw[0] = '['
	if string(clonedRaw) != `{"a":1}` {
		t.Errorf("cloneRaw = %s, want independent copy", clonedRaw)
	}

	now := t0.Add(time.Minute)
	from := now.Add(-defaultReportWindow)
	view := emptyReportView(from, now)
	wantView := ReportView{
		Schema:  observeReportSchema,
		From:    from,
		To:      now,
		Targets: []TargetReport{},
		Total:   ReportTotals{VoidedByReason: map[string]int{}},
		Errors:  []ReportError{},
	}
	if !reflect.DeepEqual(view, wantView) {
		t.Errorf("emptyReportView = %+v, want %+v", view, wantView)
	}
	if view.Targets == nil || view.Errors == nil || view.Total.VoidedByReason == nil {
		t.Errorf("empty report view has nil collections: %+v", view)
	}
	encodedView, err := json.Marshal(view)
	if err != nil {
		t.Fatalf("marshal empty view: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(encodedView, &decoded); err != nil {
		t.Fatalf("decode empty view: %v", err)
	}
	if targets, ok := decoded["targets"].([]any); !ok || len(targets) != 0 {
		t.Errorf("targets = %#v, want []", decoded["targets"])
	}
	if reportErrors, ok := decoded["errors"].([]any); !ok || len(reportErrors) != 0 {
		t.Errorf("errors = %#v, want []", decoded["errors"])
	}
	total, ok := decoded["total"].(map[string]any)
	if !ok {
		t.Fatalf("total = %T, want object", decoded["total"])
	}
	if voided, ok := total["voided_by_reason"].(map[string]any); !ok || len(voided) != 0 {
		t.Errorf("voided_by_reason = %#v, want empty object", total["voided_by_reason"])
	}
	if _, present := total["first_pass"]; present {
		t.Error("total.first_pass present, want omitted")
	}
}

// TestReportComputeTotalsMedianAndBreakage checks multi-target totals,
// weighted first-pass, median rules and closed/open breakage accounting.
func TestReportComputeTotalsMedianAndBreakage(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	closedA := t0.Add(90 * time.Second)
	closedB := t0.Add(30 * time.Second)
	subsecond := t0.Add(1500 * time.Millisecond)
	targetA := TargetReport{
		Target: "main",
		Landed: []reportLanded{
			{SegmentID: 1, Base: "b1", Head: "h1", LandedAt: t0, DurationSeconds: 10},
			{SegmentID: 2, Base: "b2", Head: "h2", LandedAt: t0, DurationSeconds: 20},
		},
		Voided: []reportVoided{
			{SegmentID: 3, Reason: "cancelled", ReasonDetail: "c", VoidedAt: t0},
			{SegmentID: 4, Reason: "superseded", ReasonDetail: "s", VoidedAt: t0},
		},
		Checks: reportChecks{Runs: 3, Passed: 2, Failed: 1, MedianRunSeconds: 15},
		Rates: reportRates{
			FirstPass:               reportFloatPtr(0.5),
			FirstPassNumerator:      1,
			FirstPassDenominator:    2,
			MedianTimeToLandSeconds: 15,
		},
		Breakages: []reportBreakage{
			{Since: t0, Failing: json.RawMessage(`[]`), ClosedAt: &closedA},
			{Since: t0, Failing: json.RawMessage(`[]`)},
		},
		Retries:       1,
		UrgentInserts: 2,
	}
	targetB := TargetReport{
		Target: "release",
		Landed: []reportLanded{{SegmentID: 5, Base: "b3", Head: "h3", LandedAt: t0, DurationSeconds: 30}},
		Voided: []reportVoided{
			{SegmentID: 6, Reason: "cancelled", ReasonDetail: "c", VoidedAt: t0},
			{SegmentID: 7, Reason: "cancelled", ReasonDetail: "c", VoidedAt: t0},
		},
		Checks: reportChecks{Runs: 2, Passed: 2, Failed: 0, MedianRunSeconds: 10},
		Rates: reportRates{
			FirstPass:               reportFloatPtr(1),
			FirstPassNumerator:      1,
			FirstPassDenominator:    1,
			MedianTimeToLandSeconds: 30,
		},
		Breakages: []reportBreakage{
			{Since: t0, Failing: json.RawMessage(`[]`), ClosedAt: &closedB},
			{Since: t0, Failing: json.RawMessage(`[]`), ClosedAt: &subsecond},
		},
		Retries: 2,
	}
	totals := computeReportTotals([]TargetReport{targetA, targetB})
	if totals.Landed != 3 {
		t.Errorf("Landed = %d, want 3", totals.Landed)
	}
	wantVoided := map[string]int{"cancelled": 3, "superseded": 1}
	if !reflect.DeepEqual(totals.VoidedByReason, wantVoided) {
		t.Errorf("VoidedByReason = %v, want %v", totals.VoidedByReason, wantVoided)
	}
	if totals.CheckRuns != 5 || totals.CheckPassed != 4 || totals.CheckFailed != 1 {
		t.Errorf("checks = runs %d passed %d failed %d, want 5/4/1",
			totals.CheckRuns, totals.CheckPassed, totals.CheckFailed)
	}
	if totals.FirstPassNumerator != 2 || totals.FirstPassDenominator != 3 {
		t.Errorf("first-pass fraction = %d/%d, want 2/3", totals.FirstPassNumerator, totals.FirstPassDenominator)
	}
	if totals.FirstPass == nil || math.Abs(*totals.FirstPass-2.0/3.0) > 1e-12 {
		t.Errorf("FirstPass = %v, want weighted 2/3 instead of unweighted 0.75", totals.FirstPass)
	}
	if totals.MedianTimeToLandSeconds != 20 {
		t.Errorf("MedianTimeToLandSeconds = %d, want 20", totals.MedianTimeToLandSeconds)
	}
	if totals.OpenBreakages != 1 {
		t.Errorf("OpenBreakages = %d, want 1", totals.OpenBreakages)
	}
	if totals.BreakageSeconds != 121 {
		t.Errorf("BreakageSeconds = %d, want 121", totals.BreakageSeconds)
	}
	if totals.Retries != 3 || totals.UrgentInserts != 2 {
		t.Errorf("Retries/UrgentInserts = %d/%d, want 3/2", totals.Retries, totals.UrgentInserts)
	}

	even := computeReportTotals([]TargetReport{
		{Landed: []reportLanded{{DurationSeconds: 10}, {DurationSeconds: 40}}},
		{Landed: []reportLanded{{DurationSeconds: 20}, {DurationSeconds: 30}}},
	})
	if even.MedianTimeToLandSeconds != 25 {
		t.Errorf("even median = %d, want floor average 25", even.MedianTimeToLandSeconds)
	}
	if even.FirstPass != nil {
		t.Errorf("FirstPass with zero denominator = %v, want nil", *even.FirstPass)
	}
	if even.MedianTimeToLandSeconds != reportMedianSeconds([]int64{40, 10, 30, 20}) {
		t.Error("computeReportTotals median disagrees with reportMedianSeconds")
	}
	if even.VoidedByReason == nil || len(even.VoidedByReason) != 0 {
		t.Errorf("VoidedByReason = %#v, want non-nil empty map", even.VoidedByReason)
	}
	if got := reportMedianSeconds(nil); got != 0 {
		t.Errorf("empty median = %d, want 0", got)
	}
	if got := reportMedianSeconds([]int64{}); got != 0 {
		t.Errorf("zero-length median = %d, want 0", got)
	}
	if got := reportMedianSeconds([]int64{50, 10, 30}); got != 30 {
		t.Errorf("odd median = %d, want 30", got)
	}
	if got := reportMedianSeconds([]int64{-3, -2}); got != -3 {
		t.Errorf("negative even median = %d, want floor -3", got)
	}
	if got := reportMedianSeconds([]int64{5, 1, 3, 2}); got != 2 {
		t.Errorf("even median = %d, want floor average 2", got)
	}

	negativeClosed := t0.Add(-30 * time.Second)
	negative := computeReportTotals([]TargetReport{{Breakages: []reportBreakage{{
		Since:    t0,
		ClosedAt: &negativeClosed,
	}}}})
	if negative.BreakageSeconds != 0 {
		t.Errorf("negative breakage seconds = %d, want 0", negative.BreakageSeconds)
	}
	if negative.OpenBreakages != 0 {
		t.Errorf("negative breakage open count = %d, want 0", negative.OpenBreakages)
	}
	zeroClosed := t0
	zero := computeReportTotals([]TargetReport{{Breakages: []reportBreakage{{
		Since:    t0,
		ClosedAt: &zeroClosed,
	}}}})
	if zero.BreakageSeconds != 0 {
		t.Errorf("zero breakage seconds = %d, want 0", zero.BreakageSeconds)
	}

	empty := computeReportTotals(nil)
	if empty.Landed != 0 || empty.CheckRuns != 0 || empty.MedianTimeToLandSeconds != 0 ||
		empty.OpenBreakages != 0 || empty.BreakageSeconds != 0 || empty.Retries != 0 ||
		empty.UrgentInserts != 0 || empty.FirstPass != nil {
		t.Errorf("empty totals = %+v, want zero values", empty)
	}
	if empty.VoidedByReason == nil || len(empty.VoidedByReason) != 0 {
		t.Errorf("empty VoidedByReason = %#v, want non-nil empty map", empty.VoidedByReason)
	}
}

// TestReportResolveSinceBoundaries checks the default window, 30-day
// boundaries, timezone handling and sanitized invalid-argument details.
func TestReportResolveSinceBoundaries(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 123456789, time.UTC)
	service := newReportService(nil, nil, func() time.Time { return now }, 24*time.Hour)

	since, err := service.resolveSince("", now)
	if err != nil || !since.Equal(now.Add(-24*time.Hour)) {
		t.Errorf("default since = (%v, %v), want %v", since, err, now.Add(-24*time.Hour))
	}
	custom := newReportService(nil, nil, nil, 48*time.Hour)
	if got, gotErr := custom.resolveSince("", now); gotErr != nil || !got.Equal(now.Add(-48*time.Hour)) {
		t.Errorf("custom window since = (%v, %v), want %v", got, gotErr, now.Add(-48*time.Hour))
	}

	valid := []struct {
		name string
		raw  string
		want time.Time
	}{
		{"exact_30_days", now.Add(-reportMaxSinceAge).Format(time.RFC3339Nano), now.Add(-reportMaxSinceAge)},
		{"exact_now", now.Format(time.RFC3339Nano), now},
		{"recent", now.Add(-time.Hour).Format(time.RFC3339Nano), now.Add(-time.Hour)},
		{"rfc3339_no_fraction", now.Truncate(time.Second).Add(-time.Minute).Format(time.RFC3339), now.Truncate(time.Second).Add(-time.Minute)},
		{"timezone_offset", now.Add(-time.Hour).In(time.FixedZone("X", 3600)).Format(time.RFC3339Nano), now.Add(-time.Hour)},
	}
	for _, tc := range valid {
		t.Run(tc.name, func(t *testing.T) {
			got, resolveErr := service.resolveSince(tc.raw, now)
			if resolveErr != nil {
				t.Fatalf("resolveSince(%q) error = %v", tc.raw, resolveErr)
			}
			if !got.Equal(tc.want) {
				t.Errorf("resolveSince(%q) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}

	invalid := []struct {
		name string
		raw  string
	}{
		{"one_nanosecond_too_old", now.Add(-reportMaxSinceAge - time.Nanosecond).Format(time.RFC3339Nano)},
		{"one_second_too_old", now.Add(-reportMaxSinceAge - time.Second).Format(time.RFC3339Nano)},
		{"one_nanosecond_future", now.Add(time.Nanosecond).Format(time.RFC3339Nano)},
		{"future", now.Add(time.Second).Format(time.RFC3339Nano)},
		{"bad_format", "not-a-time"},
		{"date_only", "2026-12-20"},
		{"missing_zone", "2026-12-20T12:00:00"},
		{"space_separator", "2026-12-20 12:00:00Z"},
		{"url_with_secret", "https://user:pass@example.com/report?token=secret"},
		{"bearer_with_secret", "Bearer supersecret"},
		{"password_with_secret", "password=hunter2"},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			got, resolveErr := service.resolveSince(tc.raw, now)
			if !got.IsZero() {
				t.Errorf("resolveSince(%q) time = %v, want zero", tc.raw, got)
			}
			appErr := requireObserveAppErr(t, resolveErr, apperr.InvalidArgument)
			if len(appErr.Extensions) != 0 || len(appErr.Headers) != 0 {
				t.Errorf("extensions/headers = %v/%v, want none", appErr.Extensions, appErr.Headers)
			}
			if !strings.Contains(appErr.Detail, "since") {
				t.Errorf("detail = %q, want mention of since", appErr.Detail)
			}
			if !strings.Contains(appErr.Detail, "30 days") && !strings.Contains(appErr.Detail, "RFC3339") {
				t.Errorf("detail = %q, want allowed range", appErr.Detail)
			}
			collectTestRequireNoSecrets(t, appErr.Detail,
				tc.raw, "pass", "secret", "hunter2", "example.com", "token", "?")
		})
	}
}

// TestReportTargetListAndValidation checks target selection sorting,
// allowed/registered validation, empty targets and sanitized failure logs.
func TestReportTargetListAndValidation(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	cfg := train.ConfigResponse{
		AllowedTargets: []string{"*"},
		Targets: []train.TargetConfig{
			{Name: "side", Source: "implicit"},
			{Name: "main", Source: "configured"},
			{Name: "zeta", Source: "implicit"},
		},
	}
	reader := &collectTestTrainReader{
		configFn: func(context.Context, string) (train.ConfigResponse, error) {
			return cfg, nil
		},
	}
	service := newReportService(reader, nil, func() time.Time { return now }, time.Hour)
	ctx := context.Background()

	targets, targetErr := service.reportTargets(ctx, "acme/app", "")
	if targetErr != nil {
		t.Fatalf("reportTargets all error = %v", targetErr)
	}
	if !reflect.DeepEqual(targets, []string{"main", "side", "zeta"}) {
		t.Errorf("reportTargets all = %v, want [main side zeta]", targets)
	}
	if calls := reader.configSnapshot(); len(calls) != 1 || calls[0].project != "acme/app" {
		t.Errorf("Config calls = %+v, want one for acme/app", calls)
	}

	single, singleErr := service.reportTargets(ctx, "acme/app", "main")
	if singleErr != nil {
		t.Fatalf("reportTargets main error = %v", singleErr)
	}
	if !reflect.DeepEqual(single, []string{"main"}) {
		t.Errorf("reportTargets main = %v, want [main]", single)
	}
	if calls := reader.reportSnapshot(); len(calls) != 0 {
		t.Errorf("Report calls = %+v, want none", calls)
	}

	emptyReader := &collectTestTrainReader{}
	emptyService := newReportService(emptyReader, nil, func() time.Time { return now }, time.Hour)
	emptyTargets, emptyErr := emptyService.reportTargets(ctx, "acme/app", "")
	if emptyErr != nil {
		t.Fatalf("reportTargets empty config error = %v", emptyErr)
	}
	if emptyTargets == nil || len(emptyTargets) != 0 {
		t.Errorf("reportTargets empty config = %#v, want non-nil empty slice", emptyTargets)
	}

	cases := []struct {
		name     string
		cfg      train.ConfigResponse
		target   string
		wantCode apperr.Code
	}{
		{
			name:     "not_allowed",
			cfg:      train.ConfigResponse{AllowedTargets: []string{"main"}, Targets: []train.TargetConfig{{Name: "main", Source: "configured"}}},
			target:   "side",
			wantCode: apperr.InvalidArgument,
		},
		{
			name:     "allowed_but_not_registered",
			cfg:      train.ConfigResponse{AllowedTargets: []string{"*"}, Targets: []train.TargetConfig{{Name: "main", Source: "configured"}}},
			target:   "side",
			wantCode: apperr.NotFound,
		},
		{
			name:     "pattern_allowed_but_not_registered",
			cfg:      train.ConfigResponse{AllowedTargets: []string{"integ/*"}, Targets: []train.TargetConfig{{Name: "main", Source: "configured"}}},
			target:   "integ/foo",
			wantCode: apperr.NotFound,
		},
		{
			name:     "empty_target_format",
			cfg:      train.ConfigResponse{AllowedTargets: []string{"*"}},
			target:   " ",
			wantCode: apperr.InvalidArgument,
		},
		{
			name:     "whitespace_in_target",
			cfg:      train.ConfigResponse{AllowedTargets: []string{"*"}},
			target:   "bad target",
			wantCode: apperr.InvalidArgument,
		},
		{
			name:     "leading_space_target",
			cfg:      train.ConfigResponse{AllowedTargets: []string{"*"}, Targets: []train.TargetConfig{{Name: "main", Source: "configured"}}},
			target:   " main",
			wantCode: apperr.InvalidArgument,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			caseReader := &collectTestTrainReader{
				configFn: func(context.Context, string) (train.ConfigResponse, error) {
					return tc.cfg, nil
				},
			}
			caseService := newReportService(caseReader, nil, func() time.Time { return now }, time.Hour)
			gotTargets, gotErr := caseService.reportTargets(ctx, "acme/app", tc.target)
			if gotTargets != nil {
				t.Errorf("targets = %v, want nil", gotTargets)
			}
			requireObserveAppErr(t, gotErr, tc.wantCode)
			if len(caseReader.configSnapshot()) != 1 {
				t.Errorf("Config calls = %d, want 1", len(caseReader.configSnapshot()))
			}
			if len(caseReader.reportSnapshot()) != 0 {
				t.Errorf("Report calls = %d, want 0", len(caseReader.reportSnapshot()))
			}
		})
	}
	if got := validateReportTargetFormat(""); got == nil || got.Code != apperr.InvalidArgument {
		t.Errorf("validateReportTargetFormat(\"\") = %v, want InvalidArgument", got)
	}

	t.Run("config_error_log_and_mapping", func(t *testing.T) {
		logger, logBuf := collectTestNewLogCapture()
		configErr := apperr.New(apperr.UnknownProject,
			"project acme/app is not registered at https://user:pass@example.com/repo?token=secret")
		errorReader := &collectTestTrainReader{
			configFn: func(context.Context, string) (train.ConfigResponse, error) {
				return train.ConfigResponse{}, configErr
			},
		}
		errorService := newReportService(errorReader, logger, func() time.Time { return now }, time.Hour)
		gotTargets, gotErr := errorService.reportTargets(ctx, "acme/app", "main")
		if gotTargets != nil {
			t.Errorf("targets = %v, want nil", gotTargets)
		}
		requireObserveAppErr(t, gotErr, apperr.UnknownProject)
		records := collectTestLogRecords(t, logBuf)
		if len(records) != 1 {
			t.Fatalf("log records = %d, want 1", len(records))
		}
		record := records[0]
		if record["msg"] != "observe.train_read_failed" {
			t.Errorf("log msg = %v, want observe.train_read_failed", record["msg"])
		}
		if record["operation"] != "observe.report" {
			t.Errorf("log operation = %v, want observe.report", record["operation"])
		}
		if record["project"] != "acme/app" || record["target"] != "main" {
			t.Errorf("log project/target = %v/%v, want acme/app/main", record["project"], record["target"])
		}
		collectTestRequireNoSecrets(t, logBuf.String(), "user", "pass", "secret", "token", "?")
	})

	t.Run("target_failed_log_sanitized", func(t *testing.T) {
		logger, logBuf := collectTestNewLogCapture()
		service := newReportService(nil, logger, func() time.Time { return now }, time.Hour)
		service.warnTargetFailed("main", causeText(errors.New("https://user:pass@example.com/repo?token=secret")))
		records := collectTestLogRecords(t, logBuf)
		if len(records) != 1 {
			t.Fatalf("log records = %d, want 1", len(records))
		}
		record := records[0]
		if record["msg"] != "observe.report_target_failed" {
			t.Errorf("log msg = %v, want observe.report_target_failed", record["msg"])
		}
		if record["target"] != "main" {
			t.Errorf("log target = %v, want main", record["target"])
		}
		collectTestRequireNoSecrets(t, logBuf.String(), "user", "pass", "secret", "token", "?")
	})
}
