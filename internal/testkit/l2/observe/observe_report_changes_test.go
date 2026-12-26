package observe

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/host"
)

func TestObserveReportContract(t *testing.T) {
	f := startObserveL2Fixture(t)
	now := f.H.Clock().Now().UTC()

	seg1Accepted := now.Add(-10*time.Minute - 20*time.Second)
	seg1Ended := now.Add(-10 * time.Minute)
	seg1 := observeL2InsertSegment(t, f.H, f.A.Name, observeL2SegmentSeed{
		Branch: "train/main/first", Kind: "segment", Base: "base-1", Head: "head-1",
		Tag: "alpha-landed-1", RequestedBy: "tester-alpha", State: "landed",
		AcceptedAt: seg1Accepted, Ended: seg1Ended, CheckPR: observeL2IntPtr(101),
	})
	seg2Accepted := now.Add(-5*time.Minute - 41*time.Second)
	seg2Ended := now.Add(-5 * time.Minute)
	seg2 := observeL2InsertSegment(t, f.H, f.A.Name, observeL2SegmentSeed{
		Branch: "train/main/second", Kind: "urgent", Base: "base-2", Head: "head-2",
		Tag: "alpha-landed-2", RequestedBy: "tester-alpha", State: "landed",
		AcceptedAt: seg2Accepted, Ended: seg2Ended,
	})
	seg3 := observeL2InsertSegment(t, f.H, f.A.Name, observeL2SegmentSeed{
		Branch: "train/main/voided", Kind: "segment", Base: "base-3", Head: "head-3",
		Tag: "alpha-voided-1", RequestedBy: "tester-alpha", State: "voided",
		AcceptedAt: now.Add(-20 * time.Minute), Ended: now.Add(-15 * time.Minute),
	})
	observeL2InsertRun(t, f.H, f.A.Name, seg1, 7001, "passed", seg1Ended.Add(-15*time.Second), seg1Ended.Add(-10*time.Second))
	observeL2InsertRun(t, f.H, f.A.Name, seg2, 7002, "failed", seg2Ended.Add(-20*time.Second), seg2Ended.Add(-10*time.Second))

	seg4Accepted := now.Add(-3*time.Minute - 10*time.Second)
	seg4Ended := now.Add(-3 * time.Minute)
	seg4 := observeL2InsertSegment(t, f.H, f.A.Name, observeL2SegmentSeed{
		Target: observeL2TargetRelease, Branch: "train/release/first", Kind: "segment",
		Base: "rel-base-1", Head: "rel-head-1", Tag: "release-landed-1",
		RequestedBy: "tester-release", State: "landed",
		AcceptedAt: seg4Accepted, Ended: seg4Ended,
	})
	observeL2InsertRun(t, f.H, f.A.Name, seg4, 7003, "passed", seg4Ended.Add(-2*time.Second), seg4Ended)

	closedSince := now.Add(-40 * time.Minute)
	openSince := now.Add(-30 * time.Minute)
	closedAt := now.Add(-20 * time.Minute)
	observeL2SeedEvents(t, f.H, f.A.Name, observeL2TargetMain, []observeL2EventSeed{
		{
			Type: "target_breakage_opened", At: closedSince,
			Payload: map[string]any{"since": closedSince, "failing": []any{}},
		},
		{
			Type: "target_breakage_opened", At: openSince,
			Payload: map[string]any{"since": openSince, "failing": []any{}},
		},
		{
			Type: "target_breakage_closed", At: closedAt,
			Payload: map[string]any{"since": closedSince, "closed_at": closedAt, "failing": []any{}},
		},
		{
			Type: "segment_voided", At: now.Add(-15 * time.Minute),
			Payload: map[string]any{
				"segment_id": seg3, "reason": "cancelled",
				"reason_detail": "cancelled by test", "by": "tester-alpha",
			},
		},
		{
			Type: "segment_retry_requested", At: now.Add(-4 * time.Minute),
			Payload: map[string]any{"segment_id": seg3, "requested_by": "tester-alpha"},
		},
		{
			Type: "segment_accepted", At: seg2Accepted,
			Payload: map[string]any{
				"segment_id": seg2, "kind": "urgent",
				"branch": "train/main/second", "head": "head-2",
				"tag": "alpha-landed-2", "requested_by": "tester-alpha",
			},
		},
	})

	defaultFrom := now.Add(-24 * time.Hour)
	queryTarget := func(target string) observeL2RequestOption {
		return observeL2WithQuery("target", target)
	}
	requireMainTarget := func(t *testing.T, target observeL2TargetReport) {
		t.Helper()
		if target.Target != observeL2TargetMain {
			t.Fatalf("observe l2: target = %q, want main", target.Target)
		}
		if len(target.Landed) != 2 || target.Landed[0].SegmentID != seg2 || target.Landed[1].SegmentID != seg1 {
			t.Fatalf("observe l2: landed = %+v, want seg %d then %d", target.Landed, seg2, seg1)
		}
		if target.Landed[0].Tag != "alpha-landed-2" || target.Landed[0].DurationSeconds != 41 ||
			target.Landed[1].Tag != "alpha-landed-1" || target.Landed[1].DurationSeconds != 20 {
			t.Errorf("observe l2: landed = %+v, want tags/durations 41 and 20", target.Landed)
		}
		if target.Landed[0].CheckPR != nil || target.Landed[1].CheckPR == nil || *target.Landed[1].CheckPR != 101 {
			t.Errorf("observe l2: landed check_pr = %v/%v, want null then 101", target.Landed[0].CheckPR, target.Landed[1].CheckPR)
		}
		if len(target.Voided) != 1 || target.Voided[0].SegmentID != seg3 ||
			target.Voided[0].Tag != "alpha-voided-1" || target.Voided[0].Reason != "cancelled" ||
			target.Voided[0].ReasonDetail != "cancelled by test" {
			t.Errorf("observe l2: voided = %+v, want cancelled seg %d", target.Voided, seg3)
		}
		if target.Checks.Runs != 2 || target.Checks.Passed != 1 || target.Checks.Failed != 1 ||
			target.Checks.MedianRunSeconds != 7 {
			t.Errorf("observe l2: checks = %+v, want runs 2 passed 1 failed 1 median 7", target.Checks)
		}
		if target.Rates.FirstPass == nil || math.Abs(*target.Rates.FirstPass-0.5) > 1e-9 ||
			target.Rates.FirstPassNumerator != 1 || target.Rates.FirstPassDenominator != 2 ||
			target.Rates.MedianTimeToLandSeconds != 30 {
			t.Errorf("observe l2: rates = %+v, want first_pass 1/2 and median 30", target.Rates)
		}
		if len(target.Breakages) != 2 {
			t.Fatalf("observe l2: breakages = %+v, want one open and one closed", target.Breakages)
		}
		closedCount := 0
		for _, breakage := range target.Breakages {
			if breakage.ClosedAt != nil {
				closedCount++
			}
			if strings.TrimSpace(string(breakage.Failing)) != "[]" {
				t.Errorf("observe l2: breakage failing = %s, want []", breakage.Failing)
			}
		}
		if closedCount != 1 {
			t.Errorf("observe l2: closed breakages = %d, want 1", closedCount)
		}
		if target.Retries != 1 || target.UrgentInserts != 1 {
			t.Errorf("observe l2: retries/urgent = %d/%d, want 1/1", target.Retries, target.UrgentInserts)
		}
		var performance map[string]any
		if err := json.Unmarshal(target.Performance, &performance); err != nil {
			t.Fatalf("observe l2: performance JSON %s: %v", target.Performance, err)
		}
		if _, ok := performance["histograms"].([]any); !ok {
			t.Errorf("observe l2: performance = %s, want histograms array", target.Performance)
		}
		var hasMore map[string]any
		if err := json.Unmarshal(target.HasMore, &hasMore); err != nil {
			t.Fatalf("observe l2: has_more JSON %s: %v", target.HasMore, err)
		}
		for _, key := range []string{"landed", "voided", "breakages"} {
			if hasMore[key] != false {
				t.Errorf("observe l2: has_more[%q] = %v, want false", key, hasMore[key])
			}
		}
	}
	requireMainTotals := func(t *testing.T, totals observeL2ReportTotals) {
		t.Helper()
		if totals.Landed != 2 || len(totals.VoidedByReason) != 1 || totals.VoidedByReason["cancelled"] != 1 {
			t.Errorf("observe l2: totals landed/voided = %+v, want 2 landed and 1 cancelled", totals)
		}
		if totals.CheckRuns != 2 || totals.CheckPassed != 1 || totals.CheckFailed != 1 {
			t.Errorf("observe l2: totals checks = %+v, want 2/1/1", totals)
		}
		if totals.FirstPass == nil || math.Abs(*totals.FirstPass-0.5) > 1e-9 ||
			totals.FirstPassNumerator != 1 || totals.FirstPassDenominator != 2 ||
			totals.MedianTimeToLandSeconds != 30 {
			t.Errorf("observe l2: totals rates = %+v, want first_pass 1/2 median 30", totals)
		}
		if totals.OpenBreakages != 1 || totals.BreakageSeconds != 1200 ||
			totals.Retries != 1 || totals.UrgentInserts != 1 {
			t.Errorf("observe l2: totals breakage/retry/urgent = %+v, want 1/1200/1/1", totals)
		}
	}

	t.Run("single_target_full_report", func(t *testing.T) {
		resp := f.Get(f.A.Name, observeL2ReportPath,
			queryTarget(observeL2TargetMain),
			observeL2WithAccept(observeL2AcceptMediaType+"; version=1"))
		requireObserveSuccessHeaders(t, resp, observeL2ReportSchema)
		requireObserveNoProjectField(t, resp)
		requireObserveBodyExcludes(t, resp, "release-landed-1", "rel-head-1")
		report := observeL2DecodeReport(t, resp)
		if report.Schema != observeL2ReportSchema || !report.From.Equal(defaultFrom) || !report.To.Equal(now) {
			t.Errorf("observe l2: report schema/bounds = %q/%v/%v, want report/v1/%v/%v",
				report.Schema, report.From, report.To, defaultFrom, now)
		}
		if len(report.Targets) != 1 || len(report.Errors) != 0 {
			t.Fatalf("observe l2: single report targets/errors = %d/%d, want 1/0", len(report.Targets), len(report.Errors))
		}
		requireMainTarget(t, report.Targets[0])
		requireMainTotals(t, report.Total)
	})

	t.Run("cross_target_report_and_totals", func(t *testing.T) {
		resp := f.Get(f.A.Name, observeL2ReportPath)
		requireObserveSuccessHeaders(t, resp, observeL2ReportSchema)
		requireObserveNoProjectField(t, resp)
		report := observeL2DecodeReport(t, resp)
		if !report.From.Equal(defaultFrom) || !report.To.Equal(now) {
			t.Errorf("observe l2: cross-target bounds = %v/%v, want %v/%v",
				report.From, report.To, defaultFrom, now)
		}
		if len(report.Targets) != 2 || len(report.Errors) != 0 {
			t.Fatalf("observe l2: cross-target targets/errors = %d/%d, want 2/0",
				len(report.Targets), len(report.Errors))
		}
		if report.Targets[0].Target != observeL2TargetMain || report.Targets[1].Target != observeL2TargetRelease {
			t.Errorf("observe l2: target order = [%q %q], want [main release]",
				report.Targets[0].Target, report.Targets[1].Target)
		}
		requireMainTarget(t, report.Targets[0])
		release := report.Targets[1]
		if len(release.Landed) != 1 || release.Landed[0].SegmentID != seg4 ||
			release.Landed[0].Tag != "release-landed-1" || release.Landed[0].DurationSeconds != 10 {
			t.Errorf("observe l2: release landed = %+v, want seg %d duration 10", release.Landed, seg4)
		}
		if len(release.Voided) != 0 || len(release.Breakages) != 0 || release.Retries != 0 || release.UrgentInserts != 0 {
			t.Errorf("observe l2: release empty fields = %+v, want none", release)
		}
		if release.Checks.Runs != 1 || release.Checks.Passed != 1 || release.Checks.Failed != 0 ||
			release.Rates.FirstPass == nil || math.Abs(*release.Rates.FirstPass-1) > 1e-9 {
			t.Errorf("observe l2: release checks/rates = %+v/%+v, want 1 passed and first_pass 1", release.Checks, release.Rates)
		}
		totals := report.Total
		if totals.Landed != 3 || len(totals.VoidedByReason) != 1 || totals.VoidedByReason["cancelled"] != 1 {
			t.Errorf("observe l2: cross totals landed/voided = %+v, want 3 landed and 1 cancelled", totals)
		}
		if totals.CheckRuns != 3 || totals.CheckPassed != 2 || totals.CheckFailed != 1 {
			t.Errorf("observe l2: cross totals checks = %+v, want 3/2/1", totals)
		}
		if totals.FirstPass == nil || math.Abs(*totals.FirstPass-2.0/3.0) > 1e-9 ||
			totals.FirstPassNumerator != 2 || totals.FirstPassDenominator != 3 ||
			totals.MedianTimeToLandSeconds != 20 {
			t.Errorf("observe l2: cross totals rates = %+v, want first_pass 2/3 median 20", totals)
		}
		if totals.OpenBreakages != 1 || totals.BreakageSeconds != 1200 ||
			totals.Retries != 1 || totals.UrgentInserts != 1 {
			t.Errorf("observe l2: cross totals breakage/retry/urgent = %+v, want 1/1200/1/1", totals)
		}
	})

	t.Run("since_default_window_and_bounds", func(t *testing.T) {
		explicit := now.Add(-time.Hour)
		resp := f.Get(f.A.Name, observeL2ReportPath,
			queryTarget(observeL2TargetMain),
			observeL2WithQuery("since", explicit.Format(time.RFC3339Nano)))
		requireObserveSuccessHeaders(t, resp, observeL2ReportSchema)
		report := observeL2DecodeReport(t, resp)
		if !report.From.Equal(explicit) || !report.To.Equal(now) {
			t.Errorf("observe l2: explicit since bounds = %v/%v, want %v/%v",
				report.From, report.To, explicit, now)
		}

		exactBoundary := now.Add(-30 * 24 * time.Hour)
		resp = f.Get(f.A.Name, observeL2ReportPath,
			queryTarget(observeL2TargetMain),
			observeL2WithQuery("since", exactBoundary.Format(time.RFC3339Nano)))
		requireObserveSuccessHeaders(t, resp, observeL2ReportSchema)
		report = observeL2DecodeReport(t, resp)
		if !report.From.Equal(exactBoundary) || !report.To.Equal(now) {
			t.Errorf("observe l2: 30-day boundary bounds = %v/%v, want %v/%v",
				report.From, report.To, exactBoundary, now)
		}

		for name, since := range map[string]string{
			"malformed":      "not-a-timestamp",
			"before_30_days": now.Add(-30*24*time.Hour - time.Second).Format(time.RFC3339Nano),
			"in_future":      now.Add(time.Second).Format(time.RFC3339Nano),
		} {
			t.Run(name, func(t *testing.T) {
				resp := f.Get(f.A.Name, observeL2ReportPath,
					queryTarget(observeL2TargetMain),
					observeL2WithQuery("since", since))
				requireObserveProblem(t, resp, http.StatusBadRequest, apperr.InvalidArgument)
			})
		}
	})

	t.Run("target_project_and_accept_validation", func(t *testing.T) {
		cases := []struct {
			name       string
			project    string
			opts       []observeL2RequestOption
			wantStatus int
			wantCode   apperr.Code
		}{
			{
				name:       "missing project",
				opts:       []observeL2RequestOption{observeL2WithoutProject()},
				wantStatus: http.StatusBadRequest,
				wantCode:   apperr.InvalidArgument,
			},
			{
				name:       "malformed project",
				project:    "not-a-project",
				wantStatus: http.StatusBadRequest,
				wantCode:   apperr.InvalidArgument,
			},
			{
				name:       "unknown project",
				project:    "example/missing",
				wantStatus: http.StatusNotFound,
				wantCode:   apperr.UnknownProject,
			},
			{
				name: "malformed target",
				opts: []observeL2RequestOption{
					observeL2WithQuery("target", "bad target"),
				},
				wantStatus: http.StatusBadRequest,
				wantCode:   apperr.InvalidArgument,
			},
			{
				name: "disallowed target",
				opts: []observeL2RequestOption{
					observeL2WithQuery("target", "feature/x"),
				},
				wantStatus: http.StatusBadRequest,
				wantCode:   apperr.InvalidArgument,
			},
			{
				name: "unregistered allowed target",
				opts: []observeL2RequestOption{
					observeL2WithQuery("target", observeL2TargetInteg),
				},
				wantStatus: http.StatusNotFound,
				wantCode:   apperr.NotFound,
			},
			{
				name:       "unsupported accept version",
				opts:       []observeL2RequestOption{observeL2WithAccept(observeL2AcceptMediaType + "; version=2")},
				wantStatus: http.StatusBadRequest,
				wantCode:   apperr.InvalidArgument,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				project := tc.project
				if project == "" {
					project = f.A.Name
				}
				resp := f.Get(project, observeL2ReportPath, tc.opts...)
				requireObserveProblem(t, resp, tc.wantStatus, tc.wantCode)
			})
		}
	})

	t.Run("partial_failure_errors", func(t *testing.T) {
		observeL2InvalidateTarget(t, f.H, f.A.Name, observeL2TargetRelease)
		resp := f.Get(f.A.Name, observeL2ReportPath)
		requireObserveSuccessHeaders(t, resp, observeL2ReportSchema)
		requireObserveNoProjectField(t, resp)
		report := observeL2DecodeReport(t, resp)
		if len(report.Targets) != 1 || report.Targets[0].Target != observeL2TargetMain {
			t.Fatalf("observe l2: partial report targets = %+v, want main only", report.Targets)
		}
		requireMainTarget(t, report.Targets[0])
		requireMainTotals(t, report.Total)
		if len(report.Errors) != 1 || report.Errors[0].Target != observeL2TargetRelease {
			t.Fatalf("observe l2: partial report errors = %+v, want release failure", report.Errors)
		}
		cause := strings.TrimSpace(report.Errors[0].Cause)
		if cause == "" || strings.Contains(cause, apperr.ProblemTypePrefix) {
			t.Errorf("observe l2: partial report cause = %q, want non-empty sanitized text", cause)
		}
	})

	t.Run("single_target_failure_returns_apperr", func(t *testing.T) {
		resp := f.Get(f.A.Name, observeL2ReportPath, queryTarget(observeL2TargetRelease))
		requireObserveProblem(t, resp, http.StatusNotFound, apperr.NotFound)
	})

	t.Run("all_targets_failed_returns_502", func(t *testing.T) {
		observeL2InvalidateTarget(t, f.H, f.A.Name, observeL2TargetMain)
		resp := f.Get(f.A.Name, observeL2ReportPath)
		requireObserveProblem(t, resp, http.StatusBadGateway, apperr.ExternalUnavailable)
		requireObserveBodyExcludes(t, resp, "target not found", "release", "main")
	})
}

