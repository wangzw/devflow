package train

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"
)

// TestStatusSourceResourcesDefaultAndArbiter checks default resource pools,
// arbiter ResourceView translation and SelfHostedLabels handling.
func TestStatusSourceResourcesDefaultAndArbiter(t *testing.T) {
	t.Run("nil arbiter uses default resources", func(t *testing.T) {
		limit := 4
		env := newStatusTestEnv(t, func(cfg *Config, _ *statusTestGitHub) {
			cfg.MaxConcurrentJobs = &limit
			cfg.SelfHostedLabels = []string{"linux", "gpu"}
		})
		src := &serviceStatusSource{svc: env.svc}
		got := src.Resources("main")
		want := defaultStatusSource{cfg: env.svc.cfg}.Resources("main")
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("resources = %+v, want default %+v", got, want)
		}
		if len(got) != 3 {
			t.Fatalf("resources = %+v, want hosted and two self-hosted pools", got)
		}
		hosted := got[arbiterHostedPool]
		if hosted.MaxConcurrentJobs == nil || *hosted.MaxConcurrentJobs != 4 ||
			hosted.InProgress == nil || *hosted.InProgress != 0 || hosted.Pending != 0 ||
			hosted.Available == nil || *hosted.Available != 4 {
			t.Errorf("hosted resources = %+v, want max=4 in_progress=0 available=4", hosted)
		}
		for _, label := range []string{"linux", "gpu"} {
			pool, ok := got[label]
			if !ok {
				t.Errorf("resources missing label %q: %+v", label, got)
				continue
			}
			if pool.Online == nil || *pool.Online != 0 || pool.Busy == nil || *pool.Busy != 0 ||
				pool.Pending != 0 || pool.Available == nil || *pool.Available != 0 ||
				pool.MaxConcurrentJobs != nil || pool.InProgress != nil {
				t.Errorf("%s resources = %+v, want zero self-hosted values", label, pool)
			}
		}
	})

	t.Run("arbiter resource view and self hosted labels", func(t *testing.T) {
		limit := 2
		inProgress := 1
		hostedAvailable := 0
		linuxAvailable := 1
		arb := &statusTestArbiter{
			resources: map[string]ResourceSnapshot{
				arbiterHostedPool: {
					Pending:           1,
					MaxConcurrentJobs: &limit,
					InProgress:        &inProgress,
					Available:         &hostedAvailable,
				},
				"linux": {
					Online:    2,
					Busy:      1,
					Pending:   0,
					Available: &linuxAvailable,
				},
			},
			labels: []string{"linux", "gpu"},
		}
		env := newStatusTestEnv(t, nil)
		env.svc.arb = arb
		src := &serviceStatusSource{svc: env.svc}
		got := src.Resources("main")
		if len(got) != 3 {
			t.Fatalf("resources = %+v, want hosted, linux and gpu", got)
		}
		hosted := got[arbiterHostedPool]
		if hosted.MaxConcurrentJobs == nil || *hosted.MaxConcurrentJobs != 2 ||
			hosted.InProgress == nil || *hosted.InProgress != 1 || hosted.Pending != 1 ||
			hosted.Available == nil || *hosted.Available != 0 ||
			hosted.Online != nil || hosted.Busy != nil {
			t.Errorf("hosted resources = %+v, want max=2 in_progress=1 pending=1 available=0", hosted)
		}
		linux := got["linux"]
		if linux.Online == nil || *linux.Online != 2 || linux.Busy == nil || *linux.Busy != 1 ||
			linux.Pending != 0 || linux.Available == nil || *linux.Available != 1 ||
			linux.MaxConcurrentJobs != nil || linux.InProgress != nil {
			t.Errorf("linux resources = %+v, want online=2 busy=1 pending=0 available=1", linux)
		}
		gpu, ok := got["gpu"]
		if !ok {
			t.Fatalf("resources missing gpu label from SelfHostedLabels: %+v", got)
		}
		if gpu.Online == nil || *gpu.Online != 0 || gpu.Busy == nil || *gpu.Busy != 0 ||
			gpu.Pending != 0 || gpu.Available == nil || *gpu.Available != 0 ||
			gpu.MaxConcurrentJobs != nil || gpu.InProgress != nil {
			t.Errorf("gpu resources = %+v, want zero from SelfHostedLabels", gpu)
		}
	})

	t.Run("nil source and nil service are safe", func(t *testing.T) {
		var nilSource *serviceStatusSource
		if got := nilSource.Resources("main"); got != nil {
			t.Errorf("nil source resources = %+v, want nil", got)
		}
		if info, err := nilSource.SegmentRuntime(nil, segmentRow{}); err != nil || !reflect.DeepEqual(info, segmentRuntimeInfo{}) {
			t.Errorf("nil source SegmentRuntime = (%+v, %v), want zero", info, err)
		}
		if info, err := nilSource.TargetRuntime(nil, targetRow{}); err != nil || !reflect.DeepEqual(info, targetRuntimeInfo{}) {
			t.Errorf("nil source TargetRuntime = (%+v, %v), want zero", info, err)
		}
		if blocked, detail := nilSource.resourceBlocked(segmentRow{}); blocked || detail != "" {
			t.Errorf("nil source resourceBlocked = (%v, %q), want false empty", blocked, detail)
		}
		empty := &serviceStatusSource{}
		if got := empty.Resources("main"); got != nil {
			t.Errorf("empty service source resources = %+v, want nil", got)
		}
		if info, err := empty.SegmentRuntime(nil, segmentRow{}); err != nil || !reflect.DeepEqual(info, segmentRuntimeInfo{}) {
			t.Errorf("empty service source SegmentRuntime = (%+v, %v), want zero", info, err)
		}
		if info, err := empty.TargetRuntime(nil, targetRow{}); err != nil || !reflect.DeepEqual(info, targetRuntimeInfo{}) {
			t.Errorf("empty service source TargetRuntime = (%+v, %v), want zero", info, err)
		}
		if blocked, detail := empty.resourceBlocked(segmentRow{}); blocked || detail != "" {
			t.Errorf("empty service source resourceBlocked = (%v, %q), want false empty", blocked, detail)
		}
		zero := defaultStatusSource{}.Resources("main")
		if len(zero) != 1 {
			t.Fatalf("zero default resources = %+v, want hosted only", zero)
		}
		hosted := zero[arbiterHostedPool]
		if hosted.MaxConcurrentJobs != nil || hosted.InProgress == nil || *hosted.InProgress != 0 || hosted.Available != nil {
			t.Errorf("zero default hosted = %+v, want unlimited empty hosted", hosted)
		}
	})
}

