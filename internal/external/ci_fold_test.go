package external

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

func newCIFoldHarness(t *testing.T, keys map[string]string) *ciHarness {
	t.Helper()
	h := newCIHarness(t)
	if err := h.m.gh.Authenticate(t.Context()); err != nil {
		t.Fatalf("authenticate fake GitHub: %v", err)
	}
	seedCIHistoryPosition(t, h.m.db, h.id, keys, ciPositionSeed{})
	return h
}

func ciFoldOutcome(run int64, attempt int, commit string, created, started, finished time.Time, conclusion string, failedJobs []string, url string, result bool) ciAttemptOutcome {
	return ciAttemptOutcome{
		Attempt: ciAttemptRow{
			Run: run, Attempt: attempt, Commit: commit, CreatedAt: created,
			StartedAt: started, FinishedAt: finished, Conclusion: conclusion,
			FailedJobs: failedJobs, URL: url,
		},
		Result: result,
	}
}

func applyCIFoldPlan(t *testing.T, h *ciHarness, plan ciFoldPlan) {
	t.Helper()
	snapshotWrite(t, h.m, h.id, plan.apply)
}

func commitCIFoldPlan(h *ciHarness, plan ciFoldPlan) error {
	return h.m.commitPart(h.t.Context(), h.id, plan.apply, nil)
}

func ciFoldStoredAttempts(t *testing.T, m *module, id ProjectID, commit string) []ciAttemptRow {
	t.Helper()
	var rows []ciAttemptRow
	ciHistoryRead(t, m, func(tx *gorm.DB) error {
		loaded, err := loadCIAttemptsByCommit(tx, id, commit)
		rows = loaded
		return err
	})
	return rows
}

func ciFoldPositions(t *testing.T, h *ciHarness) map[string]string {
	t.Helper()
	_, keys := loadCIHistoryRow(t, h.m.db, h.id)
	return keys
}

func TestCIHistoryFoldRerunFailThenPass(t *testing.T) {
	t.Parallel()

	baseline, since := ciHistoryBaselineTimes()
	h := newCIHistoryHarness(t, baseline, since)
	url := ciRunURL(h.project, 10)

	failRun := ciFoldRun(10, "c1", "CI", 1, "completed", "failure", ciAt(0), ciAt(1), ciAt(5),
		ciFoldJob("unit", "completed", "failure", ciAt(5)))
	first := ciFoldOutcome(10, 1, "c1", ciAt(0), ciAt(1), ciAt(5), "failure", []string{"unit"}, url, true)
	applyCIFoldPlan(t, h, ciFoldPlan{
		Target: "main", Attempts: []ciAttemptOutcome{first},
		SnapshotRuns: []ciRun{failRun}, SnapshotComplete: true, CurrentRuns: []ciRun{failRun},
	})
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFinished, ciAt(5), TargetCIFinishedData{
			Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(5),
		}),
		ciWant(ChangeTargetCIFailed, ciAt(5), TargetCIFailedData{
			Commit: "c1", Failed: []string{"unit"}, URL: url,
		}),
	})
	facts := h.facts()
	if facts.CI == nil || facts.CI.Commit != "c1" || facts.CI.Attempt != 1 ||
		!facts.CI.StartedAt.Equal(ciAt(1)) || !facts.CI.FinishedAt.Equal(ciAt(5)) ||
		!slices.Equal(facts.CI.Failed, []string{"unit"}) || facts.CI.URL != url {
		t.Errorf("after first failure Facts.CI = %+v", facts.CI)
	}
	if facts.CIFailure == nil || facts.CIFailure.Commit != "c1" || !facts.CIFailingSince.Equal(ciAt(5)) {
		t.Errorf("after first failure CIFailure = %+v since %v", facts.CIFailure, facts.CIFailingSince)
	}

	passRun := ciFoldRun(10, "c1", "CI", 2, "completed", "success", ciAt(0), ciAt(7), ciAt(10))
	second := ciFoldOutcome(10, 2, "c1", ciAt(0), ciAt(7), ciAt(10), "success", nil, url, true)
	plan := ciFoldPlan{
		Target: "main", Attempts: []ciAttemptOutcome{second},
		SnapshotRuns: []ciRun{passRun}, SnapshotComplete: true, CurrentRuns: []ciRun{passRun},
	}
	applyCIFoldPlan(t, h, plan)
	want := []ciWantChange{
		ciWant(ChangeTargetCIFinished, ciAt(5), TargetCIFinishedData{
			Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(5),
		}),
		ciWant(ChangeTargetCIFailed, ciAt(5), TargetCIFailedData{
			Commit: "c1", Failed: []string{"unit"}, URL: url,
		}),
		ciWant(ChangeTargetCIFinished, ciAt(10), TargetCIFinishedData{
			Commit: "c1", Attempt: 2, StartedAt: ciAt(7), FinishedAt: ciAt(10),
		}),
		ciWant(ChangeTargetCIRecovered, ciAt(10), TargetCIRecoveredData{Commit: "c1"}),
	}
	ciAssertChanges(t, h.m, want)
	facts = h.facts()
	if facts.CI == nil || facts.CI.Attempt != 2 || !facts.CI.FinishedAt.Equal(ciAt(10)) || len(facts.CI.Failed) != 0 {
		t.Errorf("after recovery Facts.CI = %+v", facts.CI)
	}
	if facts.CIFailure != nil || !facts.CIFailingSince.IsZero() {
		t.Errorf("after recovery failure = %+v since %v", facts.CIFailure, facts.CIFailingSince)
	}
	rounds := ciStoredRounds(t, h.m, h.id)
	if len(rounds) != 1 || rounds[0].Attempt != 2 || rounds[0].Announced != 2 || rounds[0].Result != "passed" {
		t.Errorf("stored rounds = %+v, want attempt 2 passed announced 2", rounds)
	}
	if attempts := ciFoldStoredAttempts(t, h.m, h.id, "c1"); len(attempts) != 2 {
		t.Errorf("stored attempts = %+v, want two", attempts)
	}

	// Re-applying the same result is idempotent: no duplicate changes or rows.
	applyCIFoldPlan(t, h, plan)
	ciAssertChanges(t, h.m, want)
	if attempts := ciFoldStoredAttempts(t, h.m, h.id, "c1"); len(attempts) != 2 {
		t.Errorf("stored attempts after retry = %+v, want two", attempts)
	}
}

func TestCIHistoryFoldBacklogOrder(t *testing.T) {
	t.Parallel()

	baseline, since := ciHistoryBaselineTimes()
	h := newCIHistoryHarness(t, baseline, since)

	r1 := ciFoldRun(10, "c1", "CI", 1, "completed", "failure", ciAt(0), ciAt(1), ciAt(10),
		ciFoldJob("unit", "completed", "failure", ciAt(10)))
	r2 := ciFoldRun(20, "c2", "CI", 1, "completed", "success", ciAt(2), ciAt(15), ciAt(20))
	r3 := ciFoldRun(30, "c3", "CI", 1, "completed", "failure", ciAt(4), ciAt(25), ciAt(30),
		ciFoldJob("deploy", "completed", "failure", ciAt(30)))
	outcomes := []ciAttemptOutcome{
		ciFoldOutcome(30, 1, "c3", ciAt(4), ciAt(25), ciAt(30), "failure", []string{"deploy"}, r3.URL, true),
		ciFoldOutcome(10, 1, "c1", ciAt(0), ciAt(1), ciAt(10), "failure", []string{"unit"}, r1.URL, true),
		ciFoldOutcome(20, 1, "c2", ciAt(2), ciAt(15), ciAt(20), "success", nil, r2.URL, true),
	}
	applyCIFoldPlan(t, h, ciFoldPlan{
		Target: "main", Attempts: outcomes,
		SnapshotRuns: []ciRun{r1, r2, r3}, SnapshotComplete: true, CurrentRuns: []ciRun{r1, r2, r3},
	})
	want := []ciWantChange{
		ciWant(ChangeTargetCIFinished, ciAt(10), TargetCIFinishedData{
			Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(10),
		}),
		ciWant(ChangeTargetCIFailed, ciAt(10), TargetCIFailedData{
			Commit: "c1", Failed: []string{"unit"}, URL: r1.URL,
		}),
		ciWant(ChangeTargetCIFinished, ciAt(20), TargetCIFinishedData{
			Commit: "c2", Attempt: 1, StartedAt: ciAt(15), FinishedAt: ciAt(20),
		}),
		ciWant(ChangeTargetCIRecovered, ciAt(20), TargetCIRecoveredData{Commit: "c2"}),
		ciWant(ChangeTargetCIFinished, ciAt(30), TargetCIFinishedData{
			Commit: "c3", Attempt: 1, StartedAt: ciAt(25), FinishedAt: ciAt(30),
		}),
		ciWant(ChangeTargetCIFailed, ciAt(30), TargetCIFailedData{
			Commit: "c3", Failed: []string{"deploy"}, URL: r3.URL,
		}),
	}
	ciAssertChanges(t, h.m, want)
	facts := h.facts()
	if facts.CI == nil || facts.CI.Commit != "c3" || facts.CIFailure == nil ||
		facts.CIFailure.Commit != "c3" || !facts.CIFailingSince.Equal(ciAt(30)) {
		t.Errorf("after ordered backlog CI = %+v failure = %+v since %v", facts.CI, facts.CIFailure, facts.CIFailingSince)
	}
}

func TestCIHistoryFoldRefailAfterRecoveryAndNoDuplicateDuringFailure(t *testing.T) {
	t.Parallel()

	baseline, since := ciHistoryBaselineTimes()
	h := newCIHistoryHarness(t, baseline, since)
	url := ciRunURL(h.project, 10)

	applyAttempt := func(attempt int, started, finished time.Time, conclusion string, failedJobs []string, jobs ...ciJob) {
		t.Helper()
		run := ciFoldRun(10, "c1", "CI", attempt, "completed", conclusion, ciAt(0), started, finished, jobs...)
		outcome := ciFoldOutcome(10, attempt, "c1", ciAt(0), started, finished, conclusion, failedJobs, url, true)
		applyCIFoldPlan(t, h, ciFoldPlan{
			Target: "main", Attempts: []ciAttemptOutcome{outcome},
			SnapshotRuns: []ciRun{run}, SnapshotComplete: true, CurrentRuns: []ciRun{run},
		})
	}

	applyAttempt(1, ciAt(1), ciAt(5), "failure", []string{"unit"}, ciFoldJob("unit", "completed", "failure", ciAt(5)))
	applyAttempt(2, ciAt(7), ciAt(10), "success", nil, ciFoldJob("unit", "completed", "success", ciAt(10)))
	applyAttempt(3, ciAt(12), ciAt(15), "failure", []string{"lint"}, ciFoldJob("lint", "completed", "failure", ciAt(15)))
	facts := h.facts()
	if facts.CIFailure == nil || facts.CIFailure.Commit != "c1" || !facts.CIFailingSince.Equal(ciAt(15)) {
		t.Errorf("refail failure = %+v since %v, want new start %v", facts.CIFailure, facts.CIFailingSince, ciAt(15))
	}
	applyAttempt(4, ciAt(17), ciAt(20), "failure", []string{"deploy"}, ciFoldJob("deploy", "completed", "failure", ciAt(20)))
	facts = h.facts()
	if facts.CIFailure == nil || facts.CIFailure.Commit != "c1" || !facts.CIFailingSince.Equal(ciAt(15)) {
		t.Errorf("repeat failure = %+v since %v, want start unchanged %v", facts.CIFailure, facts.CIFailingSince, ciAt(15))
	}
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFinished, ciAt(5), TargetCIFinishedData{
			Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(5),
		}),
		ciWant(ChangeTargetCIFailed, ciAt(5), TargetCIFailedData{
			Commit: "c1", Failed: []string{"unit"}, URL: url,
		}),
		ciWant(ChangeTargetCIFinished, ciAt(10), TargetCIFinishedData{
			Commit: "c1", Attempt: 2, StartedAt: ciAt(7), FinishedAt: ciAt(10),
		}),
		ciWant(ChangeTargetCIRecovered, ciAt(10), TargetCIRecoveredData{Commit: "c1"}),
		ciWant(ChangeTargetCIFinished, ciAt(15), TargetCIFinishedData{
			Commit: "c1", Attempt: 3, StartedAt: ciAt(12), FinishedAt: ciAt(15),
		}),
		ciWant(ChangeTargetCIFailed, ciAt(15), TargetCIFailedData{
			Commit: "c1", Failed: []string{"lint"}, URL: url,
		}),
		ciWant(ChangeTargetCIFinished, ciAt(20), TargetCIFinishedData{
			Commit: "c1", Attempt: 4, StartedAt: ciAt(17), FinishedAt: ciAt(20),
		}),
	})
}