func TestObserveReportEmptyView(t *testing.T) {
	f := startObserveL2Fixture(t)
	now := f.H.Clock().Now().UTC()
	defaultFrom := now.Add(-24 * time.Hour)
	requireEmptyTarget := func(t *testing.T, target observeL2TargetReport) {
		t.Helper()
		if target.Landed == nil || len(target.Landed) != 0 {
			t.Errorf("observe l2: empty landed = %#v, want empty array", target.Landed)
		}
		if target.Voided == nil || len(target.Voided) != 0 {
			t.Errorf("observe l2: empty voided = %#v, want empty array", target.Voided)
		}
		if target.Breakages == nil || len(target.Breakages) != 0 {
			t.Errorf("observe l2: empty breakages = %#v, want empty array", target.Breakages)
		}
		if target.Checks != (observeL2ReportChecks{}) || target.Retries != 0 || target.UrgentInserts != 0 {
			t.Errorf("observe l2: empty checks/counters = %+v/%d/%d, want zero",
				target.Checks, target.Retries, target.UrgentInserts)
		}
		if target.Rates.FirstPass != nil || target.Rates.FirstPassNumerator != 0 ||
			target.Rates.FirstPassDenominator != 0 || target.Rates.MedianTimeToLandSeconds != 0 {
			t.Errorf("observe l2: empty rates = %+v, want zero without first_pass", target.Rates)
		}
		var hasMore map[string]any
		if err := json.Unmarshal(target.HasMore, &hasMore); err != nil {
			t.Fatalf("observe l2: empty has_more %s: %v", target.HasMore, err)
		}
		if len(hasMore) == 0 {
			t.Errorf("observe l2: empty has_more = %s, want flags object", target.HasMore)
		}
	}
	requireEmptyTotals := func(t *testing.T, totals observeL2ReportTotals) {
		t.Helper()
		if totals.Landed != 0 || totals.CheckRuns != 0 || totals.CheckPassed != 0 || totals.CheckFailed != 0 ||
			totals.FirstPass != nil || totals.FirstPassNumerator != 0 || totals.FirstPassDenominator != 0 ||
			totals.MedianTimeToLandSeconds != 0 || totals.OpenBreakages != 0 || totals.BreakageSeconds != 0 ||
			totals.Retries != 0 || totals.UrgentInserts != 0 {
			t.Errorf("observe l2: empty totals = %+v, want zero values without first_pass", totals)
		}
		if totals.VoidedByReason == nil || len(totals.VoidedByReason) != 0 {
			t.Errorf("observe l2: empty voided_by_reason = %#v, want empty object", totals.VoidedByReason)
		}
	}

	t.Run("cross_target_empty_report", func(t *testing.T) {
		resp := f.Get(f.A.Name, observeL2ReportPath)
		requireObserveSuccessHeaders(t, resp, observeL2ReportSchema)
		requireObserveNoProjectField(t, resp)
		report := observeL2DecodeReport(t, resp)
		if !report.From.Equal(defaultFrom) || !report.To.Equal(now) {
			t.Errorf("observe l2: empty bounds = %v/%v, want %v/%v",
				report.From, report.To, defaultFrom, now)
		}
		if len(report.Targets) != 2 || report.Errors == nil || len(report.Errors) != 0 {
			t.Fatalf("observe l2: empty targets/errors = %d/%#v, want 2 and empty array",
				len(report.Targets), report.Errors)
		}
		if report.Targets[0].Target != observeL2TargetMain || report.Targets[1].Target != observeL2TargetRelease {
			t.Errorf("observe l2: empty target order = [%q %q], want [main release]",
				report.Targets[0].Target, report.Targets[1].Target)
		}
		for _, target := range report.Targets {
			requireEmptyTarget(t, target)
		}
		requireEmptyTotals(t, report.Total)
	})

	t.Run("single_target_empty_report", func(t *testing.T) {
		resp := f.Get(f.A.Name, observeL2ReportPath, observeL2WithQuery("target", observeL2TargetMain))
		requireObserveSuccessHeaders(t, resp, observeL2ReportSchema)
		report := observeL2DecodeReport(t, resp)
		if len(report.Targets) != 1 || report.Targets[0].Target != observeL2TargetMain ||
			report.Errors == nil || len(report.Errors) != 0 {
			t.Fatalf("observe l2: single empty report = %+v, want main and no errors", report)
		}
		requireEmptyTarget(t, report.Targets[0])
		requireEmptyTotals(t, report.Total)
	})
}