// TestStatusSourceFailureEvidence checks persisted failed-run evidence grouping,
// tests, diff files and attempts through the arbiter-backed status source.
func TestStatusSourceFailureEvidence(t *testing.T) {
	t.Run("persisted failure evidence", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, nil)
		seg := statusTestSeedSegment(t, env, "train/main/failed", func(row *segmentRow) {
			row.State = "failed"
		})
		started := env.now.Add(-time.Minute)
		run := statusTestSeedRun(t, env, seg.ID, 902, 2, &started, nil)
		diffJSON := `["a.go","b.go"]`
		runID := run.ID
		for _, testName := range []string{"TestA", "TestB"} {
			statusTestSeedFailure(t, env, seg.ID, failureRow{
				RunID:      &runID,
				Source:     "check_run",
				CheckName:  "unit",
				AppID:      15368,
				Test:       testName,
				Job:        "unit",
				Conclusion: "failure",
				LogURL:     "https://example.test/jobs/10",
			}, diffJSON, 2)
		}
		statusTestSeedFailure(t, env, seg.ID, failureRow{
			Source:    "commit_status",
			CheckName: "deploy",
			State:     "failure",
			TargetURL: "https://example.test/status",
		}, diffJSON, 2)
		otherRun := statusTestSeedRun(t, env, seg.ID, 905, 1, &started, nil)
		otherRunID := otherRun.ID
		evidenceJSON := `{"check":"lint","app_id":7,"source":"check_run","job":"lint","conclusion":"failure","tests":["TestLint"]}`
		statusTestSeedFailure(t, env, seg.ID, failureRow{
			RunID:     &otherRunID,
			Source:    "check_run",
			CheckName: "lint",
			AppID:     7,
			Test:      "TestExtra",
			Evidence:  evidenceJSON,
		}, "", 0)
		env.svc.statusSource = &serviceStatusSource{svc: env.svc}

		resp, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		if len(resp.Segments) != 1 {
			t.Fatalf("segments = %+v, want one", resp.Segments)
		}
		segStatus := resp.Segments[0]
		if segStatus.BlockedBy != "failure_pending" || segStatus.BlockedDetail != nil || segStatus.Failure == nil {
			t.Fatalf("segment status = %+v, want failure evidence", segStatus)
		}
		failure := segStatus.Failure
		if len(failure.Checks) != 3 {
			t.Fatalf("failure checks = %+v, want three", failure.Checks)
		}
		unit := failure.Checks[0]
		if unit.Check != "unit" || unit.Source != "check_run" || unit.AppID != 15368 ||
			unit.RunID == nil || *unit.RunID != 902 ||
			unit.Job == nil || *unit.Job != "unit" || unit.Conclusion == nil || *unit.Conclusion != "failure" ||
			unit.LogURL == nil || *unit.LogURL != "https://example.test/jobs/10" ||
			!reflect.DeepEqual(unit.Tests, []string{"TestA", "TestB"}) {
			t.Errorf("unit failure check = %+v", unit)
		}
		deploy := failure.Checks[1]
		if deploy.Check != "deploy" || deploy.Source != "commit_status" || deploy.State == nil || *deploy.State != "failure" ||
			deploy.TargetURL == nil || *deploy.TargetURL != "https://example.test/status" ||
			deploy.RunID != nil || deploy.Job != nil || deploy.Conclusion != nil ||
			deploy.Tests == nil || len(deploy.Tests) != 0 {
			t.Errorf("deploy failure check = %+v", deploy)
		}
		lint := failure.Checks[2]
		if lint.Check != "lint" || lint.AppID != 7 || lint.Job == nil || *lint.Job != "lint" ||
			!reflect.DeepEqual(lint.Tests, []string{"TestLint", "TestExtra"}) {
			t.Errorf("lint failure check = %+v", lint)
		}
		if !reflect.DeepEqual(failure.DiffFiles, []string{"a.go", "b.go"}) || failure.DiffFileCount != 2 || failure.Attempts != 2 {
			t.Errorf("failure metadata = %+v, want diff files a.go b.go count 2 attempts 2", failure)
		}
		doc := statusTestDecodeJSON(t, resp)
		segmentsJSON := doc["segments"].([]any)
		failureJSON, ok := segmentsJSON[0].(map[string]any)["failure"].(map[string]any)
		if !ok || len(failureJSON["checks"].([]any)) != 3 {
			t.Errorf("failure JSON = %#v, want three checks", failureJSON)
		}
	})

	t.Run("no failure rows leaves failure nil", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, nil)
		statusTestSeedSegment(t, env, "train/main/failed-empty", func(row *segmentRow) {
			row.State = "failed"
		})
		env.svc.statusSource = &serviceStatusSource{svc: env.svc}
		resp, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		seg := resp.Segments[0]
		if seg.BlockedBy != "failure_pending" || seg.Failure != nil {
			t.Errorf("empty failed segment = %+v, want failure_pending with nil failure", seg)
		}
	})

	t.Run("segment diff files fallback", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, nil)
		seg := statusTestSeedSegment(t, env, "train/main/failed-diff", func(row *segmentRow) {
			row.State = "failed"
			row.DiffFiles = `["fallback.go","other.go"]`
		})
		statusTestSeedFailure(t, env, seg.ID, failureRow{
			Source:     "check_run",
			CheckName:  "unit",
			Conclusion: "failure",
		}, "", 0)
		env.svc.statusSource = &serviceStatusSource{svc: env.svc}
		resp, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		failure := resp.Segments[0].Failure
		if failure == nil {
			t.Fatal("failure = nil, want evidence")
		}
		if !reflect.DeepEqual(failure.DiffFiles, []string{"fallback.go", "other.go"}) || failure.DiffFileCount != 2 || failure.Attempts != 1 {
			t.Errorf("segment diff fallback = %+v, want fallback.go other.go count 2 attempts 1", failure)
		}
	})
}