func TestCIHistoryFoldWaitingApproval(t *testing.T) {
	t.Parallel()

	t.Run("waiting effective end then late failure", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		h := newCIHistoryHarness(t, baseline, since)
		url := ciRunURL(h.project, 20)
		run := ciFakeRun(20, "deploy", "main", "c1", "waiting", "", 1,
			ciAt(0), ciAt(1), ciAt(2), url,
			ciFakeJob("build", "completed", "success", ciAt(4)),
			ciFakeJob("approve", "waiting", "", time.Time{}))
		h.setRun(run)

		in := ciHistoryRoundInput(t, h.m, h.id)
		in.startedAt = h.clock.Now()
		budget := newCIFetchBudget(h.m)
		pending := []ciRun{ciFoldRun(20, "c1", "deploy", 1, "waiting", "", ciAt(0), ciAt(1), ciAt(2))}
		step5, err := h.m.fetchCIHistoryStep5(t.Context(), in, inspectCIBaseline(in.Positions), budget, pending, nil)
		if err != nil {
			t.Fatalf("step 5 waiting: %v", err)
		}
		if len(step5.Attempts) != 1 || !step5.Attempts[0].Result ||
			step5.Attempts[0].Attempt.Conclusion != "success" ||
			!step5.Attempts[0].Attempt.FinishedAt.Equal(ciAt(4)) ||
			step5.Requests != 1 {
			t.Fatalf("step 5 waiting = %+v requests %d", step5, step5.Requests)
		}
		applyCIFoldPlan(t, h, ciFoldPlan{
			Target: "main", Attempts: step5.Attempts,
			SnapshotRuns: step5.Runs, SnapshotComplete: true, CurrentRuns: step5.Runs,
		})
		ciAssertChanges(t, h.m, []ciWantChange{
			ciWant(ChangeTargetCIFinished, ciAt(4), TargetCIFinishedData{
				Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(4),
			}),
		})
		facts := h.facts()
		if facts.CI == nil || !facts.CI.FinishedAt.Equal(ciAt(4)) || facts.CI.Attempt != 1 || facts.CIFailure != nil {
			t.Errorf("after waiting effective end CI = %+v failure = %+v", facts.CI, facts.CIFailure)
		}

		// The deployment fails after the round was treated as ended: the same
		// attempt is processed as a result again without another finished change.
		seedCITracked(t, h.m, h.id, ciTrackedRow{Run: 20, Commit: "c1", CreatedAt: ciAt(0)})
		completed := ciFakeRun(20, "deploy", "main", "c1", "completed", "failure", 1,
			ciAt(0), ciAt(1), ciAt(6), url,
			ciFakeJob("build", "completed", "success", ciAt(4)),
			ciFakeJob("approve", "completed", "failure", ciAt(6)))
		h.setRun(completed)
		in = ciHistoryRoundInput(t, h.m, h.id)
		in.startedAt = h.clock.Now()
		budget = newCIFetchBudget(h.m)
		step5, err = h.m.fetchCIHistoryStep5(t.Context(), in, inspectCIBaseline(in.Positions), budget, nil,
			[]ciTrackedRow{{Run: 20, Commit: "c1", CreatedAt: ciAt(0)}})
		if err != nil {
			t.Fatalf("step 5 late failure: %v", err)
		}
		if len(step5.Attempts) != 1 || !step5.Attempts[0].Result ||
			step5.Attempts[0].Attempt.Conclusion != "failure" ||
			!slices.Equal(step5.Attempts[0].Attempt.FailedJobs, []string{"approve"}) ||
			!slices.Equal(step5.Removed, []int64{20}) {
			t.Fatalf("step 5 late failure = %+v", step5)
		}
		currentRun := ciFoldRun(20, "c1", "deploy", 1, "completed", "failure", ciAt(0), ciAt(1), ciAt(6),
			ciFoldJob("build", "completed", "success", ciAt(4)),
			ciFoldJob("approve", "completed", "failure", ciAt(6)))
		applyCIFoldPlan(t, h, ciFoldPlan{
			Target: "main", Attempts: step5.Attempts,
			SnapshotRuns: []ciRun{currentRun}, SnapshotComplete: true, CurrentRuns: []ciRun{currentRun},
		})
		ciAssertChanges(t, h.m, []ciWantChange{
			ciWant(ChangeTargetCIFinished, ciAt(4), TargetCIFinishedData{
				Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(4),
			}),
			ciWant(ChangeTargetCIFailed, ciAt(6), TargetCIFailedData{
				Commit: "c1", Failed: []string{"approve"}, URL: url,
			}),
		})
		facts = h.facts()
		if facts.CI == nil || facts.CI.Attempt != 1 || !facts.CI.FinishedAt.Equal(ciAt(4)) ||
			!slices.Equal(facts.CI.Failed, []string{"approve"}) {
			t.Errorf("after late failure CI = %+v, want stored finish 4 with approve failed", facts.CI)
		}
		if facts.CIFailure == nil || !facts.CIFailingSince.Equal(ciAt(6)) ||
			!slices.Equal(facts.CIFailure.Failed, []string{"approve"}) {
			t.Errorf("after late failure failure = %+v since %v", facts.CIFailure, facts.CIFailingSince)
		}
	})

	t.Run("approved waiting run still in progress keeps finished round", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		h := newCIHistoryHarness(t, baseline, since)
		url := ciRunURL(h.project, 20)
		waitingRun := ciFoldRun(20, "c1", "deploy", 1, "waiting", "", ciAt(0), ciAt(1), ciAt(2), ciFoldJob("approve", "waiting", "", time.Time{}))
		waitingRun.URL = url
		applyCIFoldPlan(t, h, ciFoldPlan{
			Target: "main",
			Attempts: []ciAttemptOutcome{
				ciFoldOutcome(20, 1, "c1", ciAt(0), ciAt(1), ciAt(4), "success", nil, url, true),
			},
			SnapshotRuns: []ciRun{waitingRun}, SnapshotComplete: true, CurrentRuns: []ciRun{waitingRun},
		})
		want := []ciWantChange{
			ciWant(ChangeTargetCIFinished, ciAt(4), TargetCIFinishedData{
				Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(4),
			}),
		}
		ciAssertChanges(t, h.m, want)
		inProgress := ciFoldRun(20, "c1", "deploy", 1, "in_progress", "", ciAt(0), ciAt(1), ciAt(5))
		inProgress.URL = url
		applyCIFoldPlan(t, h, ciFoldPlan{
			Target: "main", SnapshotRuns: []ciRun{inProgress}, SnapshotComplete: true, CurrentRuns: []ciRun{inProgress},
		})
		ciAssertChanges(t, h.m, want)
		facts := h.facts()
		if facts.CI == nil || facts.CI.Attempt != 1 || !facts.CI.StartedAt.Equal(ciAt(1)) ||
			!facts.CI.FinishedAt.Equal(ciAt(4)) || facts.CIFailure != nil {
			t.Errorf("after approval CI = %+v failure = %+v", facts.CI, facts.CIFailure)
		}
	})

	t.Run("waiting without remaining jobs attempt one and two", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		h := newCIHistoryHarness(t, baseline, since)
		h.setRun(ciFakeRun(30, "deploy", "main", "c1", "waiting", "", 1,
			ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 30),
			ciFakeJob("approve", "waiting", "", time.Time{})))
		h.setRun(ciFakeRun(31, "deploy", "main", "c2", "waiting", "", 2,
			ciAt(0), ciAt(1), ciAt(5), ciRunURL(h.project, 31),
			ciFakeJob("approve", "waiting", "", time.Time{})))
		in := ciHistoryRoundInput(t, h.m, h.id)
		in.startedAt = h.clock.Now()
		budget := newCIFetchBudget(h.m)
		pending := []ciRun{
			ciFoldRun(30, "c1", "deploy", 1, "waiting", "", ciAt(0), ciAt(1), ciAt(2)),
			ciFoldRun(31, "c2", "deploy", 2, "waiting", "", ciAt(0), ciAt(1), ciAt(5)),
		}
		step5, err := h.m.fetchCIHistoryStep5(t.Context(), in, inspectCIBaseline(in.Positions), budget, pending, nil)
		if err != nil {
			t.Fatalf("step 5 waiting no jobs: %v", err)
		}
		if len(step5.Attempts) != 1 {
			t.Fatalf("step 5 attempts = %+v, want only attempt 2", step5.Attempts)
		}
		outcome := step5.Attempts[0]
		if outcome.Attempt.Run != 31 || outcome.Attempt.Attempt != 2 || outcome.Attempt.Conclusion != "" ||
			!outcome.Attempt.FinishedAt.Equal(ciAt(5)) || !outcome.Result {
			t.Errorf("attempt 2 no jobs outcome = %+v", outcome)
		}
		if step5.Requests != 2 {
			t.Errorf("step 5 requests = %d, want 2 job pages", step5.Requests)
		}
		applyCIFoldPlan(t, h, ciFoldPlan{
			Target: "main", Attempts: step5.Attempts,
			SnapshotRuns: step5.Runs, SnapshotComplete: true, CurrentRuns: step5.Runs,
		})
		ciAssertChanges(t, h.m, nil)
		facts := h.facts()
		if facts.CI == nil || facts.CI.Commit != "c2" || facts.CI.Attempt != 2 ||
			!facts.CI.FinishedAt.Equal(ciAt(5)) || len(facts.CI.Failed) != 0 {
			t.Errorf("Facts.CI after attempt 2 no jobs = %+v", facts.CI)
		}
	})
}

func TestCIHistoryFoldStep5Budget(t *testing.T) {
	t.Parallel()

	t.Run("twenty request limit and last run overflow", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		h := newCIHistoryHarness(t, baseline, since)
		pending := make([]ciRun, 0, 25)
		for i := 1; i <= 25; i++ {
			id := int64(i)
			created := ciAt(10 + i)
			run := ciFoldRun(id, fmt.Sprintf("c%d", i), "CI", 1, "completed", "failure",
				created, created.Add(time.Second), created.Add(2*time.Second),
				ciFoldJob("unit", "completed", "failure", created.Add(2*time.Second)))
			run.URL = ciRunURL(h.project, id)
			h.setRun(ciFakeRun(id, "CI", "main", run.Commit, "completed", "failure", 1,
				run.CreatedAt, run.StartedAt, run.UpdatedAt, run.URL,
				ciFakeJob("unit", "completed", "failure", run.UpdatedAt)))
			pending = append(pending, run)
		}
		in := ciHistoryRoundInput(t, h.m, h.id)
		in.startedAt = h.clock.Now()
		budget := newCIFetchBudget(h.m)
		result, err := h.m.fetchCIHistoryStep5(t.Context(), in, inspectCIBaseline(in.Positions), budget, pending, nil)
		if err != nil {
			t.Fatalf("step 5: %v", err)
		}
		if result.Requests != 20 || budget.step5Requests != 20 {
			t.Errorf("requests = %d budget = %d, want 20", result.Requests, budget.step5Requests)
		}
		if len(result.Consumed) != 20 || len(result.Attempts) != 20 {
			t.Errorf("consumed = %d attempts = %d, want 20 each", len(result.Consumed), len(result.Attempts))
		}
		for _, run := range pending[20:] {
			if _, ok := result.Consumed[run.ID]; ok {
				t.Errorf("run %d after twenty requests was consumed", run.ID)
			}
		}
		if len(h.gh.Requests()) != 20 {
			t.Errorf("github requests = %d, want 20", len(h.gh.Requests()))
		}
	})

	t.Run("first run completes past request limit and stops new runs", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		h := newCIHistoryHarness(t, baseline, since)
		base := ciAt(0)
		for attempt := 1; attempt <= 29; attempt++ {
			at := base.Add(time.Duration(attempt) * time.Second)
			h.gh.SetRunAttempt(h.project, 100, attempt,
				ciFakeRun(100, "CI", "main", "cBig", "completed", "success", attempt,
					ciAt(0), at, at.Add(time.Second), ciRunURL(h.project, 100)))
		}
		failedAt := base.Add(31 * time.Second)
		h.setRun(ciFakeRun(100, "CI", "main", "cBig", "completed", "failure", 30,
			ciAt(0), base.Add(30*time.Second), failedAt, ciRunURL(h.project, 100),
			ciFakeJob("unit", "completed", "failure", failedAt)))
		second := ciFoldRun(101, "cOther", "CI", 1, "completed", "failure",
			ciAt(40), ciAt(41), ciAt(42), ciFoldJob("unit", "completed", "failure", ciAt(42)))
		h.setRun(ciFakeRun(101, "CI", "main", "cOther", "completed", "failure", 1,
			ciAt(40), ciAt(41), ciAt(42), second.URL, ciFakeJob("unit", "completed", "failure", ciAt(42))))

		pending := []ciRun{
			ciFoldRun(100, "cBig", "CI", 30, "completed", "failure", ciAt(0), base.Add(30*time.Second), failedAt),
			second,
		}
		in := ciHistoryRoundInput(t, h.m, h.id)
		in.startedAt = h.clock.Now()
		budget := newCIFetchBudget(h.m)
		result, err := h.m.fetchCIHistoryStep5(t.Context(), in, inspectCIBaseline(in.Positions), budget, pending, nil)
		if err != nil {
			t.Fatalf("step 5: %v", err)
		}
		if result.Requests <= 20 {
			t.Errorf("first run requests = %d, want more than 20", result.Requests)
		}
		if _, ok := result.Consumed[100]; !ok {
			t.Error("first run 100 was not fully consumed")
		}
		if _, ok := result.Consumed[101]; ok {
			t.Error("run 101 was started after the request limit")
		}
		if len(result.Attempts) != 30 {
			t.Errorf("attempts = %d, want 30", len(result.Attempts))
		}
	})

	t.Run("first run exception when step 5 starts past sixty seconds", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		h := newCIHistoryHarness(t, baseline, since)
		pending := make([]ciRun, 0, 2)
		for i := 1; i <= 2; i++ {
			id := int64(i)
			created := ciAt(10 * i)
			run := ciFoldRun(id, fmt.Sprintf("c%d", i), "CI", 1, "completed", "failure",
				created, created.Add(time.Second), created.Add(2*time.Second),
				ciFoldJob("unit", "completed", "failure", created.Add(2*time.Second)))
			h.setRun(ciFakeRun(id, "CI", "main", run.Commit, "completed", "failure", 1,
				run.CreatedAt, run.StartedAt, run.UpdatedAt, run.URL,
				ciFakeJob("unit", "completed", "failure", run.UpdatedAt)))
			pending = append(pending, run)
		}
		in := ciHistoryRoundInput(t, h.m, h.id)
		in.startedAt = h.clock.Now()
		budget := newCIFetchBudget(h.m)
		budget.startedAt = budget.startedAt.Add(-61 * time.Second)
		result, err := h.m.fetchCIHistoryStep5(t.Context(), in, inspectCIBaseline(in.Positions), budget, pending, nil)
		if err != nil {
			t.Fatalf("step 5: %v", err)
		}
		if result.Requests != 1 || len(result.Consumed) != 1 {
			t.Errorf("requests = %d consumed = %d, want 1 1", result.Requests, len(result.Consumed))
		}
		if _, ok := result.Consumed[1]; !ok {
			t.Error("first run was not consumed past sixty seconds")
		}
		if _, ok := result.Consumed[2]; ok {
			t.Error("second run was started past sixty seconds")
		}
	})

	t.Run("job pagination counts per page and no-request runs use no quota", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		h := newCIHistoryHarness(t, baseline, since)
		jobs := make([]fakegithub.Job, 0, 101)
		for i := 1; i <= 100; i++ {
			jobs = append(jobs, ciFakeJob(fmt.Sprintf("job-%03d", i), "completed", "success", ciAt(5)))
		}
		jobs = append(jobs, ciFakeJob("job-101", "completed", "failure", ciAt(5)))
		h.setRun(ciFakeRun(200, "CI", "main", "cPages", "completed", "failure", 1,
			ciAt(0), ciAt(1), ciAt(5), ciRunURL(h.project, 200), jobs...))
		pageRun := ciFoldRun(200, "cPages", "CI", 1, "completed", "failure", ciAt(0), ciAt(1), ciAt(5))
		pageRun.URL = ciRunURL(h.project, 200)

		h.setRun(ciFakeRun(201, "CI", "main", "cQuick", "completed", "success", 1,
			ciAt(2), ciAt(3), ciAt(4), ciRunURL(h.project, 201)))
		quickRun := ciFoldRun(201, "cQuick", "CI", 1, "completed", "success", ciAt(2), ciAt(3), ciAt(4))
		quickRun.URL = ciRunURL(h.project, 201)

		in := ciHistoryRoundInput(t, h.m, h.id)
		in.startedAt = h.clock.Now()
		budget := newCIFetchBudget(h.m)
		result, err := h.m.fetchCIHistoryStep5(t.Context(), in, inspectCIBaseline(in.Positions), budget, []ciRun{pageRun, quickRun}, nil)
		if err != nil {
			t.Fatalf("step 5: %v", err)
		}
		if result.Requests != 2 || budget.jobs != 2 || budget.attempt != 0 {
			t.Errorf("budget = requests %d attempt %d jobs %d, want 2 0 2", result.Requests, budget.attempt, budget.jobs)
		}
		if len(result.Attempts) != 2 || !slices.Equal(result.Attempts[0].Attempt.FailedJobs, []string{"job-101"}) {
			t.Errorf("attempts = %+v, want paginated failed jobs and quick run", result.Attempts)
		}
		if len(result.Consumed) != 2 {
			t.Errorf("consumed = %d, want both runs", len(result.Consumed))
		}
	})

	t.Run("baseline before current attempt skips middle attempt reads", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		h := newCIHistoryHarness(t, baseline, since)
		oldCreated := since.Add(-48 * time.Hour)
		for attempt := 1; attempt <= 2; attempt++ {
			h.gh.SetRunAttempt(h.project, 300, attempt,
				ciFakeRun(300, "CI", "main", "cOld", "completed", "success", attempt,
					oldCreated, oldCreated.Add(time.Minute), oldCreated.Add(2*time.Minute), ciRunURL(h.project, 300)))
		}
		h.setRun(ciFakeRun(300, "CI", "main", "cOld", "completed", "success", 3,
			oldCreated, oldCreated.Add(time.Minute), ciAt(10), ciRunURL(h.project, 300)))
		run := ciFoldRun(300, "cOld", "CI", 3, "completed", "success", oldCreated, oldCreated.Add(time.Minute), ciAt(10))
		run.URL = ciRunURL(h.project, 300)
		in := ciHistoryRoundInput(t, h.m, h.id)
		in.startedAt = h.clock.Now()
		budget := newCIFetchBudget(h.m)
		result, err := h.m.fetchCIHistoryStep5(t.Context(), in, inspectCIBaseline(in.Positions), budget, []ciRun{run}, nil)
		if err != nil {
			t.Fatalf("step 5: %v", err)
		}
		if result.Requests != 0 || len(h.gh.Requests()) != 0 {
			t.Errorf("requests = %d recorded %d, want none", result.Requests, len(h.gh.Requests()))
		}
		if len(result.Attempts) != 1 || result.Attempts[0].Attempt.Attempt != 3 {
			t.Errorf("attempts = %+v, want only attempt 3", result.Attempts)
		}
	})
}