func TestObserveChangesContract(t *testing.T) {
	f := startObserveL2FixtureWithConfig(t, func(c *host.Config) {
		c.Observe.PageSize = 2
	})
	f.EnsureIntegTarget()
	observeL2EnsureTarget(t, f.H, f.A.Name, observeL2TargetInteg, f.TargetHead(f.A.Name, observeL2TargetInteg))
	now := f.H.Clock().Now().UTC()

	t1 := now.Add(-3 * time.Minute)
	t2 := now.Add(-2 * time.Minute)
	t3 := now.Add(-time.Minute)
	mainIDs := observeL2SeedEvents(t, f.H, f.A.Name, observeL2TargetMain, []observeL2EventSeed{
		{
			Type: "segment_accepted", At: t1,
			Payload: map[string]any{
				"schema_version": 1, "segment_id": 101, "kind": "segment",
				"branch": "train/main/feature", "head": "head-1",
				"tag": "alpha-tag-1", "requested_by": "tester-alpha",
			},
		},
		{
			Type: "segment_passed", At: t2,
			Payload: map[string]any{"schema_version": 1, "segment_id": 101},
		},
		{
			Type: "segment_landed", At: t3,
			Payload: map[string]any{
				"schema_version": 1, "segment_id": 101, "branch": "train/main/feature",
				"head": "head-3", "tag": "alpha-tag-3",
				"landed_at": now.Add(-30 * time.Second), "duration_seconds": 42,
			},
		},
	})
	if len(mainIDs) != 3 {
		t.Fatalf("observe l2: seeded main events = %d, want 3", len(mainIDs))
	}
	latest := mainIDs[2]
	targetPath := observeL2ChangesTargetPath(observeL2TargetMain)
	cursorQuery := func(cursor int64) observeL2RequestOption {
		return observeL2WithQuery("cursor", strconv.FormatInt(cursor, 10))
	}
	excludedKeys := []string{"id", "type", "at", "segment_id", "target"}

	t.Run("default_latest_empty_page", func(t *testing.T) {
		resp := f.Get(f.A.Name, targetPath,
			observeL2WithAccept(observeL2AcceptMediaType+"; version=1"))
		requireObserveSuccessHeaders(t, resp, observeL2ChangesSchema)
		requireObserveNoProjectField(t, resp)
		page := observeL2DecodeChangePage(t, resp)
		if page.Schema != observeL2ChangesSchema || page.Cursor != latest || page.NextCursor != latest ||
			page.HasMore || len(page.Events) != 0 || page.EventSchema != nil ||
			page.UnsupportedEventID != nil || page.SupportedSchema != observeL2EventSchema {
			t.Errorf("observe l2: latest page = %+v, want empty page at cursor %d", page, latest)
		}
		observeL2RequireChangeCursorHeader(t, resp, page)
		raw := resp.JSON(t)
		if raw["event_schema"] != nil || raw["unsupported_event_id"] != nil {
			t.Errorf("observe l2: nullable page fields = %#v/%#v, want null",
				raw["event_schema"], raw["unsupported_event_id"])
		}
		if raw["supported_schema"] != observeL2EventSchema {
			t.Errorf("observe l2: supported_schema = %#v, want %q", raw["supported_schema"], observeL2EventSchema)
		}
	})

	t.Run("cursor_and_wait_validation", func(t *testing.T) {
		for name, cursor := range map[string]string{
			"negative":    "-1",
			"nonnumeric":  "abc",
			"decimal":     "1.5",
			"past_latest": strconv.FormatInt(latest+1, 10),
		} {
			t.Run("cursor_"+name, func(t *testing.T) {
				resp := f.Get(f.A.Name, targetPath, observeL2WithQuery("cursor", cursor))
				requireObserveProblem(t, resp, http.StatusBadRequest, apperr.InvalidArgument)
			})
		}
		for name, wait := range map[string]string{
			"negative":   "-1",
			"over_max":   "31",
			"nonnumeric": "abc",
			"decimal":    "1.5",
		} {
			t.Run("wait_"+name, func(t *testing.T) {
				resp := f.Get(f.A.Name, targetPath, observeL2WithQuery("wait", wait))
				requireObserveProblem(t, resp, http.StatusBadRequest, apperr.InvalidArgument)
			})
		}
		resp := f.Get(f.A.Name, targetPath, cursorQuery(0), observeL2WithQuery("wait", "0"))
		requireObserveSuccessHeaders(t, resp, observeL2ChangesSchema)
		page := observeL2DecodeChangePage(t, resp)
		if page.Cursor != 0 || page.NextCursor != mainIDs[1] || !page.HasMore || len(page.Events) != 2 {
			t.Errorf("observe l2: cursor 0 page = %+v, want first two events", page)
		}
		observeL2RequireChangeCursorHeader(t, resp, page)

		resp = f.Get(f.A.Name, targetPath, cursorQuery(0), observeL2WithQuery("wait", "30"))
		requireObserveSuccessHeaders(t, resp, observeL2ChangesSchema)
		page = observeL2DecodeChangePage(t, resp)
		if page.Cursor != 0 || page.NextCursor != mainIDs[1] || !page.HasMore || len(page.Events) != 2 {
			t.Errorf("observe l2: wait 30 page = %+v, want events without blocking", page)
		}
		observeL2RequireChangeCursorHeader(t, resp, page)

		resp = f.Get(f.A.Name, targetPath, cursorQuery(latest))
		requireObserveSuccessHeaders(t, resp, observeL2ChangesSchema)
		page = observeL2DecodeChangePage(t, resp)
		if page.Cursor != latest || page.NextCursor != latest || page.HasMore || len(page.Events) != 0 {
			t.Errorf("observe l2: latest cursor page = %+v, want empty page at latest", page)
		}
	})

	t.Run("target_project_and_accept_validation", func(t *testing.T) {
		cases := []struct {
			name       string
			project    string
			path       string
			opts       []observeL2RequestOption
			wantStatus int
			wantCode   apperr.Code
		}{
			{
				name:       "missing project",
				path:       targetPath,
				opts:       []observeL2RequestOption{observeL2WithoutProject()},
				wantStatus: http.StatusBadRequest,
				wantCode:   apperr.InvalidArgument,
			},
			{
				name:       "unknown project",
				project:    "example/missing",
				path:       targetPath,
				wantStatus: http.StatusNotFound,
				wantCode:   apperr.UnknownProject,
			},
			{
				name:       "unknown target",
				path:       observeL2ChangesTargetPath("integ/missing"),
				wantStatus: http.StatusNotFound,
				wantCode:   apperr.NotFound,
			},
			{
				name:       "unsupported accept version",
				path:       targetPath,
				opts:       []observeL2RequestOption{observeL2WithAccept(observeL2AcceptMediaType + "; version=2")},
				wantStatus: http.StatusBadRequest,
				wantCode:   apperr.InvalidArgument,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				project := tc.project
				if project == "" {
					project = f.A.Name
				}
				resp := f.Get(project, tc.path, tc.opts...)
				requireObserveProblem(t, resp, tc.wantStatus, tc.wantCode)
			})
		}
	})

	t.Run("event_payload_envelope_and_truncation", func(t *testing.T) {
		firstResp := f.Get(f.A.Name, targetPath, cursorQuery(0), observeL2WithQuery("wait", "0"))
		requireObserveSuccessHeaders(t, firstResp, observeL2ChangesSchema)
		requireObserveNoProjectField(t, firstResp)
		first := observeL2DecodeChangePage(t, firstResp)
		if first.Cursor != 0 || first.NextCursor != mainIDs[1] || !first.HasMore ||
			len(first.Events) != 2 || first.EventSchema != nil || first.UnsupportedEventID != nil {
			t.Fatalf("observe l2: first main page = %+v, want two events with has_more", first)
		}
		observeL2RequireChangeCursorHeader(t, firstResp, first)
		event0 := first.Events[0]
		if event0.Cursor != mainIDs[0] || event0.Schema != observeL2EventSchema ||
			event0.Type != "segment_accepted" || event0.Target != observeL2TargetMain ||
			!event0.Known || event0.SegmentID == nil || *event0.SegmentID != 101 ||
			!event0.At.Equal(t1) {
			t.Errorf("observe l2: first event = %+v, want segment_accepted cursor %d at %v",
				event0, mainIDs[0], t1)
		}
		observeL2RequireNoKeys(t, event0.Payload, excludedKeys...)
		if event0.Payload["schema_version"] != float64(1) ||
			event0.Payload["kind"] != "segment" ||
			event0.Payload["branch"] != "train/main/feature" ||
			event0.Payload["head"] != "head-1" ||
			event0.Payload["tag"] != "alpha-tag-1" ||
			event0.Payload["requested_by"] != "tester-alpha" {
			t.Errorf("observe l2: first event payload = %#v, want schema_version 1 and projected fields", event0.Payload)
		}
		event1 := first.Events[1]
		if event1.Cursor != mainIDs[1] || event1.Schema != observeL2EventSchema ||
			event1.Type != "segment_passed" || event1.Target != observeL2TargetMain ||
			!event1.Known || event1.SegmentID == nil || *event1.SegmentID != 101 {
			t.Errorf("observe l2: second event = %+v, want segment_passed cursor %d", event1, mainIDs[1])
		}
		observeL2RequireNoKeys(t, event1.Payload, excludedKeys...)
		if event1.Payload["schema_version"] != float64(1) {
			t.Errorf("observe l2: second event payload = %#v, want schema_version 1", event1.Payload)
		}

		secondResp := f.Get(f.A.Name, targetPath, cursorQuery(mainIDs[1]))
		requireObserveSuccessHeaders(t, secondResp, observeL2ChangesSchema)
		second := observeL2DecodeChangePage(t, secondResp)
		if second.Cursor != mainIDs[1] || second.NextCursor != mainIDs[2] || second.HasMore ||
			len(second.Events) != 1 || second.EventSchema != nil || second.UnsupportedEventID != nil {
			t.Fatalf("observe l2: second main page = %+v, want landing cursor %d", second, mainIDs[2])
		}
		observeL2RequireChangeCursorHeader(t, secondResp, second)
		landed := second.Events[0]
		if landed.Cursor != mainIDs[2] || landed.Schema != observeL2EventSchema ||
			landed.Type != "segment_landed" || landed.Target != observeL2TargetMain ||
			!landed.Known || landed.SegmentID == nil || *landed.SegmentID != 101 {
			t.Errorf("observe l2: landing event = %+v, want segment_landed cursor %d", landed, mainIDs[2])
		}
		observeL2RequireNoKeys(t, landed.Payload, excludedKeys...)
		if landed.Payload["schema_version"] != float64(1) ||
			landed.Payload["branch"] != "train/main/feature" ||
			landed.Payload["head"] != "head-3" ||
			landed.Payload["tag"] != "alpha-tag-3" ||
			landed.Payload["duration_seconds"] != float64(42) {
			t.Errorf("observe l2: landing event payload = %#v, want schema_version 1 and landing fields", landed.Payload)
		}
		if _, ok := landed.Payload["landed_at"]; !ok {
			t.Errorf("observe l2: landing event payload = %#v, want landed_at", landed.Payload)
		}
	})

	t.Run("unsupported_event_fields_and_schema_version_key", func(t *testing.T) {
		releaseIDs := observeL2SeedEvents(t, f.H, f.A.Name, observeL2TargetRelease, []observeL2EventSeed{
			{
				Type: "segment_accepted", At: t1,
				Payload: map[string]any{
					"schema_version": 1, "segment_id": 201, "kind": "segment",
					"branch": "train/release/feature", "head": "release-head-1",
					"tag": "release-tag-1", "requested_by": "tester-release",
				},
			},
			{
				Type: "run_finished",
				Payload: map[string]any{
					"schema_version": 2, "segment_id": 201, "verdict": "passed",
				},
			},
			{
				Type: "segment_landed",
				Payload: map[string]any{
					"schema_version": 1, "segment_id": 201,
					"branch": "train/release/feature", "head": "release-head-3",
					"duration_seconds": 1,
				},
			},
		})
		releasePath := observeL2ChangesTargetPath(observeL2TargetRelease)
		resp := f.Get(f.A.Name, releasePath, cursorQuery(0), observeL2WithQuery("wait", "0"))
		requireObserveSuccessHeaders(t, resp, observeL2ChangesSchema)
		requireObserveNoProjectField(t, resp)
		page := observeL2DecodeChangePage(t, resp)
		if page.Cursor != 0 || page.NextCursor != releaseIDs[0] || !page.HasMore ||
			len(page.Events) != 1 || page.Events[0].Cursor != releaseIDs[0] ||
			page.Events[0].Type != "segment_accepted" || page.Events[0].Target != observeL2TargetRelease {
			t.Fatalf("observe l2: release incompatible page = %+v, want first event then stop", page)
		}
		if page.UnsupportedEventID == nil || *page.UnsupportedEventID != releaseIDs[1] {
			t.Errorf("observe l2: unsupported_event_id = %v, want %d", page.UnsupportedEventID, releaseIDs[1])
		}
		wantSchema := observeL2EventSchemaKey + "2"
		if page.EventSchema == nil || *page.EventSchema != wantSchema {
			t.Errorf("observe l2: event_schema = %v, want %q", page.EventSchema, wantSchema)
		}
		if page.SupportedSchema != observeL2EventSchema {
			t.Errorf("observe l2: supported_schema = %q, want %q", page.SupportedSchema, observeL2EventSchema)
		}
		observeL2RequireChangeCursorHeader(t, resp, page)
		raw := resp.JSON(t)
		if raw["event_schema"] != wantSchema {
			t.Errorf("observe l2: raw event_schema = %#v, want %q", raw["event_schema"], wantSchema)
		}
		if _, present := raw["unsupported_event_id"]; !present {
			t.Errorf("observe l2: raw page lacks unsupported_event_id: %#v", raw)
		}

		integIDs := observeL2SeedEvents(t, f.H, f.A.Name, observeL2TargetInteg, []observeL2EventSeed{
			{
				Type: "segment_accepted", At: t1,
				Payload: map[string]any{
					"schema_version": 1, "segment_id": 301, "kind": "segment",
					"branch": "train/integ~next/feature", "head": "integ-head-1",
					"tag": "integ-tag-1", "requested_by": "tester-integ",
				},
			},
			{
				Type: "segment_accepted", At: t2,
				Payload: map[string]any{
					"schema_version": -1, "segment_id": 301, "kind": "segment",
					"branch": "train/integ~next/feature", "head": "integ-head-2",
					"tag": "integ-tag-2", "requested_by": "tester-integ",
				},
			},
		})
		integPath := observeL2ChangesTargetPath(observeL2TargetInteg)
		resp = f.Get(f.A.Name, integPath, cursorQuery(0), observeL2WithQuery("wait", "0"))
		if !strings.Contains(resp.URL, "integ~next") {
			t.Errorf("observe l2: tilde changes URL = %q, want integ~next", resp.URL)
		}
		requireObserveSuccessHeaders(t, resp, observeL2ChangesSchema)
		page = observeL2DecodeChangePage(t, resp)
		if len(page.Events) != 1 || page.Events[0].Cursor != integIDs[0] ||
			page.Events[0].Target != observeL2TargetInteg ||
			page.Events[0].SegmentID == nil || *page.Events[0].SegmentID != 301 {
			t.Fatalf("observe l2: integ page = %+v, want one event for integ/next", page)
		}
		if page.UnsupportedEventID == nil || *page.UnsupportedEventID != integIDs[1] {
			t.Errorf("observe l2: integ unsupported_event_id = %v, want %d", page.UnsupportedEventID, integIDs[1])
		}
		if page.EventSchema != nil {
			t.Errorf("observe l2: integ event_schema = %q, want nil for invalid schema", *page.EventSchema)
		}
		if !page.HasMore || page.NextCursor != integIDs[0] ||
			page.SupportedSchema != observeL2EventSchema {
			t.Errorf("observe l2: integ page flags = %+v, want has_more at cursor %d", page, integIDs[0])
		}
		observeL2RequireChangeCursorHeader(t, resp, page)
		raw = resp.JSON(t)
		if raw["event_schema"] != nil {
			t.Errorf("observe l2: raw integ event_schema = %#v, want null", raw["event_schema"])
		}
		if unsupported, ok := raw["unsupported_event_id"].(json.Number); !ok ||
			unsupported.String() != strconv.FormatInt(integIDs[1], 10) {
			t.Errorf("observe l2: raw integ unsupported_event_id = %#v, want %d", raw["unsupported_event_id"], integIDs[1])
		}
	})

	t.Run("cursor_expired_returns_apperr_410", func(t *testing.T) {
		releaseEvents := f.H.DB().Raw(`SELECT id FROM train_events WHERE repo = ? AND target = ? ORDER BY id ASC`,
			observeL2RepoKey(t, f.H, f.A.Name), observeL2TargetRelease)
		var ids []int64
		if err := releaseEvents.Scan(&ids).Error; err != nil || len(ids) == 0 {
			t.Fatalf("observe l2: reading release event ids: %v, %v", ids, err)
		}
		observeL2SetCleanedEventID(t, f.H, f.A.Name, observeL2TargetRelease, ids[0])
		resp := f.Get(f.A.Name, observeL2ChangesTargetPath(observeL2TargetRelease), cursorQuery(0))
		requireObserveProblem(t, resp, http.StatusGone, apperr.CursorExpired)
	})

	t.Run("long_poll_timeout_empty_page", func(t *testing.T) {
		baseline := observeL2ClockWaiters(f.H.Clock(), 2*time.Second)
		results := observeL2AsyncGet(f.HTTP, f.A.Name, targetPath,
			cursorQuery(latest),
			observeL2WithQuery("wait", "2"),
			observeL2WithAccept(observeL2AcceptMediaType))
		observeL2WaitForClockWaiter(t, f.H.Clock(), baseline)
		select {
		case result := <-results:
			t.Fatalf("observe l2: long poll returned before timer elapsed: resp=%+v err=%v", result.Resp, result.Err)
		default:
		}
		f.H.Clock().Advance(2 * time.Second)
		result := observeL2AwaitResult(t, results, "long poll timeout")
		if result.Err != nil {
			t.Fatalf("observe l2: long poll timeout GET: %v", result.Err)
		}
		requireObserveSuccessHeaders(t, result.Resp, observeL2ChangesSchema)
		page := observeL2DecodeChangePage(t, result.Resp)
		if page.Cursor != latest || page.NextCursor != latest || page.HasMore ||
			len(page.Events) != 0 || page.EventSchema != nil || page.UnsupportedEventID != nil ||
			page.SupportedSchema != observeL2EventSchema {
			t.Errorf("observe l2: timeout page = %+v, want empty page at cursor %d", page, latest)
		}
		observeL2RequireChangeCursorHeader(t, result.Resp, page)
	})

	t.Run("long_poll_wakeup_and_cancel", func(t *testing.T) {
		baseline := observeL2ClockWaiters(f.H.Clock(), 5*time.Second)
		results := observeL2AsyncGet(f.HTTP, f.A.Name, targetPath,
			cursorQuery(latest),
			observeL2WithQuery("wait", "5"),
			observeL2WithAccept(observeL2AcceptMediaType))
		observeL2WaitForClockWaiter(t, f.H.Clock(), baseline)
		pause := f.Post(f.A.Name, observeL2TrainTargetAPIPath(observeL2TargetMain, "/pause"),
			map[string]any{"reason": "hold changes", "requested_by": "observe-l2"},
			observeL2WithContentType("application/json"))
		pause.RequireOK(t)
		result := observeL2AwaitResult(t, results, "long poll wake-up")
		if result.Err != nil {
			t.Fatalf("observe l2: long poll wake-up GET: %v", result.Err)
		}
		requireObserveSuccessHeaders(t, result.Resp, observeL2ChangesSchema)
		requireObserveNoProjectField(t, result.Resp)
		page := observeL2DecodeChangePage(t, result.Resp)
		if page.Cursor != latest || len(page.Events) != 1 || page.HasMore ||
			page.EventSchema != nil || page.UnsupportedEventID != nil ||
			page.SupportedSchema != observeL2EventSchema {
			t.Fatalf("observe l2: wake-up page = %+v, want one event after cursor %d", page, latest)
		}
		event := page.Events[0]
		if event.Type != "target_paused" || event.Target != observeL2TargetMain ||
			event.Schema != observeL2EventSchema || !event.Known || event.SegmentID != nil ||
			event.Cursor <= latest || page.NextCursor != event.Cursor || event.At.IsZero() {
			t.Errorf("observe l2: wake-up event = %+v, want target_paused after %d", event, latest)
		}
		observeL2RequireNoKeys(t, event.Payload, excludedKeys...)
		if event.Payload["schema_version"] != float64(1) ||
			event.Payload["reason"] != "hold changes" ||
			event.Payload["requested_by"] != "observe-l2" {
			t.Errorf("observe l2: wake-up payload = %#v, want schema_version 1 and pause fields", event.Payload)
		}
		observeL2RequireChangeCursorHeader(t, result.Resp, page)

		baseline = observeL2ClockWaiters(f.H.Clock(), 5*time.Second)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		cancelResults := observeL2AsyncGet(f.HTTP, f.A.Name, targetPath,
			cursorQuery(event.Cursor),
			observeL2WithQuery("wait", "5"),
			observeL2WithAccept(observeL2AcceptMediaType),
			observeL2WithContext(ctx))
		observeL2WaitForClockWaiter(t, f.H.Clock(), baseline)
		cancel()
		canceled := observeL2AwaitResult(t, cancelResults, "canceled long poll")
		if canceled.Err == nil {
			t.Fatalf("observe l2: canceled long poll returned status %d, want client cancellation error", canceled.Resp.Status)
		}
		if !errors.Is(canceled.Err, context.Canceled) {
			t.Errorf("observe l2: canceled long poll error = %v, want context.Canceled", canceled.Err)
		}
		if canceled.Resp != nil {
			t.Errorf("observe l2: canceled long poll response = %+v, want nil", canceled.Resp)
		}
	})
}