// TestStatusSourceWaitingForCheck checks waiting_for_check messages from
// persisted wait metadata and pending check runs.
func TestStatusSourceWaitingForCheck(t *testing.T) {
	statusFor := func(t *testing.T, env *statusTestEnv) SegmentStatus {
		t.Helper()
		env.svc.statusSource = &serviceStatusSource{svc: env.svc}
		resp, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		if len(resp.Segments) != 1 {
			t.Fatalf("segments = %+v, want one", resp.Segments)
		}
		return resp.Segments[0]
	}

	t.Run("check wait names are trimmed and deduplicated", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, nil)
		statusTestSeedSegment(t, env, "train/main/wait-names", func(row *segmentRow) {
			row.State = "checking"
			row.CheckWaitCount = 1
			row.CheckWaitNames = `[" lint ","unit","lint",""]`
		})
		seg := statusFor(t, env)
		if seg.BlockedBy != "waiting_for_check" || seg.BlockedDetail == nil || *seg.BlockedDetail != "2 required checks pending: lint, unit" {
			t.Errorf("segment block = %s/%v, want waiting_for_check with lint, unit", seg.BlockedBy, seg.BlockedDetail)
		}
	})

	t.Run("check wait count only", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, nil)
		statusTestSeedSegment(t, env, "train/main/wait-count", func(row *segmentRow) {
			row.State = "checking"
			row.CheckWaitCount = 3
		})
		seg := statusFor(t, env)
		if seg.BlockedBy != "waiting_for_check" || seg.BlockedDetail == nil || *seg.BlockedDetail != "3 required checks pending" {
			t.Errorf("segment block = %s/%v, want count 3", seg.BlockedBy, seg.BlockedDetail)
		}
	})

	t.Run("pending check runs from latest attempt", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, nil)
		seg := statusTestSeedSegment(t, env, "train/main/wait-runs", func(row *segmentRow) {
			row.State = "checking"
		})
		started := env.now.Add(-time.Minute)
		oldRun := statusTestSeedRun(t, env, seg.ID, 901, 1, &started, nil)
		newRun := statusTestSeedRun(t, env, seg.ID, 902, 2, &started, nil)
		statusTestSeedCheckRun(t, env, oldRun.ID, seg.ID, 101, "old", "in_progress", "")
		statusTestSeedCheckRun(t, env, newRun.ID, seg.ID, 201, "unit", "in_progress", "")
		statusTestSeedCheckRun(t, env, newRun.ID, seg.ID, 202, "lint", "completed", "success")
		statusTestSeedCheckRun(t, env, newRun.ID, seg.ID, 203, "race", "queued", "")
		statusTestSeedCheckRun(t, env, newRun.ID, seg.ID, 204, "unit", "queued", "")
		segStatus := statusFor(t, env)
		if segStatus.BlockedBy != "waiting_for_check" || segStatus.BlockedDetail == nil || *segStatus.BlockedDetail != "2 required checks pending: unit, race" {
			t.Errorf("segment block = %s/%v, want waiting_for_check with unit, race", segStatus.BlockedBy, segStatus.BlockedDetail)
		}
	})

	t.Run("pending run without check runs", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, nil)
		seg := statusTestSeedSegment(t, env, "train/main/wait-run", func(row *segmentRow) {
			row.State = "checking"
		})
		started := env.now.Add(-time.Minute)
		statusTestSeedRun(t, env, seg.ID, 903, 1, &started, nil)
		segStatus := statusFor(t, env)
		if segStatus.BlockedBy != "waiting_for_check" || segStatus.BlockedDetail == nil || *segStatus.BlockedDetail != "1 required checks pending" {
			t.Errorf("segment block = %s/%v, want pending run count", segStatus.BlockedBy, segStatus.BlockedDetail)
		}
	})

	t.Run("completed checks on ended run use fallback", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, nil)
		seg := statusTestSeedSegment(t, env, "train/main/wait-done", func(row *segmentRow) {
			row.State = "checking"
		})
		started := env.now.Add(-time.Minute)
		ended := env.now
		run := statusTestSeedRun(t, env, seg.ID, 904, 1, &started, &ended)
		statusTestSeedCheckRun(t, env, run.ID, seg.ID, 301, "unit", "completed", "success")
		segStatus := statusFor(t, env)
		if segStatus.BlockedBy != "waiting_for_check" || segStatus.BlockedDetail == nil || *segStatus.BlockedDetail != "required checks pending" {
			t.Errorf("segment block = %s/%v, want fallback detail", segStatus.BlockedBy, segStatus.BlockedDetail)
		}
	})
}