func TestCIHistoryProjection(t *testing.T) {
	t.Parallel()

	t.Run("merges finished rows and deletes unfinished rows out of page", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		h := newCIHistoryHarness(t, baseline, since)
		url := ciRunURL(h.project, 1)
		oldRounds := []ciRound{
			{
				CIRound:   CIRound{Commit: "c-old", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(3), URL: url},
				CreatedAt: ciAt(0), Run: 1, Announced: 1, Result: "passed",
			},
			{
				CIRound:   CIRound{Commit: "c-gone", Attempt: 1, StartedAt: ciAt(1), URL: url},
				CreatedAt: ciAt(1), Run: 2, Result: "",
			},
			{
				CIRound:   CIRound{Commit: "c-carried", Attempt: 1, StartedAt: ciAt(1), URL: url},
				CreatedAt: ciAt(2), Run: 3, Result: "",
			},
			{
				CIRound:   CIRound{Commit: "c-read", Attempt: 1, StartedAt: ciAt(1), URL: url},
				CreatedAt: ciAt(2), Run: 4, Result: "",
			},
		}
		snapshotWrite(t, h.m, h.id, func(w *snapshotWriter) error {
			return w.PutCIRounds(oldRounds)
		})
		seedCICarried(t, h.m, h.id, ciCarriedRow{
			Commit: "c-carried", CreatedAt: ciAt(2), Listing: ciCarriedListingDone,
		})
		newRun := ciFoldRun(10, "c-new", "CI", 1, "completed", "success", ciAt(10), ciAt(11), ciAt(12))
		readRun := ciFoldRun(4, "c-read", "CI", 1, "in_progress", "", ciAt(2), ciAt(3), ciAt(4))
		applyCIFoldPlan(t, h, ciFoldPlan{
			Target:           "main",
			SnapshotRuns:     []ciRun{newRun},
			SnapshotComplete: true,
			CurrentRuns:      []ciRun{newRun, readRun},
			DeleteCarried:    []string{"c-carried"},
		})
		rounds := map[string]ciRound{}
		for _, round := range ciStoredRounds(t, h.m, h.id) {
			rounds[round.Commit] = round
		}
		if _, ok := rounds["c-gone"]; ok {
			t.Errorf("stored rounds kept unread unfinished c-gone: %+v", rounds["c-gone"])
		}
		for _, commit := range []string{"c-carried", "c-read"} {
			if _, ok := rounds[commit]; ok {
				t.Errorf("stored rounds kept unread unfinished %s: %+v", commit, rounds[commit])
			}
		}
		for _, commit := range []string{"c-old", "c-new"} {
			if _, ok := rounds[commit]; !ok {
				t.Errorf("stored rounds missing %s: %+v", commit, rounds)
			}
		}
		if rounds["c-old"].Result != "passed" || !rounds["c-old"].FinishedAt.Equal(ciAt(3)) {
			t.Errorf("old finished round = %+v, want preserved passed", rounds["c-old"])
		}
		if rounds["c-new"].Result != "passed" || rounds["c-new"].Run != 10 {
			t.Errorf("new round = %+v, want passed run 10", rounds["c-new"])
		}
		if got := ciCarriedRows(t, h.m, h.id); len(got) != 0 {
			t.Errorf("carried rows = %+v, want deleted c-carried", got)
		}
	})

	t.Run("skipped recent page preserves unfinished rows", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		h := newCIHistoryHarness(t, baseline, since)
		url := ciRunURL(h.project, 1)
		snapshotWrite(t, h.m, h.id, func(w *snapshotWriter) error {
			return w.PutCIRounds([]ciRound{{
				CIRound:   CIRound{Commit: "c-open", Attempt: 1, StartedAt: ciAt(1), URL: url},
				CreatedAt: ciAt(0), Run: 1, Result: "",
			}})
		})
		applyCIFoldPlan(t, h, ciFoldPlan{
			Target:           "main",
			SnapshotSkipped:  true,
			SnapshotComplete: false,
		})
		rounds := ciStoredRounds(t, h.m, h.id)
		if len(rounds) != 1 || rounds[0].Commit != "c-open" {
			t.Errorf("stored rounds = %+v, want c-open preserved when snapshot skipped", rounds)
		}
	})

	t.Run("incomplete recent page drops oldest commit", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		h := newCIHistoryHarness(t, baseline, since)
		runs := make([]ciRun, 0, 100)
		oldRun := ciFoldRun(1, "c-old", "CI", 1, "completed", "success", ciAt(0), ciAt(1), ciAt(2))
		runs = append(runs, oldRun)
		for i := 2; i <= 100; i++ {
			id := int64(i)
			runs = append(runs, ciFoldRun(id, "c-new", "CI", 1, "completed", "success",
				ciAt(1+int(id)%50), ciAt(2), ciAt(3)))
		}
		applyCIFoldPlan(t, h, ciFoldPlan{
			Target: "main", SnapshotRuns: runs, SnapshotComplete: false, CurrentRuns: runs,
		})
		rounds := ciStoredRounds(t, h.m, h.id)
		if len(rounds) != 1 || rounds[0].Commit != "c-new" {
			t.Errorf("stored rounds = %+v, want only c-new", rounds)
		}
	})

	t.Run("announced and same attempt times are preserved", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		h := newCIHistoryHarness(t, baseline, since)
		url := ciRunURL(h.project, 10)
		snapshotWrite(t, h.m, h.id, func(w *snapshotWriter) error {
			return w.PutCIRounds([]ciRound{{
				CIRound:   CIRound{Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(5), URL: url},
				CreatedAt: ciAt(0), Run: 10, Announced: 1, Result: "passed",
			}})
		})
		current := ciFoldRun(10, "c1", "CI", 1, "completed", "success", ciAt(0), ciAt(50), ciAt(99))
		current.URL = url
		applyCIFoldPlan(t, h, ciFoldPlan{
			Target: "main", SnapshotRuns: []ciRun{current}, SnapshotComplete: true, CurrentRuns: []ciRun{current},
		})
		rounds := ciStoredRounds(t, h.m, h.id)
		if len(rounds) != 1 || !rounds[0].StartedAt.Equal(ciAt(1)) || !rounds[0].FinishedAt.Equal(ciAt(5)) ||
			rounds[0].Announced != 1 {
			t.Errorf("stored rounds = %+v, want preserved start 1 finish 5 announced 1", rounds)
		}
		facts := h.facts()
		if facts.CI == nil || !facts.CI.StartedAt.Equal(ciAt(1)) || !facts.CI.FinishedAt.Equal(ciAt(5)) {
			t.Errorf("Facts.CI = %+v, want preserved times", facts.CI)
		}
	})

	t.Run("carried announced backfills and updates snapshot", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		h := newCIHistoryHarness(t, baseline, since)
		seedCICarried(t, h.m, h.id, ciCarriedRow{
			Commit: "cCarried", CreatedAt: ciAt(0), Announced: 2, Listing: ciCarriedListingDone,
		})
		url := ciRunURL(h.project, 50)
		run := ciFoldRun(50, "cCarried", "CI", 2, "completed", "success", ciAt(0), ciAt(7), ciAt(10))
		run.URL = url
		outcome := ciFoldOutcome(50, 2, "cCarried", ciAt(0), ciAt(7), ciAt(10), "success", nil, url, true)
		applyCIFoldPlan(t, h, ciFoldPlan{
			Target: "main", Attempts: []ciAttemptOutcome{outcome},
			SnapshotRuns: []ciRun{run}, SnapshotComplete: true, CurrentRuns: []ciRun{run},
		})
		ciAssertChanges(t, h.m, nil)
		rounds := ciStoredRounds(t, h.m, h.id)
		if len(rounds) != 1 || rounds[0].Commit != "cCarried" || rounds[0].Announced != 2 ||
			rounds[0].Result != "passed" {
			t.Errorf("backfilled rounds = %+v, want cCarried passed announced 2", rounds)
		}

		// A higher result updates the carried row and the snapshot announced value.
		seedCICarried(t, h.m, h.id, ciCarriedRow{
			Commit: "cOther", CreatedAt: ciAt(0), Announced: 0, Listing: ciCarriedListingDone,
		})
		otherURL := ciRunURL(h.project, 51)
		otherRun := ciFoldRun(51, "cOther", "CI", 2, "completed", "success", ciAt(0), ciAt(7), ciAt(10))
		otherRun.URL = otherURL
		otherOutcome := ciFoldOutcome(51, 2, "cOther", ciAt(0), ciAt(7), ciAt(10), "success", nil, otherURL, true)
		applyCIFoldPlan(t, h, ciFoldPlan{
			Target: "main", Attempts: []ciAttemptOutcome{otherOutcome},
			SnapshotRuns: []ciRun{otherRun}, SnapshotComplete: true, CurrentRuns: []ciRun{otherRun},
		})
		ciAssertChanges(t, h.m, []ciWantChange{
			ciWant(ChangeTargetCIFinished, ciAt(10), TargetCIFinishedData{
				Commit: "cOther", Attempt: 2, StartedAt: ciAt(7), FinishedAt: ciAt(10),
			}),
		})
		if got := ciCarriedAnnounced(t, h.m.db, h.id); got["cOther"] != 2 {
			t.Errorf("carried announced = %v, want cOther 2", got)
		}
		if got := ciTargetAnnounced(t, h.m, h.id); got["cOther"] != 2 || got["cCarried"] != 2 {
			t.Errorf("target announced = %v, want cOther 2 and cCarried 2", got)
		}
	})
}

