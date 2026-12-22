package observe

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/testkit"
)

type observeReportTotalsEventSeed struct {
	Target  string
	Type    string
	At      time.Time
	Payload map[string]any
}

type observeReportTotalsSeed struct {
	segments []observeL2SegmentSeed
	events   []observeReportTotalsEventSeed
}

func observeReportTotalsSeedData(t testing.TB, h *testkit.Harness, project string, seed observeReportTotalsSeed) {
	t.Helper()
	repo := observeL2RepoKey(t, h, project)
	now := h.Clock().Now().UTC()
	targets := make(map[string]bool)
	err := h.DB().Transaction(func(tx *gorm.DB) error {
		for _, seg := range seed.segments {
			target := seg.Target
			if target == "" {
				target = observeL2TargetMain
			}
			kind := seg.Kind
			if kind == "" {
				kind = "segment"
			}
			requestedBy := seg.RequestedBy
			if requestedBy == "" {
				requestedBy = "tester"
			}
			if err := tx.Exec(`INSERT INTO train_segments
				(repo, target, branch, kind, base, head, tag, requested_by, state, accepted_at, ended)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				repo, target, seg.Branch, kind, seg.Base, seg.Head, seg.Tag,
				requestedBy, seg.State, seg.AcceptedAt.UTC(), seg.Ended.UTC()).Error; err != nil {
				return fmt.Errorf("inserting segment %s: %w", seg.Branch, err)
			}
			targets[target] = true
		}
		for _, ev := range seed.events {
			target := ev.Target
			if target == "" {
				target = observeL2TargetMain
			}
			payload := ev.Payload
			if payload == nil {
				payload = map[string]any{}
			}
			raw, err := json.Marshal(payload)
			if err != nil {
				return fmt.Errorf("encoding event %s payload: %w", ev.Type, err)
			}
			at := ev.At
			if at.IsZero() {
				at = now
			}
			if err := tx.Exec(`INSERT INTO train_events (repo, target, at, type, payload)
				VALUES (?, ?, ?, ?, ?)`,
				repo, target, at.UTC(), ev.Type, string(raw)).Error; err != nil {
				return fmt.Errorf("inserting event %s: %w", ev.Type, err)
			}
			targets[target] = true
		}
		for target := range targets {
			if err := tx.Exec(`UPDATE train_targets
				SET last_cursor = (SELECT COALESCE(MAX(id), 0) FROM train_events WHERE repo = ? AND target = ?),
				    updated = ?
				WHERE repo = ? AND target = ?`,
				repo, target, now, repo, target).Error; err != nil {
				return fmt.Errorf("updating target %s cursor: %w", target, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("observe l2: seeding report totals data for %s: %v", project, err)
	}
}

func observeReportTotalsMedian(values []int64) int64 {
	if len(values) == 0 {
		return 0
	}
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	middle := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[middle]
	}
	return (sorted[middle-1] + sorted[middle]) / 2
}

func observeReportTotalsKeys(t testing.TB, object map[string]any, label string, allowed ...string) {
	t.Helper()
	for key := range object {
		if !slices.Contains(allowed, key) {
			t.Errorf("observe l2: %s has unexpected key %q: %#v", label, key, object)
		}
	}
}

// TestObserveReportTotalsFullWindowBeyondLimit checks observe.report totals use full-window aggregates when target lists are truncated.
func TestObserveReportTotalsFullWindowBeyondLimit(t *testing.T) {
	f := startObserveL2Fixture(t)
	now := f.H.Clock().Now().UTC()
	defaultFrom := now.Add(-24 * time.Hour)
	base := now.Add(-time.Hour)
	const count = 210

	mainSeed := observeReportTotalsSeed{}
	for i := 1; i <= count; i++ {
		ended := base.Add(time.Duration(i) * time.Second)
		mainSeed.segments = append(mainSeed.segments, observeL2SegmentSeed{
			Target:      observeL2TargetMain,
			Branch:      fmt.Sprintf("train/main/seed-%d", i),
			Base:        fmt.Sprintf("base-%d", i),
			Head:        fmt.Sprintf("head-%d", i),
			Tag:         fmt.Sprintf("tag-%d", i),
			RequestedBy: "tester",
			State:       "landed",
			AcceptedAt:  ended.Add(-time.Duration(i) * time.Second),
			Ended:       ended,
		})
		reason := "cancelled"
		if i <= 10 {
			reason = "superseded"
		}
		at := base.Add(time.Duration(i) * time.Second)
		mainSeed.events = append(mainSeed.events,
			observeReportTotalsEventSeed{
				Target: observeL2TargetMain,
				Type:   "segment_voided",
				At:     at,
				Payload: map[string]any{
					"segment_id":    10000 + i,
					"reason":        reason,
					"reason_detail": fmt.Sprintf("void-%d", i),
					"by":            "tester",
					"next_base":     "base",
				},
			},
			observeReportTotalsEventSeed{
				Target: observeL2TargetMain,
				Type:   "target_breakage_opened",
				At:     at,
				Payload: map[string]any{
					"target":      observeL2TargetMain,
					"since":       at,
					"failing":     []any{},
					"last_passed": "last",
				},
			},
		)
		if i%10 != 0 {
			closedAt := at.Add(time.Duration(i) * time.Second)
			mainSeed.events = append(mainSeed.events, observeReportTotalsEventSeed{
				Target: observeL2TargetMain,
				Type:   "target_breakage_closed",
				At:     closedAt,
				Payload: map[string]any{
					"target":    observeL2TargetMain,
					"since":     at,
					"closed_at": closedAt,
					"fixed_by":  map[string]any{"segment_id": i, "head": fmt.Sprintf("fix-%d", i)},
				},
			})
		}
	}
	outOfWindowEnded := defaultFrom.Add(-time.Minute)
	mainSeed.segments = append(mainSeed.segments, observeL2SegmentSeed{
		Target:      observeL2TargetMain,
		Branch:      "train/main/old",
		Base:        "base-old",
		Head:        "head-old",
		Tag:         "old-landed",
		RequestedBy: "tester",
		State:       "landed",
		AcceptedAt:  outOfWindowEnded.Add(-9999 * time.Second),
		Ended:       outOfWindowEnded,
	})
	mainSeed.events = append(mainSeed.events, observeReportTotalsEventSeed{
		Target: observeL2TargetMain,
		Type:   "segment_voided",
		At:     defaultFrom.Add(-time.Minute),
		Payload: map[string]any{
			"segment_id":    20001,
			"reason":        "branch_changed",
			"reason_detail": "old",
			"by":            "tester",
			"next_base":     "base",
		},
	})
	oldSince := defaultFrom.Add(-2 * time.Minute)
	oldClosed := defaultFrom.Add(-time.Minute)
	mainSeed.events = append(mainSeed.events,
		observeReportTotalsEventSeed{
			Target: observeL2TargetMain,
			Type:   "target_breakage_opened",
			At:     oldSince,
			Payload: map[string]any{
				"target":      observeL2TargetMain,
				"since":       oldSince,
				"failing":     []any{},
				"last_passed": "last",
			},
		},
		observeReportTotalsEventSeed{
			Target: observeL2TargetMain,
			Type:   "target_breakage_closed",
			At:     oldClosed,
			Payload: map[string]any{
				"target":    observeL2TargetMain,
				"since":     oldSince,
				"closed_at": oldClosed,
				"fixed_by":  map[string]any{"segment_id": 1, "head": "old-fix"},
			},
		},
	)
	observeReportTotalsSeedData(t, f.H, f.A.Name, mainSeed)

	releaseEnded := now.Add(-2 * time.Hour)
	releaseSince := now.Add(-3 * time.Hour)
	releaseClosed := now.Add(-150 * time.Minute)
	observeReportTotalsSeedData(t, f.H, f.A.Name, observeReportTotalsSeed{
		segments: []observeL2SegmentSeed{{
			Target:      observeL2TargetRelease,
			Branch:      "train/release/one",
			Base:        "rel-base",
			Head:        "rel-head",
			Tag:         "release-landed",
			RequestedBy: "tester",
			State:       "landed",
			AcceptedAt:  releaseEnded.Add(-777 * time.Second),
			Ended:       releaseEnded,
		}},
		events: []observeReportTotalsEventSeed{
			{
				Target: observeL2TargetRelease,
				Type:   "segment_voided",
				At:     releaseEnded,
				Payload: map[string]any{
					"segment_id":    30001,
					"reason":        "timeout",
					"reason_detail": "release-timeout",
					"by":            "tester",
					"next_base":     "base",
				},
			},
			{
				Target: observeL2TargetRelease,
				Type:   "target_breakage_opened",
				At:     releaseSince,
				Payload: map[string]any{
					"target":      observeL2TargetRelease,
					"since":       releaseSince,
					"failing":     []any{},
					"last_passed": "last",
				},
			},
			{
				Target: observeL2TargetRelease,
				Type:   "target_breakage_closed",
				At:     releaseClosed,
				Payload: map[string]any{
					"target":    observeL2TargetRelease,
					"since":     releaseSince,
					"closed_at": releaseClosed,
					"fixed_by":  map[string]any{"segment_id": 1, "head": "rel-fix"},
				},
			},
		},
	})

	requireMainTotals := func(t testing.TB, totals observeL2ReportTotals) {
		t.Helper()
		if totals.Landed != count {
			t.Errorf("observe l2: total landed = %d, want %d", totals.Landed, count)
		}
		wantVoided := map[string]int{"cancelled": 200, "superseded": 10}
		if len(totals.VoidedByReason) != len(wantVoided) {
			t.Errorf("observe l2: total voided_by_reason = %v, want %v", totals.VoidedByReason, wantVoided)
		}
		for reason, want := range wantVoided {
			if totals.VoidedByReason[reason] != want {
				t.Errorf("observe l2: total voided_by_reason[%q] = %d, want %d", reason, totals.VoidedByReason[reason], want)
			}
		}
		if totals.MedianTimeToLandSeconds != 105 {
			t.Errorf("observe l2: total median_time_to_land_seconds = %d, want 105", totals.MedianTimeToLandSeconds)
		}
		if totals.OpenBreakages != 21 {
			t.Errorf("observe l2: total open_breakages = %d, want 21", totals.OpenBreakages)
		}
		if totals.BreakageSeconds != 19845 {
			t.Errorf("observe l2: total breakage_seconds = %d, want 19845", totals.BreakageSeconds)
		}
		if totals.CheckRuns != 0 || totals.CheckPassed != 0 || totals.CheckFailed != 0 ||
			totals.Retries != 0 || totals.UrgentInserts != 0 {
			t.Errorf("observe l2: total checks/counters = %+v, want zero", totals)
		}
		if totals.FirstPassNumerator != 0 || totals.FirstPassDenominator != count ||
			totals.FirstPass == nil || math.Abs(*totals.FirstPass) > 1e-12 {
			t.Errorf("observe l2: total first_pass = %+v, want 0/%d", totals, count)
		}
	}

	t.Run("full_window_totals_beyond_default_limit", func(t *testing.T) {
		resp := f.Get(f.A.Name, observeL2ReportPath,
			observeL2WithQuery("target", observeL2TargetMain))
		document := requireObserveSuccessHeaders(t, resp, observeL2ReportSchema)
		requireObserveNoProjectField(t, resp)
		requireObserveBodyExcludes(t, resp, "old-landed", "release-landed", "release-timeout")
		report := observeL2DecodeReport(t, resp)
		if !report.From.Equal(defaultFrom) || !report.To.Equal(now) {
			t.Errorf("observe l2: report bounds = %v/%v, want %v/%v", report.From, report.To, defaultFrom, now)
		}
		if len(report.Targets) != 1 || report.Targets[0].Target != observeL2TargetMain || len(report.Errors) != 0 {
			t.Fatalf("observe l2: report targets/errors = %+v/%+v, want main only", report.Targets, report.Errors)
		}
		target := report.Targets[0]
		if len(target.Landed) != 200 || len(target.Voided) != 200 || len(target.Breakages) != 200 {
			t.Fatalf("observe l2: truncated list lengths = %d/%d/%d, want 200/200/200",
				len(target.Landed), len(target.Voided), len(target.Breakages))
		}
		var hasMore map[string]any
		if err := json.Unmarshal(target.HasMore, &hasMore); err != nil {
			t.Fatalf("observe l2: decoding has_more %s: %v", target.HasMore, err)
		}
		for _, key := range []string{"landed", "voided", "breakages"} {
			if hasMore[key] != true {
				t.Errorf("observe l2: has_more[%q] = %v, want true", key, hasMore[key])
			}
		}
		if target.Landed[0].DurationSeconds != count || target.Landed[len(target.Landed)-1].DurationSeconds != 11 {
			t.Errorf("observe l2: truncated landed durations = first %d last %d, want %d and 11",
				target.Landed[0].DurationSeconds, target.Landed[len(target.Landed)-1].DurationSeconds, count)
		}
		requireMainTotals(t, report.Total)

		var truncatedDurations []int64
		for _, item := range target.Landed {
			truncatedDurations = append(truncatedDurations, item.DurationSeconds)
		}
		if oldMedian := observeReportTotalsMedian(truncatedDurations); oldMedian == report.Total.MedianTimeToLandSeconds {
			t.Errorf("observe l2: truncated median = %d, want different from full median %d",
				oldMedian, report.Total.MedianTimeToLandSeconds)
		}
		truncatedVoided := map[string]int{}
		for _, item := range target.Voided {
			truncatedVoided[item.Reason]++
		}
		if truncatedVoided["superseded"] != 0 || truncatedVoided["cancelled"] != 200 {
			t.Errorf("observe l2: truncated voided reasons = %v, want only cancelled 200", truncatedVoided)
		}
		if len(truncatedVoided) == len(report.Total.VoidedByReason) {
			t.Errorf("observe l2: truncated voided reasons = %v, want fewer reasons than totals %v",
				truncatedVoided, report.Total.VoidedByReason)
		}
		var truncatedOpen int
		var truncatedSeconds int64
		for _, item := range target.Breakages {
			if item.ClosedAt == nil {
				truncatedOpen++
				continue
			}
			if elapsed := item.ClosedAt.Sub(item.Since); elapsed > 0 {
				truncatedSeconds += int64(elapsed / time.Second)
			}
		}
		if truncatedOpen == report.Total.OpenBreakages || truncatedSeconds == report.Total.BreakageSeconds {
			t.Errorf("observe l2: truncated breakages open/seconds = %d/%d, want different from totals %d/%d",
				truncatedOpen, truncatedSeconds, report.Total.OpenBreakages, report.Total.BreakageSeconds)
		}

		observeReportTotalsKeys(t, document, "report", "schema", "from", "to", "targets", "total", "errors")
		rawTargets, ok := document["targets"].([]any)
		if !ok || len(rawTargets) != 1 {
			t.Fatalf("observe l2: raw targets = %#v, want one", document["targets"])
		}
		rawTarget, ok := rawTargets[0].(map[string]any)
		if !ok {
			t.Fatalf("observe l2: raw target = %#v, want object", rawTargets[0])
		}
		observeReportTotalsKeys(t, rawTarget, "target",
			"target", "landed", "voided", "checks", "rates", "breakages",
			"retries", "urgent_inserts", "performance", "has_more")
		rawTotal, ok := document["total"].(map[string]any)
		if !ok {
			t.Fatalf("observe l2: raw total = %#v, want object", document["total"])
		}
		observeReportTotalsKeys(t, rawTotal, "total",
			"landed", "voided_by_reason", "check_runs", "check_passed", "check_failed",
			"first_pass", "first_pass_numerator", "first_pass_denominator",
			"median_time_to_land_seconds", "open_breakages", "breakage_seconds",
			"retries", "urgent_inserts")
		requireObserveBodyExcludes(t, resp, "landed_durations", "aggregate")
	})

	t.Run("empty_window_totals", func(t *testing.T) {
		since := now.Add(-time.Hour)
		resp := f.Get(f.A.Name, observeL2ReportPath,
			observeL2WithQuery("target", observeL2TargetRelease),
			observeL2WithQuery("since", since.Format(time.RFC3339Nano)))
		requireObserveSuccessHeaders(t, resp, observeL2ReportSchema)
		report := observeL2DecodeReport(t, resp)
		if len(report.Targets) != 1 || report.Targets[0].Target != observeL2TargetRelease || len(report.Errors) != 0 {
			t.Fatalf("observe l2: empty report targets/errors = %+v/%+v, want release only",
				report.Targets, report.Errors)
		}
		target := report.Targets[0]
		if len(target.Landed) != 0 || len(target.Voided) != 0 || len(target.Breakages) != 0 {
			t.Errorf("observe l2: empty lists = %d/%d/%d, want empty",
				len(target.Landed), len(target.Voided), len(target.Breakages))
		}
		totals := report.Total
		if totals.Landed != 0 || totals.CheckRuns != 0 || totals.FirstPass != nil ||
			totals.FirstPassNumerator != 0 || totals.FirstPassDenominator != 0 ||
			totals.MedianTimeToLandSeconds != 0 || totals.OpenBreakages != 0 ||
			totals.BreakageSeconds != 0 || totals.Retries != 0 || totals.UrgentInserts != 0 {
			t.Errorf("observe l2: empty totals = %+v, want zero values", totals)
		}
		if totals.VoidedByReason == nil || len(totals.VoidedByReason) != 0 {
			t.Errorf("observe l2: empty voided_by_reason = %#v, want empty object", totals.VoidedByReason)
		}
	})

	t.Run("partial_failure_does_not_pollute_totals", func(t *testing.T) {
		observeL2InvalidateTarget(t, f.H, f.A.Name, observeL2TargetRelease)
		resp := f.Get(f.A.Name, observeL2ReportPath)
		requireObserveSuccessHeaders(t, resp, observeL2ReportSchema)
		report := observeL2DecodeReport(t, resp)
		if len(report.Targets) != 1 || report.Targets[0].Target != observeL2TargetMain {
			t.Fatalf("observe l2: partial targets = %+v, want main only", report.Targets)
		}
		if len(report.Errors) != 1 || report.Errors[0].Target != observeL2TargetRelease {
			t.Fatalf("observe l2: partial errors = %+v, want release failure", report.Errors)
		}
		requireMainTotals(t, report.Total)
	})
}