// TestStatusSourceBranchProtectedDetail checks branch_protected details from
// persisted land actions, including fallback and action selection rules.
func TestStatusSourceBranchProtectedDetail(t *testing.T) {
	t.Run("detail from failed land action", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, nil)
		seg := statusTestSeedSegment(t, env, "train/main/protected", func(row *segmentRow) {
			row.State = "passed"
		})
		statusTestSeedLandAction(t, env, "main", actionIntent{
			Target:    "main",
			SegmentID: seg.ID,
			Head:      seg.Head,
		}, actionFailed, actionResult{Error: "required status checks must pass", ErrorKind: "branch-protected"})
		env.svc.statusSource = &serviceStatusSource{svc: env.svc}

		resp, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		got := resp.Segments[0]
		if got.BlockedBy != "branch_protected" || got.BlockedDetail == nil || *got.BlockedDetail != "required status checks must pass" {
			t.Errorf("segment block = %s/%v, want branch_protected detail", got.BlockedBy, got.BlockedDetail)
		}
		doc := statusTestDecodeJSON(t, resp)
		segJSON := doc["segments"].([]any)[0].(map[string]any)
		if segJSON["blocked_by"] != "branch_protected" || segJSON["blocked_detail"] != "required status checks must pass" {
			t.Errorf("branch_protected JSON = %#v", segJSON)
		}
	})

	t.Run("empty error uses fallback detail", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, nil)
		seg := statusTestSeedSegment(t, env, "train/main/protected-empty", func(row *segmentRow) {
			row.State = "passed"
		})
		statusTestSeedLandAction(t, env, "main", actionIntent{
			Target:    "main",
			SegmentID: seg.ID,
			Head:      seg.Head,
		}, actionFailed, actionResult{ErrorKind: "branch-protected"})
		env.svc.statusSource = &serviceStatusSource{svc: env.svc}
		resp, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		got := resp.Segments[0]
		if got.BlockedBy != "branch_protected" || got.BlockedDetail == nil || *got.BlockedDetail != "branch protection rejected the update" {
			t.Errorf("segment block = %s/%v, want branch protection fallback", got.BlockedBy, got.BlockedDetail)
		}
	})

	t.Run("newest matching pending action hides older failure", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, nil)
		seg := statusTestSeedSegment(t, env, "train/main/protected-pending", func(row *segmentRow) {
			row.State = "passed"
		})
		intent := actionIntent{Target: "main", SegmentID: seg.ID, Head: seg.Head}
		statusTestSeedLandAction(t, env, "main", intent, actionFailed, actionResult{Error: "old failure", ErrorKind: "branch-protected"})
		statusTestSeedLandAction(t, env, "main", intent, actionPending, actionResult{})
		env.svc.statusSource = &serviceStatusSource{svc: env.svc}
		resp, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		if got := resp.Segments[0]; got.BlockedBy != "none" || got.BlockedDetail != nil {
			t.Errorf("segment block = %s/%v, want none/null for pending newest land", got.BlockedBy, got.BlockedDetail)
		}
	})

	t.Run("malformed newer action is skipped", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, nil)
		seg := statusTestSeedSegment(t, env, "train/main/protected-malformed", func(row *segmentRow) {
			row.State = "passed"
		})
		statusTestSeedLandAction(t, env, "main", actionIntent{
			Target:    "main",
			SegmentID: seg.ID,
			Head:      seg.Head,
		}, actionFailed, actionResult{Error: "valid detail", ErrorKind: "branch-protected"})
		if _, err := env.svc.store.insertAction(env.db, actionRow{
			Repo:    env.repo,
			Target:  "main",
			Kind:    actionKindLand,
			Intent:  "{bad",
			Status:  string(actionFailed),
			Created: env.now.Add(time.Second),
		}); err != nil {
			t.Fatalf("inserting malformed land action: %v", err)
		}
		env.svc.statusSource = &serviceStatusSource{svc: env.svc}
		resp, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		got := resp.Segments[0]
		if got.BlockedBy != "branch_protected" || got.BlockedDetail == nil || *got.BlockedDetail != "valid detail" {
			t.Errorf("segment block = %s/%v, want older valid branch_protected detail", got.BlockedBy, got.BlockedDetail)
		}
	})

	t.Run("non branch protected failure is ignored", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, nil)
		seg := statusTestSeedSegment(t, env, "train/main/protected-other", func(row *segmentRow) {
			row.State = "passed"
		})
		statusTestSeedLandAction(t, env, "main", actionIntent{
			Target:    "main",
			SegmentID: seg.ID,
			Head:      seg.Head,
		}, actionFailed, actionResult{Error: "conflict", ErrorKind: "conflict"})
		env.svc.statusSource = &serviceStatusSource{svc: env.svc}
		resp, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		if got := resp.Segments[0]; got.BlockedBy != "none" || got.BlockedDetail != nil {
			t.Errorf("segment block = %s/%v, want none/null", got.BlockedBy, got.BlockedDetail)
		}
	})
}