func TestCIHistoryRecheck(t *testing.T) {
	t.Parallel()

	t.Run("failed snapshot is judged once and recheck deleted", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		h := newCIFoldHarness(t, map[string]string{
			ciBaselineKey: timeText(baseline),
			ciSinceKey:    timeText(since),
			ciRecheckKey:  ciRecheckPending,
		})
		url := ciRunURL(h.project, 10)
		run := ciFoldRun(10, "c1", "CI", 1, "completed", "failure", ciAt(0), ciAt(1), ciAt(5),
			ciFoldJob("unit", "completed", "failure", ciAt(5)))
		run.URL = url
		seedCIAttempts(t, h.m, h.id, ciAttemptRow{
			Run: 10, Attempt: 1, Commit: "c1", CreatedAt: ciAt(0), StartedAt: ciAt(1),
			FinishedAt: ciAt(5), Conclusion: "failure", FailedJobs: []string{"unit"}, URL: url,
		})
		plan := ciFoldPlan{
			Target: "main", SnapshotRuns: []ciRun{run}, SnapshotComplete: true, CurrentRuns: []ciRun{run},
		}
		applyCIFoldPlan(t, h, plan)
		want := []ciWantChange{
			ciWant(ChangeTargetCIFailed, ciAt(5), TargetCIFailedData{
				Commit: "c1", Failed: []string{"unit"}, URL: url,
			}),
		}
		ciAssertChanges(t, h.m, want)
		keys := ciFoldPositions(t, h)
		if _, ok := keys[ciRecheckKey]; ok {
			t.Errorf("positions still have %s: %v", ciRecheckKey, keys)
		}
		order, err := decodeCIJudged(keys[ciJudgedPositionKey])
		if err != nil {
			t.Fatalf("decode judged %q: %v", keys[ciJudgedPositionKey], err)
		}
		if order.Commit != "c1" || order.Run != 10 || !order.CreatedAt.Equal(ciAt(0)) {
			t.Errorf("judged order = %+v", order)
		}
		facts := h.facts()
		if facts.CIFailure == nil || facts.CIFailure.Commit != "c1" || !facts.CIFailingSince.Equal(ciAt(5)) {
			t.Errorf("failure = %+v since %v", facts.CIFailure, facts.CIFailingSince)
		}
		applyCIFoldPlan(t, h, plan)
		ciAssertChanges(t, h.m, want)
	})

	t.Run("passing snapshot recovers existing failure not earlier than since", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		h := newCIFoldHarness(t, map[string]string{
			ciBaselineKey: timeText(baseline),
			ciSinceKey:    timeText(since),
			ciRecheckKey:  ciRecheckPending,
		})
		oldURL := ciRunURL(h.project, 10)
		snapshotWrite(t, h.m, h.id, func(w *snapshotWriter) error {
			if err := w.PutCIRounds([]ciRound{{
				CIRound:   CIRound{Commit: "c0", Attempt: 1, StartedAt: ciAt(0), FinishedAt: ciAt(5), Failed: []string{"unit"}, URL: oldURL},
				CreatedAt: ciAt(0), Run: 10, Announced: 1, Result: "failed",
			}}); err != nil {
				return err
			}
			return w.SetCIFailing(&CIRound{
				Commit: "c0", Attempt: 1, StartedAt: ciAt(0), FinishedAt: ciAt(5), Failed: []string{"unit"}, URL: oldURL,
			}, ciAt(30))
		})
		passURL := ciRunURL(h.project, 20)
		passRun := ciFoldRun(20, "c1", "CI", 1, "completed", "success", ciAt(10), ciAt(18), ciAt(20))
		passRun.URL = passURL
		seedCIAttempts(t, h.m, h.id, ciAttemptRow{
			Run: 20, Attempt: 1, Commit: "c1", CreatedAt: ciAt(10), StartedAt: ciAt(18),
			FinishedAt: ciAt(20), Conclusion: "success", URL: passURL,
		})
		applyCIFoldPlan(t, h, ciFoldPlan{
			Target: "main", SnapshotRuns: []ciRun{passRun}, SnapshotComplete: true, CurrentRuns: []ciRun{passRun},
		})
		ciAssertChanges(t, h.m, []ciWantChange{
			ciWant(ChangeTargetCIRecovered, ciAt(30), TargetCIRecoveredData{Commit: "c1"}),
		})
		facts := h.facts()
		if facts.CIFailure != nil || !facts.CIFailingSince.IsZero() {
			t.Errorf("failure = %+v since %v, want cleared", facts.CIFailure, facts.CIFailingSince)
		}
		if _, ok := ciFoldPositions(t, h)[ciRecheckKey]; ok {
			t.Errorf("recheck was not deleted")
		}
	})

	t.Run("no concluded snapshot writes dash and deletes recheck", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		h := newCIFoldHarness(t, map[string]string{
			ciBaselineKey: timeText(baseline),
			ciSinceKey:    timeText(since),
			ciRecheckKey:  ciRecheckPending,
		})
		applyCIFoldPlan(t, h, ciFoldPlan{Target: "main", SnapshotComplete: true})
		ciAssertChanges(t, h.m, nil)
		keys := ciFoldPositions(t, h)
		if keys[ciJudgedPositionKey] != ciNoJudgedRoundValue {
			t.Errorf("judged = %q, want %q", keys[ciJudgedPositionKey], ciNoJudgedRoundValue)
		}
		if _, ok := keys[ciRecheckKey]; ok {
			t.Errorf("recheck was not deleted: %v", keys)
		}
	})

	t.Run("candidate older than judged is not judged", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		judgedText, err := encodeCIJudged(ciRound{
			CIRound: CIRound{Commit: "c2"}, CreatedAt: ciAt(5), Run: 20,
		})
		if err != nil {
			t.Fatalf("encode judged: %v", err)
		}
		h := newCIFoldHarness(t, map[string]string{
			ciBaselineKey:       timeText(baseline),
			ciSinceKey:          timeText(since),
			ciRecheckKey:        ciRecheckPending,
			ciJudgedPositionKey: judgedText,
		})
		run := ciFoldRun(10, "c1", "CI", 1, "completed", "failure", ciAt(0), ciAt(1), ciAt(5),
			ciFoldJob("unit", "completed", "failure", ciAt(5)))
		applyCIFoldPlan(t, h, ciFoldPlan{
			Target: "main", SnapshotRuns: []ciRun{run}, SnapshotComplete: true, CurrentRuns: []ciRun{run},
		})
		ciAssertChanges(t, h.m, nil)
		keys := ciFoldPositions(t, h)
		if keys[ciJudgedPositionKey] != judgedText {
			t.Errorf("judged = %q, want unchanged %q", keys[ciJudgedPositionKey], judgedText)
		}
		if _, ok := keys[ciRecheckKey]; ok {
			t.Errorf("recheck was not deleted")
		}
	})
}

func TestCIHistoryJudged(t *testing.T) {
	t.Parallel()

	t.Run("older passing round finishes but does not recover", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		judgedText, err := encodeCIJudged(ciRound{
			CIRound: CIRound{Commit: "c2"}, CreatedAt: ciAt(5), Run: 20,
		})
		if err != nil {
			t.Fatalf("encode judged: %v", err)
		}
		h := newCIFoldHarness(t, map[string]string{
			ciBaselineKey:       timeText(baseline),
			ciSinceKey:          timeText(since),
			ciJudgedPositionKey: judgedText,
		})
		failingURL := ciRunURL(h.project, 20)
		snapshotWrite(t, h.m, h.id, func(w *snapshotWriter) error {
			return w.SetCIFailing(&CIRound{
				Commit: "c2", Attempt: 1, StartedAt: ciAt(6), FinishedAt: ciAt(8),
				Failed: []string{"deploy"}, URL: failingURL,
			}, ciAt(8))
		})
		oldURL := ciRunURL(h.project, 10)
		oldRun := ciFoldRun(10, "c1", "CI", 1, "completed", "success", ciAt(0), ciAt(1), ciAt(10))
		oldRun.URL = oldURL
		outcome := ciFoldOutcome(10, 1, "c1", ciAt(0), ciAt(1), ciAt(10), "success", nil, oldURL, true)
		applyCIFoldPlan(t, h, ciFoldPlan{
			Target: "main", Attempts: []ciAttemptOutcome{outcome},
			SnapshotRuns: []ciRun{oldRun}, SnapshotComplete: true, CurrentRuns: []ciRun{oldRun},
		})
		ciAssertChanges(t, h.m, []ciWantChange{
			ciWant(ChangeTargetCIFinished, ciAt(10), TargetCIFinishedData{
				Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(10),
			}),
		})
		facts := h.facts()
		if facts.CIFailure == nil || facts.CIFailure.Commit != "c2" || !facts.CIFailingSince.Equal(ciAt(8)) {
			t.Errorf("failure = %+v since %v, want c2 unchanged", facts.CIFailure, facts.CIFailingSince)
		}
		if got := ciFoldPositions(t, h)[ciJudgedPositionKey]; got != judgedText {
			t.Errorf("judged = %q, want unchanged %q", got, judgedText)
		}
	})

	t.Run("older failing round does not report failure", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		judgedText, err := encodeCIJudged(ciRound{
			CIRound: CIRound{Commit: "c2"}, CreatedAt: ciAt(5), Run: 20,
		})
		if err != nil {
			t.Fatalf("encode judged: %v", err)
		}
		h := newCIFoldHarness(t, map[string]string{
			ciBaselineKey:       timeText(baseline),
			ciSinceKey:          timeText(since),
			ciJudgedPositionKey: judgedText,
		})
		oldRun := ciFoldRun(10, "c1", "CI", 1, "completed", "failure", ciAt(0), ciAt(1), ciAt(10),
			ciFoldJob("unit", "completed", "failure", ciAt(10)))
		outcome := ciFoldOutcome(10, 1, "c1", ciAt(0), ciAt(1), ciAt(10), "failure", []string{"unit"}, oldRun.URL, true)
		applyCIFoldPlan(t, h, ciFoldPlan{
			Target: "main", Attempts: []ciAttemptOutcome{outcome},
			SnapshotRuns: []ciRun{oldRun}, SnapshotComplete: true, CurrentRuns: []ciRun{oldRun},
		})
		ciAssertChanges(t, h.m, []ciWantChange{
			ciWant(ChangeTargetCIFinished, ciAt(10), TargetCIFinishedData{
				Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(10),
			}),
		})
		facts := h.facts()
		if facts.CIFailure != nil || !facts.CIFailingSince.IsZero() {
			t.Errorf("failure = %+v since %v, want none", facts.CIFailure, facts.CIFailingSince)
		}
	})

	t.Run("judged is saved in round order", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		h := newCIHistoryHarness(t, baseline, since)
		run := ciFoldRun(30, "c1", "CI", 1, "completed", "success", ciAt(2), ciAt(3), ciAt(4))
		run.URL = ciRunURL(h.project, 30)
		outcome := ciFoldOutcome(30, 1, "c1", ciAt(2), ciAt(3), ciAt(4), "success", nil, run.URL, true)
		applyCIFoldPlan(t, h, ciFoldPlan{
			Target: "main", Attempts: []ciAttemptOutcome{outcome},
			SnapshotRuns: []ciRun{run}, SnapshotComplete: true, CurrentRuns: []ciRun{run},
		})
		keys := ciFoldPositions(t, h)
		encoded := keys[ciJudgedPositionKey]
		if encoded == "" || encoded == ciNoJudgedRoundValue {
			t.Fatalf("judged = %q, want encoded round", encoded)
		}
		order, err := decodeCIJudged(encoded)
		if err != nil {
			t.Fatalf("decode judged %q: %v", encoded, err)
		}
		if order.Commit != "c1" || order.Run != 30 || !order.CreatedAt.Equal(ciAt(2)) {
			t.Errorf("judged order = %+v", order)
		}
	})
}

func TestCIHistoryFoldStep4Integration(t *testing.T) {
	t.Parallel()

	baseline := ciAt(-1000)
	h := newCIFoldHarness(t, map[string]string{
		ciBaselineKey: timeText(baseline),
		ciSinceKey:    timeText(baseline),
	})
	run1 := ciFakeRun(10, "CI", "main", "c1", "completed", "success", 1,
		ciAt(10), ciAt(11), ciAt(15), ciRunURL(h.project, 10))
	run2 := ciFakeRun(20, "CI", "main", "c2", "completed", "failure", 1,
		ciAt(20), ciAt(21), ciAt(25), ciRunURL(h.project, 20),
		ciFakeJob("unit", "completed", "failure", ciAt(25)))
	h.setRun(run1)
	h.setRun(run2)

	in := ciHistoryRoundInput(t, h.m, h.id)
	in.startedAt = ciAt(100)
	budget := newCIFetchBudget(h.m)
	step4, err := h.m.fetchCIHistoryStep4(t.Context(), in, budget)
	if err != nil {
		t.Fatalf("step 4: %v", err)
	}
	if step4.Outcome.Kind != ciWindowFullyRead || len(step4.Pending) != 2 {
		t.Fatalf("step 4 = %+v, want fully read with two pending runs", step4)
	}
	step5, err := h.m.fetchCIHistoryStep5(t.Context(), in, inspectCIBaseline(in.Positions), budget, step4.Pending, nil)
	if err != nil {
		t.Fatalf("step 5: %v", err)
	}
	if len(step5.Consumed) != 2 {
		t.Fatalf("consumed = %v, want both pending runs", step5.Consumed)
	}
	round := ciHistoryRound{
		Target: "main", Step2: ciStep2Result{Complete: true}, Step3: ciStep3Result{},
		Step4: step4, Step5: step5,
	}
	snapshotWrite(t, h.m, h.id, round.apply)

	keys := ciFoldPositions(t, h)
	if keys[ciSinceKey] != timeText(ciAt(-200)) {
		t.Errorf("since = %q, want %q", keys[ciSinceKey], timeText(ciAt(-200)))
	}
	if _, ok := keys[ciWindowKey]; ok {
		t.Errorf("window remains set: %q", keys[ciWindowKey])
	}
	if got := ciHistoryAttemptCount(t, h.m, h.id); got != 2 {
		t.Errorf("attempts = %d, want 2", got)
	}
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFinished, ciAt(15), TargetCIFinishedData{
			Commit: "c1", Attempt: 1, StartedAt: ciAt(11), FinishedAt: ciAt(15),
		}),
		ciWant(ChangeTargetCIFinished, ciAt(25), TargetCIFinishedData{
			Commit: "c2", Attempt: 1, StartedAt: ciAt(21), FinishedAt: ciAt(25),
		}),
		ciWant(ChangeTargetCIFailed, ciAt(25), TargetCIFailedData{
			Commit: "c2", Failed: []string{"unit"}, URL: ciRunURL(h.project, 20),
		}),
	})
	rounds := ciStoredRounds(t, h.m, h.id)
	if len(rounds) != 2 || rounds[0].Commit != "c1" || rounds[1].Commit != "c2" {
		t.Errorf("backfilled rounds = %+v, want c1 and c2", rounds)
	}
}