// TestStatusSourceTargetRuntimeBreakage checks TargetRuntime parses persisted
// breakage failure details and generates breakage detail text.
func TestStatusSourceTargetRuntimeBreakage(t *testing.T) {
	loadTarget := func(t *testing.T, env *statusTestEnv) targetRow {
		t.Helper()
		row, found, err := env.svc.store.targetByKey(env.db, env.repo, "main")
		if err != nil || !found {
			t.Fatalf("loading target: found=%v err=%v", found, err)
		}
		return row
	}

	t.Run("valid failing checks json", func(t *testing.T) {
		brokenAt := time.Date(2026, 12, 14, 8, 40, 0, 0, time.UTC)
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, func(row *targetRow) {
			row.BrokenAt = statusTestTimePtr(brokenAt)
			row.BrokenLastPassed = "good-head"
			row.BrokenDetail = `[{"check":"ci","app_id":7,"source":"check_run","tests":[]},{"check":"lint","source":"check_run"}]`
		})
		statusTestSeedSegment(t, env, "train/main/segb", func(row *segmentRow) {
			row.State = "accepted"
		})
		src := &serviceStatusSource{svc: env.svc}
		info, err := src.TargetRuntime(env.db, loadTarget(t, env))
		if err != nil {
			t.Fatalf("TargetRuntime: %v", err)
		}
		if len(info.Failing) != 2 || info.BreakageDetail != "" {
			t.Fatalf("TargetRuntime info = %+v, want two failing checks and no override detail", info)
		}
		if info.Failing[0].Tests == nil || len(info.Failing[0].Tests) != 0 || info.Failing[1].Tests == nil {
			t.Errorf("failing tests slices = %+v, want empty non-nil", info.Failing)
		}

		env.svc.statusSource = src
		resp, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		if resp.Broken == nil || len(resp.Broken.Failing) != 2 || resp.Broken.Failing[0].Check != "ci" || resp.Broken.Failing[0].AppID != 7 {
			t.Errorf("broken = %+v, want failing ci app 7 and lint", resp.Broken)
		}
		seg := resp.Segments[0]
		if seg.BlockedBy != "breakage" || seg.BlockedDetail == nil || *seg.BlockedDetail != "broken since 2026-12-14T08:40:00Z: failing ci, lint" {
			t.Errorf("segment block = %s/%v, want generated breakage detail", seg.BlockedBy, seg.BlockedDetail)
		}
	})

	t.Run("empty failing array sets breakage detail", func(t *testing.T) {
		brokenAt := time.Date(2026, 12, 14, 8, 40, 0, 0, time.UTC)
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, func(row *targetRow) {
			row.BrokenAt = statusTestTimePtr(brokenAt)
			row.BrokenLastPassed = "good-head"
			row.BrokenDetail = `[]`
		})
		statusTestSeedSegment(t, env, "train/main/segb", func(row *segmentRow) {
			row.State = "accepted"
		})
		src := &serviceStatusSource{svc: env.svc}
		info, err := src.TargetRuntime(nil, loadTarget(t, env))
		if err != nil {
			t.Fatalf("TargetRuntime: %v", err)
		}
		if info.Failing == nil || len(info.Failing) != 0 || info.BreakageDetail != "broken since 2026-12-14T08:40:00Z" {
			t.Errorf("TargetRuntime info = %+v, want empty failing and since detail", info)
		}
		env.svc.statusSource = src
		resp, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		if resp.Broken == nil || resp.Broken.Failing == nil || len(resp.Broken.Failing) != 0 {
			t.Errorf("broken = %+v, want empty non-nil failing", resp.Broken)
		}
		seg := resp.Segments[0]
		if seg.BlockedBy != "breakage" || seg.BlockedDetail == nil || *seg.BlockedDetail != "broken since 2026-12-14T08:40:00Z" {
			t.Errorf("segment block = %s/%v, want since detail", seg.BlockedBy, seg.BlockedDetail)
		}
	})

	t.Run("invalid broken detail json", func(t *testing.T) {
		brokenAt := time.Date(2026, 12, 14, 8, 40, 0, 0, time.UTC)
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, func(row *targetRow) {
			row.BrokenAt = statusTestTimePtr(brokenAt)
			row.BrokenDetail = "{bad"
		})
		statusTestSeedSegment(t, env, "train/main/segb", func(row *segmentRow) {
			row.State = "accepted"
		})
		src := &serviceStatusSource{svc: env.svc}
		info, err := src.TargetRuntime(nil, loadTarget(t, env))
		if err != nil {
			t.Fatalf("TargetRuntime: %v", err)
		}
		if info.Failing != nil || info.BreakageDetail != "" {
			t.Errorf("TargetRuntime info = %+v, want zero for invalid json", info)
		}
		env.svc.statusSource = src
		resp, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		if resp.Broken == nil || resp.Broken.Failing == nil || len(resp.Broken.Failing) != 0 {
			t.Errorf("broken = %+v, want empty non-nil failing", resp.Broken)
		}
		seg := resp.Segments[0]
		if seg.BlockedBy != "breakage" || seg.BlockedDetail == nil || *seg.BlockedDetail != "broken since 2026-12-14T08:40:00Z: {bad" {
			t.Errorf("segment block = %s/%v, want raw broken detail", seg.BlockedBy, seg.BlockedDetail)
		}
	})

	t.Run("healthy target returns zero", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, func(row *targetRow) {
			row.BrokenDetail = `[{"check":"ci"}]`
		})
		src := &serviceStatusSource{svc: env.svc}
		info, err := src.TargetRuntime(nil, loadTarget(t, env))
		if err != nil || !reflect.DeepEqual(info, targetRuntimeInfo{}) {
			t.Errorf("TargetRuntime healthy = (%+v, %v), want zero", info, err)
		}
	})
}

// TestStatusSourceResourceBlockedFromArbiter checks resource blocking comes
// from the arbiter interface and skips non-accepted or already-blocked rows.
func TestStatusSourceResourceBlockedFromArbiter(t *testing.T) {
	env := newStatusTestEnv(t, nil)
	statusTestSeedTarget(t, env, nil)
	accepted := statusTestSeedSegment(t, env, "train/main/accepted", func(row *segmentRow) {
		row.State = "accepted"
	})
	conflict := statusTestSeedSegment(t, env, "train/main/conflict", func(row *segmentRow) {
		row.State = "accepted"
	})
	checking := statusTestSeedSegment(t, env, "train/main/checking", func(row *segmentRow) {
		row.State = "checking"
	})
	statusTestSeedSegment(t, env, "train/main/passed", func(row *segmentRow) {
		row.State = "passed"
	})
	var hookMu sync.Mutex
	var hookIDs []int64
	arb := &statusTestArbiter{
		blocked: map[int64]statusTestBlocked{
			accepted.ID: {blocked: true, detail: "pool=hosted demand=1 available=0"},
			conflict.ID: {blocked: true, detail: arbiterPoolConflictDetail},
		},
		onResourceBlocked: func(seg segmentRow) {
			hookMu.Lock()
			hookIDs = append(hookIDs, seg.ID)
			hookMu.Unlock()
		},
	}
	env.svc.arb = arb
	env.svc.statusSource = &serviceStatusSource{svc: env.svc}

	resp, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if len(resp.Segments) != 4 {
		t.Fatalf("segments = %+v, want four", resp.Segments)
	}
	if got := resp.Segments[0]; got.BlockedBy != "resources" || got.BlockedDetail == nil || *got.BlockedDetail != "pool=hosted demand=1 available=0" {
		t.Errorf("accepted segment block = %s/%v, want resources detail", got.BlockedBy, got.BlockedDetail)
	}
	if got := resp.Segments[1]; got.BlockedBy != "resources" || got.BlockedDetail == nil || *got.BlockedDetail != arbiterPoolConflictDetail {
		t.Errorf("conflict segment block = %s/%v, want pool conflict detail", got.BlockedBy, got.BlockedDetail)
	}
	if got := resp.Segments[2]; got.BlockedBy != "waiting_for_check" || got.BlockedDetail == nil || *got.BlockedDetail != "required checks pending" {
		t.Errorf("checking segment block = %s/%v, want waiting_for_check", got.BlockedBy, got.BlockedDetail)
	}
	if got := resp.Segments[3]; got.BlockedBy != "predecessor_not_landed" || got.BlockedDetail == nil || *got.BlockedDetail != fmt.Sprintf("%d", checking.ID) {
		t.Errorf("passed segment block = %s/%v, want predecessor %d", got.BlockedBy, got.BlockedDetail, checking.ID)
	}
	if calls := arb.blockedCalls(); len(calls) != 2 || calls[0].ID != accepted.ID || calls[1].ID != conflict.ID {
		t.Errorf("resourceBlocked calls = %+v, want only accepted segments %d/%d", calls, accepted.ID, conflict.ID)
	}
	hookMu.Lock()
	gotHook := append([]int64(nil), hookIDs...)
	hookMu.Unlock()
	if !reflect.DeepEqual(gotHook, []int64{accepted.ID, conflict.ID}) {
		t.Errorf("resourceBlocked hook ids = %v, want %v", gotHook, []int64{accepted.ID, conflict.ID})
	}

	t.Run("already blocked source skips arbiter", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, nil)
		statusTestSeedSegment(t, env, "train/main/accepted", func(row *segmentRow) {
			row.State = "accepted"
		})
		arb := &statusTestArbiter{
			blocked: map[int64]statusTestBlocked{1: {blocked: true, detail: "from arbiter"}},
		}
		env.svc.arb = arb
		env.svc.statusSource = &statusTestSource{
			segment: func(segmentRow) (segmentRuntimeInfo, error) {
				return segmentRuntimeInfo{ResourceBlocked: true, ResourceBlockedDetail: "from source"}, nil
			},
		}
		resp, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		got := resp.Segments[0]
		if got.BlockedBy != "resources" || got.BlockedDetail == nil || *got.BlockedDetail != "from source" {
			t.Errorf("segment block = %s/%v, want source detail", got.BlockedBy, got.BlockedDetail)
		}
		if calls := arb.blockedCalls(); len(calls) != 0 {
			t.Errorf("resourceBlocked calls = %+v, want none when source already blocked", calls)
		}
	})

	t.Run("nil arbiter returns not blocked", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		src := &serviceStatusSource{svc: env.svc}
		if blocked, detail := src.resourceBlocked(segmentRow{ID: 1}); blocked || detail != "" {
			t.Errorf("resourceBlocked without arbiter = (%v, %q), want false empty", blocked, detail)
		}
	})
}