func TestCIHistoryTransactional(t *testing.T) {
	t.Parallel()

	fault := dbtest.NewWriteFault()
	h := newCIHarness(t, snapshotFaultModule(fault))
	if err := h.m.gh.Authenticate(t.Context()); err != nil {
		t.Fatalf("authenticate fake GitHub: %v", err)
	}
	baseline, since := ciHistoryBaselineTimes()
	seedCIHistoryPosition(t, h.m.db, h.id, map[string]string{
		ciBaselineKey: timeText(baseline),
		ciSinceKey:    timeText(since),
		ciRecheckKey:  ciRecheckPending,
	}, ciPositionSeed{})
	url := ciRunURL(h.project, 10)
	run := ciFoldRun(10, "c1", "CI", 1, "completed", "failure", ciAt(0), ciAt(1), ciAt(5),
		ciFoldJob("unit", "completed", "failure", ciAt(5)))
	run.URL = url
	plan := ciFoldPlan{
		Target: "main",
		Attempts: []ciAttemptOutcome{
			ciFoldOutcome(10, 1, "c1", ciAt(0), ciAt(1), ciAt(5), "failure", []string{"unit"}, url, true),
		},
		SnapshotComplete: true, CurrentRuns: []ciRun{run},
	}
	dbtest.FailEachWrite(t, h.m.db, fault, func() error {
		return commitCIFoldPlan(h, plan)
	})
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFinished, ciAt(5), TargetCIFinishedData{
			Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(5),
		}),
		ciWant(ChangeTargetCIFailed, ciAt(5), TargetCIFailedData{
			Commit: "c1", Failed: []string{"unit"}, URL: url,
		}),
	})
	if got := ciHistoryAttemptCount(t, h.m, h.id); got != 1 {
		t.Errorf("attempts = %d, want 1", got)
	}
	keys := ciFoldPositions(t, h)
	if _, ok := keys[ciRecheckKey]; ok {
		t.Errorf("recheck was not deleted after retry: %v", keys)
	}
	if _, err := decodeCIJudged(keys[ciJudgedPositionKey]); err != nil {
		t.Errorf("judged position %q did not decode: %v", keys[ciJudgedPositionKey], err)
	}
	facts := h.facts()
	if facts.CIFailure == nil || facts.CIFailure.Commit != "c1" || !facts.CIFailingSince.Equal(ciAt(5)) {
		t.Errorf("failure = %+v since %v", facts.CIFailure, facts.CIFailingSince)
	}
}

func TestCIHistoryErrors(t *testing.T) {
	t.Parallel()

	t.Run("target branch changed during read", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		h := newCIHistoryHarness(t, baseline, since)
		url := ciRunURL(h.project, 10)
		run := ciFoldRun(10, "c1", "CI", 1, "completed", "failure", ciAt(0), ciAt(1), ciAt(5),
			ciFoldJob("unit", "completed", "failure", ciAt(5)))
		run.URL = url
		plan := ciFoldPlan{
			Target: "main",
			Attempts: []ciAttemptOutcome{
				ciFoldOutcome(10, 1, "c1", ciAt(0), ciAt(1), ciAt(5), "failure", []string{"unit"}, url, true),
			},
			SnapshotRuns: []ciRun{run}, SnapshotComplete: true, CurrentRuns: []ciRun{run},
		}
		h.changeTarget("release")
		before := dbtest.Dump(t, h.m.db)
		err := commitCIFoldPlan(h, plan)
		ciRequireReadError(t, err)
		wantErr := `cannot read target branch CI: target branch changed from "main" to "release" while reading`
		if err.Error() != wantErr {
			t.Fatalf("error = %q, want %q", err.Error(), wantErr)
		}
		if after := dbtest.Dump(t, h.m.db); after != before {
			t.Errorf("target change error changed the database")
		}
		if changes := h.changes(); len(changes) != 0 {
			t.Errorf("changes = %+v, want none", ciChangeKinds(changes))
		}
	})

	t.Run("unreadable judged position fails without writes", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		h := newCIFoldHarness(t, map[string]string{
			ciBaselineKey:       timeText(baseline),
			ciSinceKey:          timeText(since),
			ciJudgedPositionKey: "not-json",
			ciRecheckKey:        ciRecheckPending,
		})
		url := ciRunURL(h.project, 10)
		run := ciFoldRun(10, "c1", "CI", 1, "completed", "failure", ciAt(0), ciAt(1), ciAt(5),
			ciFoldJob("unit", "completed", "failure", ciAt(5)))
		run.URL = url
		plan := ciFoldPlan{
			Target: "main",
			Attempts: []ciAttemptOutcome{
				ciFoldOutcome(10, 1, "c1", ciAt(0), ciAt(1), ciAt(5), "failure", []string{"unit"}, url, true),
			},
			SnapshotRuns: []ciRun{run}, SnapshotComplete: true, CurrentRuns: []ciRun{run},
		}
		before := dbtest.Dump(t, h.m.db)
		err := commitCIFoldPlan(h, plan)
		ciRequireReadError(t, err)
		wantErr := "cannot read target branch CI: the recorded previous round is unrecognized"
		if err != nil {
			if err.Error() != wantErr {
				t.Fatalf("error = %q, want %q", err.Error(), wantErr)
			}
		}
		if after := dbtest.Dump(t, h.m.db); after != before {
			t.Errorf("unreadable judged error changed the database")
		}
	})

	t.Run("step 5 read failure reports target CI error", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		h := newCIHistoryHarness(t, baseline, since)
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "completed", "failure", 1,
			ciAt(0), ciAt(1), ciAt(5), ciRunURL(h.project, 10),
			ciFakeJob("unit", "completed", "failure", ciAt(5))))
		h.gh.Fail(fakegithub.Fault{
			Kind: "server-error", Path: "/repos/example/app/actions/runs/10/attempts/1/jobs",
		})
		run := ciFoldRun(10, "c1", "CI", 1, "completed", "failure", ciAt(0), ciAt(1), ciAt(5))
		in := ciHistoryRoundInput(t, h.m, h.id)
		in.startedAt = h.clock.Now()
		budget := newCIFetchBudget(h.m)
		_, err := h.m.fetchCIHistoryStep5(t.Context(), in, inspectCIBaseline(in.Positions), budget, []ciRun{run}, nil)
		if err == nil {
			t.Fatal("step 5 error = nil, want read failure")
		}
		ciRequireReadError(t, err)
	})
}

func TestCIHistoryErrorsDataFormats(t *testing.T) {
	t.Parallel()

	baseline, since := ciHistoryBaselineTimes()
	h := newCIHistoryHarness(t, baseline, since)
	url := ciRunURL(h.project, 10)
	run := ciFoldRun(10, "c1", "CI", 1, "completed", "failure", ciAt(0), ciAt(1), ciAt(5),
		ciFoldJob("unit", "completed", "failure", ciAt(5)))
	run.URL = url
	applyCIFoldPlan(t, h, ciFoldPlan{
		Target: "main",
		Attempts: []ciAttemptOutcome{
			ciFoldOutcome(10, 1, "c1", ciAt(0), ciAt(1), ciAt(5), "failure", []string{"unit"}, url, true),
		},
		SnapshotRuns: []ciRun{run}, SnapshotComplete: true, CurrentRuns: []ciRun{run},
	})
	passRun := ciFoldRun(10, "c1", "CI", 2, "completed", "success", ciAt(0), ciAt(7), ciAt(10))
	passRun.URL = url
	applyCIFoldPlan(t, h, ciFoldPlan{
		Target: "main",
		Attempts: []ciAttemptOutcome{
			ciFoldOutcome(10, 2, "c1", ciAt(0), ciAt(7), ciAt(10), "success", nil, url, true),
		},
		SnapshotRuns: []ciRun{passRun}, SnapshotComplete: true, CurrentRuns: []ciRun{passRun},
	})
	changes, err := h.m.Changes(h.m.db, 0, 100)
	if err != nil {
		t.Fatalf("Changes: %v", err)
	}
	if len(changes) != 4 {
		t.Fatalf("changes = %v, want four", ciChangeKinds(changes))
	}
	raw := []string{string(changes[0].Data), string(changes[1].Data), string(changes[2].Data), string(changes[3].Data)}
	if !strings.Contains(raw[0], `"commit":"c1"`) || !strings.Contains(raw[0], `"attempt":1`) ||
		!strings.Contains(raw[1], `"failed":["unit"]`) || !strings.Contains(raw[1], `"url":"`+url+`"`) ||
		raw[3] != `{"commit":"c1"}` {
		t.Errorf("change data = %v, want unchanged formats", raw)
	}
}

func TestCIHistoryFoldStagedCarriedAttempts(t *testing.T) {
	t.Parallel()

	baseline, since := ciHistoryBaselineTimes()
	h := newCIHistoryHarness(t, baseline, since)
	created := baseline.Add(time.Minute)
	seedCICarried(t, h.m, h.id, ciCarriedRow{
		Commit: "c1", CreatedAt: created, Announced: 0, Listing: ciCarriedListingDone,
	})
	seedCITracked(t, h.m, h.id, ciTrackedRow{Run: 20, Commit: "c1", CreatedAt: created, LastReadAt: time.Time{}})
	h.setRun(ciFakeRun(20, "CI", "main", "c1", "completed", "failure", 1,
		created, created.Add(time.Second), created.Add(2*time.Second), ciRunURL(h.project, 20),
		ciFakeJob("unit", "completed", "failure", created.Add(2*time.Second))))
	in := ciHistoryRoundInput(t, h.m, h.id)
	in.startedAt = h.clock.Now()
	budget := newCIFetchBudget(h.m)
	step5, err := h.m.fetchCIHistoryStep5(t.Context(), in, inspectCIBaseline(in.Positions), budget,
		nil, []ciTrackedRow{{Run: 20, Commit: "c1", CreatedAt: created}})
	if err != nil {
		t.Fatalf("step 5 staged: %v", err)
	}
	if len(step5.Attempts) != 1 || step5.Attempts[0].Result {
		t.Fatalf("step 5 attempts = %+v, want one staged non-result attempt", step5.Attempts)
	}
	if len(step5.Removed) != 1 || step5.Removed[0] != 20 {
		t.Errorf("removed = %v, want run 20", step5.Removed)
	}
	snapshotWrite(t, h.m, h.id, step5.apply)
	ciAssertChanges(t, h.m, nil)
	attempts := ciFoldStoredAttempts(t, h.m, h.id, "c1")
	if len(attempts) != 1 || attempts[0].Conclusion != "failure" ||
		!slices.Equal(attempts[0].FailedJobs, []string{"unit"}) {
		t.Errorf("stored staged attempts = %+v, want failure with unit", attempts)
	}
	if ids := ciHistoryTrackedIDs(t, h.m, h.id); len(ids) != 0 {
		t.Errorf("tracked after staged read = %v, want none", ids)
	}
	if got := ciCarriedAnnounced(t, h.m.db, h.id); got["c1"] != 0 {
		t.Errorf("carried announced = %v, want c1 0", got)
	}
}

func TestCIHistoryFoldBacklogAcrossRounds(t *testing.T) {
	t.Parallel()

	baseline, since := ciHistoryBaselineTimes()
	h := newCIHistoryHarness(t, baseline, since)
	r1 := ciFoldRun(10, "c1", "CI", 1, "completed", "failure", ciAt(0), ciAt(1), ciAt(10),
		ciFoldJob("unit", "completed", "failure", ciAt(10)))
	r2 := ciFoldRun(20, "c2", "CI", 1, "completed", "success", ciAt(2), ciAt(15), ciAt(20))
	applyCIFoldPlan(t, h, ciFoldPlan{
		Target: "main",
		Attempts: []ciAttemptOutcome{
			ciFoldOutcome(20, 1, "c2", ciAt(2), ciAt(15), ciAt(20), "success", nil, r2.URL, true),
			ciFoldOutcome(10, 1, "c1", ciAt(0), ciAt(1), ciAt(10), "failure", []string{"unit"}, r1.URL, true),
		},
		SnapshotRuns: []ciRun{r1, r2}, SnapshotComplete: true, CurrentRuns: []ciRun{r1, r2},
	})
	r3 := ciFoldRun(30, "c3", "CI", 1, "completed", "failure", ciAt(22), ciAt(25), ciAt(30),
		ciFoldJob("lint", "completed", "failure", ciAt(30)))
	r4 := ciFoldRun(40, "c4", "CI", 1, "completed", "success", ciAt(32), ciAt(35), ciAt(40))
	applyCIFoldPlan(t, h, ciFoldPlan{
		Target: "main",
		Attempts: []ciAttemptOutcome{
			ciFoldOutcome(40, 1, "c4", ciAt(32), ciAt(35), ciAt(40), "success", nil, r4.URL, true),
			ciFoldOutcome(30, 1, "c3", ciAt(22), ciAt(25), ciAt(30), "failure", []string{"lint"}, r3.URL, true),
		},
		SnapshotRuns: []ciRun{r1, r2, r3, r4}, SnapshotComplete: true, CurrentRuns: []ciRun{r1, r2, r3, r4},
	})
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFinished, ciAt(10), TargetCIFinishedData{
			Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(10),
		}),
		ciWant(ChangeTargetCIFailed, ciAt(10), TargetCIFailedData{
			Commit: "c1", Failed: []string{"unit"}, URL: r1.URL,
		}),
		ciWant(ChangeTargetCIFinished, ciAt(20), TargetCIFinishedData{
			Commit: "c2", Attempt: 1, StartedAt: ciAt(15), FinishedAt: ciAt(20),
		}),
		ciWant(ChangeTargetCIRecovered, ciAt(20), TargetCIRecoveredData{Commit: "c2"}),
		ciWant(ChangeTargetCIFinished, ciAt(30), TargetCIFinishedData{
			Commit: "c3", Attempt: 1, StartedAt: ciAt(25), FinishedAt: ciAt(30),
		}),
		ciWant(ChangeTargetCIFailed, ciAt(30), TargetCIFailedData{
			Commit: "c3", Failed: []string{"lint"}, URL: r3.URL,
		}),
		ciWant(ChangeTargetCIFinished, ciAt(40), TargetCIFinishedData{
			Commit: "c4", Attempt: 1, StartedAt: ciAt(35), FinishedAt: ciAt(40),
		}),
		ciWant(ChangeTargetCIRecovered, ciAt(40), TargetCIRecoveredData{Commit: "c4"}),
	})
}

func TestCIHistoryFoldCarriedUpdatesExistingSnapshotRow(t *testing.T) {
	t.Parallel()

	baseline, since := ciHistoryBaselineTimes()
	h := newCIHistoryHarness(t, baseline, since)
	oldURL := ciRunURL(h.project, 50)
	snapshotWrite(t, h.m, h.id, func(w *snapshotWriter) error {
		return w.PutCIRounds([]ciRound{{
			CIRound:   CIRound{Commit: "cHad", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(5), URL: oldURL},
			CreatedAt: ciAt(0), Run: 50, Announced: 0, Result: "failed",
		}})
	})
	seedCICarried(t, h.m, h.id, ciCarriedRow{
		Commit: "cHad", CreatedAt: ciAt(0), Announced: 0, Listing: ciCarriedListingDone,
	})
	newRun := ciFoldRun(50, "cHad", "CI", 2, "completed", "success", ciAt(0), ciAt(7), ciAt(10))
	newRun.URL = oldURL
	outcome := ciFoldOutcome(50, 2, "cHad", ciAt(0), ciAt(7), ciAt(10), "success", nil, oldURL, true)
	applyCIFoldPlan(t, h, ciFoldPlan{
		Target: "main", Attempts: []ciAttemptOutcome{outcome},
		SnapshotRuns: []ciRun{newRun}, SnapshotComplete: true, CurrentRuns: []ciRun{newRun},
	})
	rounds := ciStoredRounds(t, h.m, h.id)
	if len(rounds) != 1 || rounds[0].Commit != "cHad" || rounds[0].Attempt != 2 ||
		rounds[0].Announced != 2 || rounds[0].Result != "passed" {
		t.Errorf("snapshot rounds = %+v, want cHad attempt 2 passed announced 2", rounds)
	}
	if got := ciCarriedAnnounced(t, h.m.db, h.id); got["cHad"] != 2 {
		t.Errorf("carried announced = %v, want cHad 2", got)
	}
	if got := ciTargetAnnounced(t, h.m, h.id); got["cHad"] != 2 {
		t.Errorf("target announced = %v, want cHad 2", got)
	}
}

func TestCIHistoryFoldEqualFinishedOrder(t *testing.T) {
	t.Parallel()

	baseline, since := ciHistoryBaselineTimes()
	h := newCIHistoryHarness(t, baseline, since)
	r1 := ciFoldRun(10, "c1", "CI", 1, "completed", "success", ciAt(0), ciAt(1), ciAt(10))
	r2 := ciFoldRun(20, "c2", "CI", 1, "completed", "failure", ciAt(2), ciAt(3), ciAt(10),
		ciFoldJob("unit", "completed", "failure", ciAt(10)))
	applyCIFoldPlan(t, h, ciFoldPlan{
		Target: "main",
		Attempts: []ciAttemptOutcome{
			ciFoldOutcome(20, 1, "c2", ciAt(2), ciAt(3), ciAt(10), "failure", []string{"unit"}, r2.URL, true),
			ciFoldOutcome(10, 1, "c1", ciAt(0), ciAt(1), ciAt(10), "success", nil, r1.URL, true),
		},
		SnapshotRuns: []ciRun{r1, r2}, SnapshotComplete: true, CurrentRuns: []ciRun{r1, r2},
	})
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFinished, ciAt(10), TargetCIFinishedData{
			Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(10),
		}),
		ciWant(ChangeTargetCIFinished, ciAt(10), TargetCIFinishedData{
			Commit: "c2", Attempt: 1, StartedAt: ciAt(3), FinishedAt: ciAt(10),
		}),
		ciWant(ChangeTargetCIFailed, ciAt(10), TargetCIFailedData{
			Commit: "c2", Failed: []string{"unit"}, URL: r2.URL,
		}),
	})
	facts := h.facts()
	if facts.CIFailure == nil || facts.CIFailure.Commit != "c2" || !facts.CIFailingSince.Equal(ciAt(10)) {
		t.Errorf("failure = %+v since %v, want c2 at 10", facts.CIFailure, facts.CIFailingSince)
	}

	if !ciResultOutcomeLess(
		ciAttemptOutcome{Attempt: ciAttemptRow{Run: 10, Attempt: 1, FinishedAt: ciAt(10)}},
		ciAttemptOutcome{Attempt: ciAttemptRow{Run: 10, Attempt: 2, FinishedAt: ciAt(10)}},
	) {
		t.Error("ciResultOutcomeLess did not order attempt 1 before attempt 2")
	}
	if ciResultOutcomeLess(
		ciAttemptOutcome{Attempt: ciAttemptRow{Run: 10, Attempt: 2, FinishedAt: ciAt(10)}},
		ciAttemptOutcome{Attempt: ciAttemptRow{Run: 10, Attempt: 1, FinishedAt: ciAt(10)}},
	) {
		t.Error("ciResultOutcomeLess ordered attempt 2 before attempt 1")
	}
	if ciResultOutcomeLess(
		ciAttemptOutcome{Attempt: ciAttemptRow{Run: 20, Attempt: 1, FinishedAt: ciAt(10)}},
		ciAttemptOutcome{Attempt: ciAttemptRow{Run: 10, Attempt: 1, FinishedAt: ciAt(10)}},
	) {
		t.Error("ciResultOutcomeLess ordered run 20 before run 10")
	}
	crossLow := ciAttemptOutcome{Attempt: ciAttemptRow{Run: 10, Attempt: 2, FinishedAt: ciAt(10)}}
	crossHigh := ciAttemptOutcome{Attempt: ciAttemptRow{Run: 20, Attempt: 1, FinishedAt: ciAt(10)}}
	if !ciResultOutcomeLess(crossLow, crossHigh) {
		t.Error("ciResultOutcomeLess did not order run 10 attempt 2 before run 20 attempt 1")
	}
	if ciResultOutcomeLess(crossHigh, crossLow) {
		t.Error("ciResultOutcomeLess ordered run 20 attempt 1 before run 10 attempt 2")
	}
}

func TestCIHistoryFoldCurrentRunsUsesUpdatedAttempt(t *testing.T) {
	t.Parallel()

	baseline, since := ciHistoryBaselineTimes()
	h := newCIHistoryHarness(t, baseline, since)
	old := ciFoldRun(10, "c1", "CI", 1, "completed", "failure", ciAt(0), ciAt(1), ciAt(12),
		ciFoldJob("unit", "completed", "failure", ciAt(12)))
	updated := ciFoldRun(10, "c1", "CI", 1, "completed", "success", ciAt(0), ciAt(1), ciAt(13))
	outcome := ciFoldOutcome(10, 1, "c1", ciAt(0), ciAt(1), ciAt(13), "success", nil, updated.URL, true)
	applyCIFoldPlan(t, h, ciFoldPlan{
		Target: "main", Attempts: []ciAttemptOutcome{outcome},
		SnapshotRuns: []ciRun{old}, SnapshotComplete: true,
		CurrentRuns: []ciRun{updated},
	})
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFinished, ciAt(13), TargetCIFinishedData{
			Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(13),
		}),
	})
	rounds := ciStoredRounds(t, h.m, h.id)
	if len(rounds) != 1 || rounds[0].Result != "passed" || !rounds[0].FinishedAt.Equal(ciAt(13)) {
		t.Errorf("stored rounds = %+v, want passed finished at 13", rounds)
	}
}

func TestCIHistoryFoldPendingFailedRunWaitsForAttempt(t *testing.T) {
	t.Parallel()

	baseline := ciAt(0)
	h := newCIHistoryFlowHarness(t, baseline, nil)
	aCreated := baseline.Add(-2 * time.Hour)
	aURL := ciRunURL(h.project, 100)
	for attempt := 1; attempt <= 20; attempt++ {
		started := aCreated.Add(time.Duration(attempt) * time.Second)
		h.gh.SetRunAttempt(h.project, 100, attempt, ciFakeRun(100, "A", "main", "cLatest", "completed", "success", attempt,
			aCreated, started, started.Add(time.Second), aURL))
	}
	h.setRun(ciFakeRun(100, "A", "main", "cLatest", "completed", "success", 21,
		aCreated, baseline.Add(time.Second), baseline.Add(10*time.Second), aURL))
	bCreated := baseline.Add(-30 * time.Minute)
	bEnd := baseline.Add(5 * time.Second)
	bURL := ciRunURL(h.project, 200)
	h.setRun(ciFakeRun(200, "B", "main", "cLatest", "completed", "failure", 1,
		bCreated, baseline.Add(4*time.Second), bEnd, bURL))
	h.gh.SetAttemptJobs(h.project, 200, 1, ciFakeJob("unit", "completed", "failure", bEnd))

	h.mustRun()
	ciAssertChanges(t, h.m, nil)
	if attempts := ciFoldStoredAttempts(t, h.m, h.id, "cLatest"); len(attempts) != 21 {
		t.Errorf("attempts after budget-shortage round = %d, want 21 for A only", len(attempts))
	}
	keys := ciFoldPositions(t, h)
	if keys[ciSinceKey] != timeText(aCreated) {
		t.Errorf("since after partial step 5 = %q, want %q", keys[ciSinceKey], timeText(aCreated))
	}

	h.advanceTo(baseline.Add(20 * time.Second))
	h.mustRun()
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFailed, bEnd, TargetCIFailedData{
			Commit: "cLatest", Failed: []string{"unit"}, URL: bURL,
		}),
		ciWant(ChangeTargetCIFinished, baseline.Add(10*time.Second), TargetCIFinishedData{
			Commit: "cLatest", Attempt: 21, StartedAt: baseline.Add(time.Second), FinishedAt: baseline.Add(10 * time.Second),
		}),
	})
	if attempts := ciFoldStoredAttempts(t, h.m, h.id, "cLatest"); len(attempts) != 22 {
		t.Errorf("attempts after B read = %d, want 22", len(attempts))
	}
}

func TestCIHistoryFoldDeferredResultsWaitForAllRuns(t *testing.T) {
	t.Parallel()

	setup := func(t *testing.T) (*ciHarness, time.Time, time.Time) {
		t.Helper()
		baseline := ciAt(0)
		h := newCIHistoryFlowHarness(t, baseline, nil)
		oldRound := &CIRound{
			Commit: "cOld", Attempt: 1, StartedAt: baseline.Add(-time.Hour),
			FinishedAt: baseline.Add(-30 * time.Minute), Failed: []string{"old"},
			URL: ciRunURL(h.project, 900),
		}
		snapshotWrite(t, h.m, h.id, func(w *snapshotWriter) error {
			return w.SetCIFailing(oldRound, oldRound.FinishedAt)
		})
		aCreated := baseline.Add(-2 * time.Hour)
		aURL := ciRunURL(h.project, 100)
		for attempt := 1; attempt <= 20; attempt++ {
			started := aCreated.Add(time.Duration(attempt) * time.Second)
			h.gh.SetRunAttempt(h.project, 100, attempt, ciFakeRun(100, "A", "main", "cLatest", "completed", "success", attempt,
				aCreated, started, started.Add(time.Second), aURL))
		}
		h.setRun(ciFakeRun(100, "A", "main", "cLatest", "completed", "success", 21,
			aCreated, baseline.Add(time.Second), baseline.Add(10*time.Second), aURL))
		return h, baseline, aCreated
	}

	t.Run("already failing hides early B failure", func(t *testing.T) {
		t.Parallel()

		h, baseline, _ := setup(t)
		bCreated := baseline.Add(-30 * time.Minute)
		bEnd := baseline.Add(5 * time.Second)
		bURL := ciRunURL(h.project, 200)
		h.setRun(ciFakeRun(200, "workflow-B", "main", "cLatest", "completed", "failure", 1,
			bCreated, baseline.Add(4*time.Second), bEnd, bURL))
		h.gh.SetAttemptJobs(h.project, 200, 1, ciFakeJob("unit", "completed", "failure", bEnd))

		h.mustRun()
		ciAssertChanges(t, h.m, nil)
		facts := h.facts()
		if facts.CIFailure == nil || facts.CIFailure.Commit != "cOld" {
			t.Errorf("failure after deferred round = %+v, want cOld preserved", facts.CIFailure)
		}

		h.advanceTo(baseline.Add(20 * time.Second))
		h.mustRun()
		ciAssertChanges(t, h.m, []ciWantChange{
			ciWant(ChangeTargetCIFailed, bEnd, TargetCIFailedData{
				Commit: "cLatest", Failed: []string{"unit"}, URL: bURL,
			}),
			ciWant(ChangeTargetCIFinished, baseline.Add(10*time.Second), TargetCIFinishedData{
				Commit: "cLatest", Attempt: 21, StartedAt: baseline.Add(time.Second), FinishedAt: baseline.Add(10 * time.Second),
			}),
		})
		facts = h.facts()
		if facts.CIFailure == nil || facts.CIFailure.Commit != "cLatest" {
			t.Errorf("failure after B read = %+v, want cLatest", facts.CIFailure)
		}
	})

	t.Run("late B fixes finished time and delays failure", func(t *testing.T) {
		t.Parallel()

		h, baseline, _ := setup(t)
		bCreated := baseline.Add(-30 * time.Minute)
		bEnd := baseline.Add(15 * time.Second)
		bURL := ciRunURL(h.project, 200)
		h.setRun(ciFakeRun(200, "workflow-B", "main", "cLatest", "completed", "failure", 1,
			bCreated, baseline.Add(4*time.Second), bEnd, bURL))
		h.gh.SetAttemptJobs(h.project, 200, 1, ciFakeJob("unit", "completed", "failure", bEnd))

		h.mustRun()
		ciAssertChanges(t, h.m, nil)
		facts := h.facts()
		if facts.CIFailure == nil || facts.CIFailure.Commit != "cOld" {
			t.Errorf("failure after deferred round = %+v, want cOld preserved", facts.CIFailure)
		}

		h.advanceTo(baseline.Add(20 * time.Second))
		h.mustRun()
		ciAssertChanges(t, h.m, []ciWantChange{
			ciWant(ChangeTargetCIFinished, bEnd, TargetCIFinishedData{
				Commit: "cLatest", Attempt: 21, StartedAt: baseline.Add(time.Second), FinishedAt: bEnd,
			}),
			ciWant(ChangeTargetCIFailed, bEnd, TargetCIFailedData{
				Commit: "cLatest", Failed: []string{"unit"}, URL: bURL,
			}),
		})
		facts = h.facts()
		if facts.CIFailure == nil || facts.CIFailure.Commit != "cLatest" {
			t.Errorf("failure after B read = %+v, want cLatest", facts.CIFailure)
		}
	})
}