// TestStatusSourceNilAndNoArbiterFallback checks Status falls back to default
// resources and zero runtime details without a status source or arbiter.
func TestStatusSourceNilAndNoArbiterFallback(t *testing.T) {
	t.Run("nil status source uses default source", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, nil)
		statusTestSeedSegment(t, env, "train/main/failed", func(row *segmentRow) {
			row.State = "failed"
		})
		statusTestSeedSegment(t, env, "train/main/accepted", nil)
		statusTestSeedSegment(t, env, "train/main/checking", func(row *segmentRow) {
			row.State = "checking"
		})
		env.svc.statusSource = nil
		resp, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		wantResources := defaultStatusSource{cfg: env.svc.cfg}.Resources("main")
		if !reflect.DeepEqual(resp.Resources, wantResources) {
			t.Errorf("resources = %+v, want default %+v", resp.Resources, wantResources)
		}
		if len(resp.Segments) != 3 {
			t.Fatalf("segments = %+v, want three", resp.Segments)
		}
		if resp.Segments[0].BlockedBy != "failure_pending" || resp.Segments[0].Failure != nil {
			t.Errorf("failed segment = %+v, want failure_pending with nil failure", resp.Segments[0])
		}
		if resp.Segments[1].BlockedBy != "none" || resp.Segments[1].BlockedDetail != nil {
			t.Errorf("accepted segment = %+v, want none", resp.Segments[1])
		}
		if resp.Segments[2].BlockedBy != "waiting_for_check" || resp.Segments[2].BlockedDetail == nil || *resp.Segments[2].BlockedDetail != "required checks pending" {
			t.Errorf("checking segment = %+v, want fallback waiting", resp.Segments[2])
		}
	})

	t.Run("typed nil status source is safe", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, nil)
		statusTestSeedSegment(t, env, "train/main/accepted", nil)
		var typed *serviceStatusSource
		env.svc.statusSource = typed
		resp, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("Status with typed nil source: %v", err)
		}
		wantResources := defaultStatusSource{cfg: env.svc.cfg}.Resources("main")
		if !reflect.DeepEqual(resp.Resources, wantResources) {
			t.Errorf("resources = %+v, want default %+v", resp.Resources, wantResources)
		}
		if got := resp.Segments[0]; got.BlockedBy != "none" || got.BlockedDetail != nil {
			t.Errorf("segment block = %s/%v, want none/null", got.BlockedBy, got.BlockedDetail)
		}
	})

	t.Run("serviceStatusSource with nil service is safe", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, nil)
		statusTestSeedSegment(t, env, "train/main/accepted", nil)
		env.svc.statusSource = &serviceStatusSource{}
		resp, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("Status with service-less source: %v", err)
		}
		wantResources := defaultStatusSource{cfg: env.svc.cfg}.Resources("main")
		if !reflect.DeepEqual(resp.Resources, wantResources) {
			t.Errorf("resources = %+v, want default %+v", resp.Resources, wantResources)
		}
		if got := resp.Segments[0]; got.BlockedBy != "none" || got.BlockedDetail != nil {
			t.Errorf("segment block = %s/%v, want none/null", got.BlockedBy, got.BlockedDetail)
		}
	})
}

func TestStatusSourceHelperFailureParsing(t *testing.T) {
	if got := parseFailureDiffFiles(""); got != nil {
		t.Errorf("parseFailureDiffFiles(empty) = %#v, want nil", got)
	}
	if got := parseFailureDiffFiles("{bad"); got != nil {
		t.Errorf("parseFailureDiffFiles(invalid) = %#v, want nil", got)
	}
	if got := parseFailureDiffFiles("null"); got == nil || len(got) != 0 {
		t.Errorf("parseFailureDiffFiles(null) = %#v, want non-nil empty", got)
	}
	if got := parseFailureDiffFiles(`["a.go"]`); !reflect.DeepEqual(got, []string{"a.go"}) {
		t.Errorf("parseFailureDiffFiles(valid) = %#v, want [a.go]", got)
	}
	raw, err := json.Marshal(actionResult{Error: "detail", ErrorKind: "branch-protected"})
	if err != nil {
		t.Fatalf("marshalling result: %v", err)
	}
	if got := storedActionResult(string(raw)); got.Error != "detail" || got.ErrorKind != "branch-protected" {
		t.Errorf("storedActionResult = %+v", got)
	}
}