func TestCIHistoryFoldRecheckPendingFailedRunWaitsForAttempt(t *testing.T) {
	t.Parallel()

	baseline := ciAt(0)
	h := newCIHistoryFlowHarness(t, baseline, map[string]string{ciRecheckKey: ciRecheckPending})
	aCreated := baseline.Add(-2 * time.Hour)
	aURL := ciRunURL(h.project, 100)
	for attempt := 1; attempt <= 20; attempt++ {
		started := aCreated.Add(time.Duration(attempt) * time.Second)
		h.gh.SetRunAttempt(h.project, 100, attempt, ciFakeRun(100, "A", "main", "cLatest", "completed", "success", attempt,
			aCreated, started, started.Add(time.Second), aURL))
	}
	h.setRun(ciFakeRun(100, "A", "main", "cLatest", "completed", "success", 21,
		aCreated, baseline.Add(time.Second), baseline.Add(10*time.Second), aURL))
	bCreated := baseline.Add(-30 * time.Minute)
	bEnd := baseline.Add(5 * time.Second)
	bURL := ciRunURL(h.project, 200)
	h.setRun(ciFakeRun(200, "workflow-B", "main", "cLatest", "completed", "failure", 1,
		bCreated, baseline.Add(4*time.Second), bEnd, bURL))
	h.gh.SetAttemptJobs(h.project, 200, 1, ciFakeJob("unit", "completed", "failure", bEnd))

	h.mustRun()
	ciAssertChanges(t, h.m, nil)
	if _, ok := ciFoldPositions(t, h)[ciRecheckKey]; ok {
		t.Errorf("ci.recheck was not deleted after first round")
	}
	if attempts := ciFoldStoredAttempts(t, h.m, h.id, "cLatest"); len(attempts) != 21 {
		t.Errorf("attempts after recheck round = %d, want 21 for A only", len(attempts))
	}

	h.advanceTo(baseline.Add(20 * time.Second))
	h.mustRun()
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFailed, bEnd, TargetCIFailedData{
			Commit: "cLatest", Failed: []string{"unit"}, URL: bURL,
		}),
		ciWant(ChangeTargetCIFinished, baseline.Add(10*time.Second), TargetCIFinishedData{
			Commit: "cLatest", Attempt: 21, StartedAt: baseline.Add(time.Second), FinishedAt: baseline.Add(10 * time.Second),
		}),
	})
	if attempts := ciFoldStoredAttempts(t, h.m, h.id, "cLatest"); len(attempts) != 22 {
		t.Errorf("attempts after B read = %d, want 22", len(attempts))
	}
}

func TestCIHistoryFoldPendingReplaysDeferredResults(t *testing.T) {
	t.Parallel()

	t.Run("failed attempt keeps its finish-time failure before completion", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		h := newCIHistoryHarness(t, baseline, since)
		aURL := ciRunURL(h.project, 10)
		bURL := ciRunURL(h.project, 20)
		runA := ciFoldRun(10, "c1", "CI", 1, "completed", "failure",
			baseline.Add(-2*time.Hour), baseline.Add(-2*time.Hour), ciAt(5),
			ciFoldJob("unit", "completed", "failure", ciAt(5)))
		runA.URL = aURL
		runB := ciFoldRun(20, "c1", "CI2", 1, "completed", "success",
			baseline.Add(-90*time.Minute), baseline.Add(-90*time.Minute), ciAt(10))
		runB.URL = bURL

		applyCIFoldPlan(t, h, ciFoldPlan{
			Target: "main",
			Attempts: []ciAttemptOutcome{
				ciFoldOutcome(10, 1, "c1", runA.CreatedAt, runA.StartedAt, ciAt(5),
					"failure", []string{"unit"}, aURL, true),
			},
			SnapshotRuns: []ciRun{runA, runB}, SnapshotComplete: true,
			CurrentRuns: []ciRun{runA, runB},
		})
		ciAssertChanges(t, h.m, nil)

		applyCIFoldPlan(t, h, ciFoldPlan{
			Target: "main",
			Attempts: []ciAttemptOutcome{
				ciFoldOutcome(20, 1, "c1", runB.CreatedAt, runB.StartedAt, ciAt(10),
					"success", nil, bURL, true),
			},
			SnapshotRuns: []ciRun{runA, runB}, SnapshotComplete: true,
			CurrentRuns: []ciRun{runA, runB},
		})
		ciAssertChanges(t, h.m, []ciWantChange{
			ciWant(ChangeTargetCIFailed, ciAt(5), TargetCIFailedData{
				Commit: "c1", Failed: []string{"unit"}, URL: aURL,
			}),
			ciWant(ChangeTargetCIFinished, ciAt(10), TargetCIFinishedData{
				Commit: "c1", Attempt: 1, StartedAt: baseline.Add(-2 * time.Hour), FinishedAt: ciAt(10),
			}),
		})
	})

	t.Run("passed attempt recovers after pending resolves", func(t *testing.T) {
		t.Parallel()

		baseline, since := ciHistoryBaselineTimes()
		h := newCIHistoryHarness(t, baseline, since)
		oldRound := &CIRound{
			Commit: "cOld", Attempt: 1, StartedAt: baseline.Add(-time.Hour),
			FinishedAt: baseline.Add(-30 * time.Minute), Failed: []string{"old"},
			URL: ciRunURL(h.project, 900),
		}
		snapshotWrite(t, h.m, h.id, func(w *snapshotWriter) error {
			return w.SetCIFailing(oldRound, oldRound.FinishedAt)
		})
		runA := ciFoldRun(10, "c1", "CI", 1, "completed", "success",
			baseline.Add(-2*time.Hour), baseline.Add(time.Second), ciAt(10))
		runB := ciFoldRun(20, "c1", "CI2", 1, "completed", "success",
			baseline.Add(-90*time.Minute), baseline.Add(-time.Minute), ciAt(5))

		applyCIFoldPlan(t, h, ciFoldPlan{
			Target: "main",
			Attempts: []ciAttemptOutcome{
				ciFoldOutcome(10, 1, "c1", runA.CreatedAt, runA.StartedAt, ciAt(10),
					"success", nil, runA.URL, true),
			},
			SnapshotRuns: []ciRun{runA, runB}, SnapshotComplete: true,
			CurrentRuns: []ciRun{runA, runB},
		})
		ciAssertChanges(t, h.m, nil)
		if facts := h.facts(); facts.CIFailure == nil || facts.CIFailure.Commit != "cOld" {
			t.Errorf("failure after pending round = %+v, want cOld preserved", facts.CIFailure)
		}

		applyCIFoldPlan(t, h, ciFoldPlan{
			Target: "main",
			Attempts: []ciAttemptOutcome{
				ciFoldOutcome(20, 1, "c1", runB.CreatedAt, runB.StartedAt, ciAt(5),
					"success", nil, runB.URL, true),
			},
			SnapshotRuns: []ciRun{runA, runB}, SnapshotComplete: true,
			CurrentRuns: []ciRun{runA, runB},
		})
		ciAssertChanges(t, h.m, []ciWantChange{
			ciWant(ChangeTargetCIFinished, ciAt(10), TargetCIFinishedData{
				Commit: "c1", Attempt: 1, StartedAt: baseline.Add(-time.Minute), FinishedAt: ciAt(10),
			}),
			ciWant(ChangeTargetCIRecovered, ciAt(10), TargetCIRecoveredData{Commit: "c1"}),
		})
		if facts := h.facts(); facts.CIFailure != nil || !facts.CIFailingSince.IsZero() {
			t.Errorf("failure after recovery = %+v since %v", facts.CIFailure, facts.CIFailingSince)
		}
	})
}

func TestCIHistoryFoldDeferredResultsDeterministicOrder(t *testing.T) {
	t.Parallel()

	baseline, since := ciHistoryBaselineTimes()
	h := newCIHistoryHarness(t, baseline, since)
	oldRound := &CIRound{
		Commit: "cOld", Attempt: 1, StartedAt: baseline.Add(-time.Hour),
		FinishedAt: baseline.Add(-30 * time.Minute), Failed: []string{"old"},
		URL: ciRunURL(h.project, 900),
	}
	snapshotWrite(t, h.m, h.id, func(w *snapshotWriter) error {
		return w.SetCIFailing(oldRound, oldRound.FinishedAt)
	})
	r0URL := ciRunURL(h.project, 30)
	r2URL := ciRunURL(h.project, 20)
	run30 := ciFoldRun(30, "c0", "Older", 1, "completed", "failure",
		baseline.Add(-30*time.Minute), baseline.Add(-30*time.Minute), ciAt(30),
		ciFoldJob("old", "completed", "failure", ciAt(30)))
	run30.URL = r0URL
	run31 := ciFoldRun(31, "c0", "Older2", 1, "completed", "success",
		baseline.Add(-29*time.Minute), baseline.Add(-29*time.Minute), ciAt(35))
	run10 := ciFoldRun(10, "c1", "CI", 1, "completed", "success",
		baseline.Add(-20*time.Minute), baseline.Add(-20*time.Minute), ciAt(10))
	run11 := ciFoldRun(11, "c1", "CI2", 1, "completed", "success",
		baseline.Add(-19*time.Minute), baseline.Add(-19*time.Minute), ciAt(15))
	run20 := ciFoldRun(20, "c2", "Lint", 1, "completed", "failure",
		baseline.Add(-10*time.Minute), baseline.Add(-10*time.Minute), ciAt(20),
		ciFoldJob("lint", "completed", "failure", ciAt(20)))
	run20.URL = r2URL
	run21 := ciFoldRun(21, "c2", "Lint2", 1, "completed", "success",
		baseline.Add(-9*time.Minute), baseline.Add(-9*time.Minute), ciAt(25))
	runs := []ciRun{run30, run31, run10, run11, run20, run21}

	applyCIFoldPlan(t, h, ciFoldPlan{
		Target: "main",
		Attempts: []ciAttemptOutcome{
			ciFoldOutcome(30, 1, "c0", run30.CreatedAt, run30.StartedAt, ciAt(30),
				"failure", []string{"old"}, r0URL, true),
			ciFoldOutcome(20, 1, "c2", run20.CreatedAt, run20.StartedAt, ciAt(20),
				"failure", []string{"lint"}, r2URL, true),
			ciFoldOutcome(10, 1, "c1", run10.CreatedAt, run10.StartedAt, ciAt(10),
				"success", nil, run10.URL, true),
		},
		SnapshotRuns: runs, SnapshotComplete: true,
		CurrentRuns: []ciRun{run31, run21, run20, run11, run30, run10},
	})
	ciAssertChanges(t, h.m, nil)
	order, deferred, err := decodeCIJudgedState(ciFoldPositions(t, h)[ciJudgedPositionKey])
	if err != nil {
		t.Fatalf("decode round 1 judged state: %v", err)
	}
	if order != nil {
		t.Errorf("round 1 judged order = %+v, want none while pending", order)
	}
	wantDeferred := []ciJudgedDeferredAttempt{
		{Run: 10, Attempt: 1, Commit: "c1"},
		{Run: 20, Attempt: 1, Commit: "c2"},
		{Run: 30, Attempt: 1, Commit: "c0"},
	}
	if !slices.Equal(deferred, wantDeferred) {
		t.Errorf("round 1 deferred attempts = %+v, want %+v", deferred, wantDeferred)
	}
	if facts := h.facts(); facts.CIFailure == nil || facts.CIFailure.Commit != "cOld" {
		t.Errorf("failure after pending round = %+v, want cOld preserved", facts.CIFailure)
	}

	applyCIFoldPlan(t, h, ciFoldPlan{
		Target: "main",
		Attempts: []ciAttemptOutcome{
			ciFoldOutcome(31, 1, "c0", run31.CreatedAt, run31.StartedAt, ciAt(35),
				"success", nil, run31.URL, true),
			ciFoldOutcome(21, 1, "c2", run21.CreatedAt, run21.StartedAt, ciAt(25),
				"success", nil, run21.URL, true),
			ciFoldOutcome(11, 1, "c1", run11.CreatedAt, run11.StartedAt, ciAt(15),
				"success", nil, run11.URL, true),
		},
		SnapshotRuns: runs, SnapshotComplete: true,
		CurrentRuns: []ciRun{run11, run21, run31, run10, run20, run30},
	})
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFinished, ciAt(15), TargetCIFinishedData{
			Commit: "c1", Attempt: 1, StartedAt: baseline.Add(-20 * time.Minute), FinishedAt: ciAt(15),
		}),
		ciWant(ChangeTargetCIRecovered, ciAt(15), TargetCIRecoveredData{Commit: "c1"}),
		ciWant(ChangeTargetCIFailed, ciAt(20), TargetCIFailedData{
			Commit: "c2", Failed: []string{"lint"}, URL: r2URL,
		}),
		ciWant(ChangeTargetCIFinished, ciAt(25), TargetCIFinishedData{
			Commit: "c2", Attempt: 1, StartedAt: baseline.Add(-10 * time.Minute), FinishedAt: ciAt(25),
		}),
		ciWant(ChangeTargetCIFinished, ciAt(35), TargetCIFinishedData{
			Commit: "c0", Attempt: 1, StartedAt: baseline.Add(-30 * time.Minute), FinishedAt: ciAt(35),
		}),
	})
	order, deferred, err = decodeCIJudgedState(ciFoldPositions(t, h)[ciJudgedPositionKey])
	if err != nil {
		t.Fatalf("decode round 2 judged state: %v", err)
	}
	if len(deferred) != 0 {
		t.Errorf("judged deferred attempts = %+v, want none", deferred)
	}
	if order == nil || order.Commit != "c2" || order.Run != 20 || !order.CreatedAt.Equal(baseline.Add(-10*time.Minute)) {
		t.Errorf("judged order after deterministic fold = %+v, want c2 run 20", order)
	}
	facts := h.facts()
	if facts.CIFailure == nil || facts.CIFailure.Commit != "c2" {
		t.Errorf("CIFailure after deterministic fold = %+v, want c2", facts.CIFailure)
	}
	if !facts.CIFailingSince.Equal(ciAt(20)) {
		t.Errorf("CIFailingSince = %v, want %v", facts.CIFailingSince, ciAt(20))
	}
	if facts.CI == nil || facts.CI.Commit != "c2" || facts.CI.Attempt != 1 {
		t.Errorf("Facts.CI after deterministic fold = %+v, want c2 attempt 1", facts.CI)
	}
	roundsByCommit := make(map[string]ciRound)
	for _, round := range ciStoredRounds(t, h.m, h.id) {
		roundsByCommit[round.Commit] = round
	}
	if len(roundsByCommit) != 3 {
		t.Fatalf("stored rounds = %+v, want c0 c1 c2", roundsByCommit)
	}
	wantRounds := []struct {
		commit     string
		result     string
		finishedAt time.Time
	}{
		{commit: "c0", result: "failed", finishedAt: ciAt(35)},
		{commit: "c1", result: "passed", finishedAt: ciAt(15)},
		{commit: "c2", result: "failed", finishedAt: ciAt(25)},
	}
	for _, want := range wantRounds {
		round, ok := roundsByCommit[want.commit]
		if !ok || round.Result != want.result || round.Attempt != 1 || round.Announced != 1 ||
			!round.FinishedAt.Equal(want.finishedAt) {
			t.Errorf("stored round %s = %+v, want result %s attempt 1 announced 1 finished %v",
				want.commit, round, want.result, want.finishedAt)
		}
	}
}

func TestCIHistoryFoldReadWaitingTrackedDoesNotBlockSiblingResult(t *testing.T) {
	t.Parallel()

	baseline, since := ciHistoryBaselineTimes()
	h := newCIHistoryHarness(t, baseline, since)
	seedCITracked(t, h.m, h.id, ciTrackedRow{
		Run: 20, Commit: "c1", CreatedAt: baseline.Add(-90 * time.Minute),
		LastReadAt: baseline.Add(-time.Minute),
	})
	seedCIAttempts(t, h.m, h.id, ciAttemptRow{
		Run: 20, Attempt: 1, Commit: "c1", CreatedAt: baseline.Add(-90 * time.Minute),
		StartedAt: baseline.Add(-80 * time.Minute), FinishedAt: baseline.Add(-30 * time.Minute),
		Conclusion: "success", URL: ciRunURL(h.project, 20),
	})
	r1URL := ciRunURL(h.project, 10)
	run10 := ciFoldRun(10, "c1", "CI", 1, "completed", "failure",
		baseline.Add(-2*time.Hour), baseline.Add(-2*time.Hour), ciAt(5),
		ciFoldJob("unit", "completed", "failure", ciAt(5)))
	run10.URL = r1URL

	applyCIFoldPlan(t, h, ciFoldPlan{
		Target: "main",
		Attempts: []ciAttemptOutcome{
			ciFoldOutcome(10, 1, "c1", run10.CreatedAt, run10.StartedAt, ciAt(5),
				"failure", []string{"unit"}, r1URL, true),
		},
		SnapshotRuns: []ciRun{run10}, SnapshotComplete: true,
		CurrentRuns: []ciRun{run10},
	})
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFinished, ciAt(5), TargetCIFinishedData{
			Commit: "c1", Attempt: 1, StartedAt: baseline.Add(-2 * time.Hour), FinishedAt: ciAt(5),
		}),
		ciWant(ChangeTargetCIFailed, ciAt(5), TargetCIFailedData{
			Commit: "c1", Failed: []string{"unit"}, URL: r1URL,
		}),
	})
	order, deferred, err := decodeCIJudgedState(ciFoldPositions(t, h)[ciJudgedPositionKey])
	if err != nil {
		t.Fatalf("decode judged state: %v", err)
	}
	if len(deferred) != 0 {
		t.Errorf("judged deferred attempts = %+v, want none", deferred)
	}
	if order == nil || order.Commit != "c1" || order.Run != 10 {
		t.Errorf("judged order = %+v, want c1 run 10", order)
	}
	facts := h.facts()
	if facts.CIFailure == nil || facts.CIFailure.Commit != "c1" {
		t.Errorf("CIFailure = %+v, want c1", facts.CIFailure)
	}
}

func TestCIHistoryFoldReadInProgressTrackedBlocksSiblingResult(t *testing.T) {
	t.Parallel()

	baseline, since := ciHistoryBaselineTimes()
	h := newCIHistoryHarness(t, baseline, since)
	seedCITracked(t, h.m, h.id, ciTrackedRow{
		Run: 20, Commit: "c1", CreatedAt: baseline.Add(-90 * time.Minute),
		LastReadAt: baseline.Add(-time.Minute),
	})
	r1URL := ciRunURL(h.project, 10)
	run10 := ciFoldRun(10, "c1", "CI", 1, "completed", "failure",
		baseline.Add(-2*time.Hour), baseline.Add(-2*time.Hour), ciAt(5),
		ciFoldJob("unit", "completed", "failure", ciAt(5)))
	run10.URL = r1URL

	applyCIFoldPlan(t, h, ciFoldPlan{
		Target: "main",
		Attempts: []ciAttemptOutcome{
			ciFoldOutcome(10, 1, "c1", run10.CreatedAt, run10.StartedAt, ciAt(5),
				"failure", []string{"unit"}, r1URL, true),
		},
		SnapshotRuns: []ciRun{run10}, SnapshotComplete: true,
		CurrentRuns: []ciRun{run10},
	})
	ciAssertChanges(t, h.m, nil)
	order, deferred, err := decodeCIJudgedState(ciFoldPositions(t, h)[ciJudgedPositionKey])
	if err != nil {
		t.Fatalf("decode judged state: %v", err)
	}
	if order != nil {
		t.Errorf("judged order = %+v, want none while in-progress tracked run blocks", order)
	}
	wantDeferred := []ciJudgedDeferredAttempt{{Run: 10, Attempt: 1, Commit: "c1"}}
	if !slices.Equal(deferred, wantDeferred) {
		t.Errorf("judged deferred attempts = %+v, want %+v", deferred, wantDeferred)
	}
	if facts := h.facts(); facts.CIFailure != nil {
		t.Errorf("CIFailure = %+v, want none while in-progress tracked run blocks", facts.CIFailure)
	}
	if ids := ciHistoryTrackedIDs(t, h.m, h.id); !slices.Equal(ids, []int64{20}) {
		t.Errorf("tracked = %v, want [20]", ids)
	}
}

func TestCIHistoryTrackedPendingRealStep3Path(t *testing.T) {
	t.Parallel()

	baseline := ciAt(0)
	h := newCIHistoryFlowHarness(t, baseline, nil)
	for i := int64(1); i <= 10; i++ {
		commit := fmt.Sprintf("cOther%d", i)
		seedCITracked(t, h.m, h.id, ciTrackedRow{
			Run: i, Commit: commit, CreatedAt: baseline.Add(-3 * time.Hour),
		})
		h.setRun(ciFakeRun(i, "CI", "main", commit, "completed", "success", 1,
			baseline.Add(-3*time.Hour), baseline.Add(-3*time.Hour), baseline.Add(-2*time.Hour),
			ciRunURL(h.project, i)))
	}
	seedCITracked(t, h.m, h.id, ciTrackedRow{
		Run: 20, Commit: "c1", CreatedAt: baseline.Add(-50 * time.Minute),
	})
	run20URL := ciRunURL(h.project, 20)
	h.setRun(ciFakeRun(20, "CI2", "main", "c1", "completed", "success", 1,
		baseline.Add(-50*time.Minute), baseline.Add(-40*time.Minute), ciAt(10), run20URL))
	run100URL := ciRunURL(h.project, 100)
	h.setRun(ciFakeRun(100, "CI", "main", "c1", "completed", "failure", 1,
		baseline.Add(-time.Hour), baseline.Add(-time.Hour), ciAt(5), run100URL,
		ciFakeJob("unit", "completed", "failure", ciAt(5))))

	h.advanceTo(baseline.Add(20 * time.Second))
	h.mustRun()
	ciAssertChanges(t, h.m, nil)
	if ids := ciHistoryTrackedIDs(t, h.m, h.id); !slices.Equal(ids, []int64{20}) {
		t.Errorf("tracked after round 1 = %v, want [20]", ids)
	}
	order, deferred, err := decodeCIJudgedState(ciFoldPositions(t, h)[ciJudgedPositionKey])
	if err != nil {
		t.Fatalf("decode round 1 judged state: %v", err)
	}
	if order != nil {
		t.Errorf("round 1 judged order = %+v, want none while pending", order)
	}
	wantDeferred := []ciJudgedDeferredAttempt{{Run: 100, Attempt: 1, Commit: "c1"}}
	if !slices.Equal(deferred, wantDeferred) {
		t.Errorf("round 1 deferred attempts = %+v, want %+v", deferred, wantDeferred)
	}
	if facts := h.facts(); facts.CIFailure != nil {
		t.Errorf("CIFailure after pending round = %+v, want none", facts.CIFailure)
	}

	h.advanceTo(baseline.Add(40 * time.Second))
	h.mustRun()
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFailed, ciAt(5), TargetCIFailedData{
			Commit: "c1", Failed: []string{"unit"}, URL: run100URL,
		}),
		ciWant(ChangeTargetCIFinished, ciAt(10), TargetCIFinishedData{
			Commit: "c1", Attempt: 1, StartedAt: baseline.Add(-time.Hour), FinishedAt: ciAt(10),
		}),
	})
	if ids := ciHistoryTrackedIDs(t, h.m, h.id); len(ids) != 0 {
		t.Errorf("tracked after round 2 = %v, want none", ids)
	}
	order, deferred, err = decodeCIJudgedState(ciFoldPositions(t, h)[ciJudgedPositionKey])
	if err != nil {
		t.Fatalf("decode round 2 judged state: %v", err)
	}
	if len(deferred) != 0 {
		t.Errorf("deferred after round 2 = %+v, want none", deferred)
	}
	if order == nil || order.Commit != "c1" || order.Run != 20 || !order.CreatedAt.Equal(baseline.Add(-time.Hour)) {
		t.Errorf("judged order after round 2 = %+v, want c1 run 20 created %v", order, baseline.Add(-time.Hour))
	}
	facts := h.facts()
	if facts.CIFailure == nil || facts.CIFailure.Commit != "c1" || !facts.CIFailingSince.Equal(ciAt(5)) {
		t.Errorf("CIFailure after round 2 = %+v since %v, want c1 at %v",
			facts.CIFailure, facts.CIFailingSince, ciAt(5))
	}
}

func TestCIHistoryFoldUnreadTrackedRunBlocksPendingConclusion(t *testing.T) {
	t.Parallel()

	baseline, since := ciHistoryBaselineTimes()
	h := newCIHistoryHarness(t, baseline, since)
	created := baseline.Add(-time.Hour)
	seedCITracked(t, h.m, h.id, ciTrackedRow{
		Run: 20, Commit: "c1", CreatedAt: created.Add(30 * time.Minute),
	})
	r1URL := ciRunURL(h.project, 10)
	run10 := ciFoldRun(10, "c1", "CI", 1, "completed", "failure",
		baseline.Add(-2*time.Hour), baseline.Add(-2*time.Hour), ciAt(5),
		ciFoldJob("unit", "completed", "failure", ciAt(5)))
	run10.URL = r1URL
	run20 := ciFoldRun(20, "c1", "CI2", 1, "completed", "success",
		created, created.Add(10*time.Minute), ciAt(10))

	applyCIFoldPlan(t, h, ciFoldPlan{
		Target: "main",
		Attempts: []ciAttemptOutcome{
			ciFoldOutcome(10, 1, "c1", run10.CreatedAt, run10.StartedAt, ciAt(5),
				"failure", []string{"unit"}, r1URL, true),
		},
		SnapshotRuns: []ciRun{run10}, SnapshotComplete: true,
		CurrentRuns: []ciRun{run10},
	})
	ciAssertChanges(t, h.m, nil)

	applyCIFoldPlan(t, h, ciFoldPlan{
		Target: "main",
		Attempts: []ciAttemptOutcome{
			ciFoldOutcome(20, 1, "c1", run20.CreatedAt, run20.StartedAt, ciAt(10),
				"success", nil, run20.URL, true),
		},
		SnapshotRuns: []ciRun{run10, run20}, SnapshotComplete: true,
		CurrentRuns: []ciRun{run10, run20},
	})
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFailed, ciAt(5), TargetCIFailedData{
			Commit: "c1", Failed: []string{"unit"}, URL: r1URL,
		}),
		ciWant(ChangeTargetCIFinished, ciAt(10), TargetCIFinishedData{
			Commit: "c1", Attempt: 1, StartedAt: baseline.Add(-2 * time.Hour), FinishedAt: ciAt(10),
		}),
	})
	_, deferred, err := decodeCIJudgedState(ciFoldPositions(t, h)[ciJudgedPositionKey])
	if err != nil {
		t.Fatalf("decode judged state: %v", err)
	}
	if len(deferred) != 0 {
		t.Errorf("judged deferred attempts = %+v, want none after resolution", deferred)
	}
}
