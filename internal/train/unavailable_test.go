package train

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"gorm.io/gorm"
)

func unavailableTestRows(t *testing.T, db *gorm.DB, repo, target string) []targetUnavailableRow {
	t.Helper()
	var rows []targetUnavailableRow
	if err := db.Table("train_target_unavailable").
		Where("repo = ? AND target = ?", repo, target).
		Order("id ASC").
		Find(&rows).Error; err != nil {
		t.Fatalf("loading unavailable intervals for %s/%s: %v", repo, target, err)
	}
	for _, row := range rows {
		if row.EndedAt != nil && row.EndedAt.Before(row.StartedAt) {
			t.Errorf("unavailable interval %+v has ended_at before started_at", row)
		}
	}
	return rows
}

func unavailableTestOpenRows(t *testing.T, db *gorm.DB, repo, target string) []targetUnavailableRow {
	t.Helper()
	var out []targetUnavailableRow
	for _, row := range unavailableTestRows(t, db, repo, target) {
		if row.EndedAt == nil {
			out = append(out, row)
		}
	}
	return out
}

func unavailableTestOpenConditions(t *testing.T, db *gorm.DB, repo, target string) map[string]targetUnavailableRow {
	t.Helper()
	out := make(map[string]targetUnavailableRow)
	for _, row := range unavailableTestOpenRows(t, db, repo, target) {
		if _, duplicate := out[row.Condition]; duplicate {
			t.Errorf("duplicate open interval for condition %s", row.Condition)
		}
		out[row.Condition] = row
	}
	return out
}

func unavailableTestSetWi1Clock(clk *wi1TestClock, at time.Time) {
	clk.mu.Lock()
	clk.now = at.UTC()
	clk.mu.Unlock()
}

func unavailableTestSetEngineClock(clk *engineTestClock, at time.Time) {
	clk.mu.Lock()
	clk.now = at.UTC()
	clk.mu.Unlock()
}

func unavailableTestOpenAllThree(t *testing.T, env *breakageTestEnv) (brokenAt, pausedAt, fullAt time.Time) {
	t.Helper()
	ctx := context.Background()
	env.seedBaselineTarget("main", "head-1", tickTestBase.Add(-time.Hour))
	env.seedPushFailure("head-1", "TestTarget", 900, 77)
	if err := env.stageBreakage(ctx); err != nil {
		t.Fatalf("stageBreakage: %v", err)
	}
	brokenAt = env.clk.Now()

	env.clk.Advance(time.Minute)
	if _, err := env.svc.Pause(ctx, PauseRequest{Target: "main", Reason: "incident", RequestedBy: "op"}); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	pausedAt = env.clk.Now()

	env.clk.Advance(time.Minute)
	env.svc.cfg.TrainCapacity = 1
	env.seedSegment("main", "train/main/open", "head-1", "head-open", "accepted", nil)
	actor := env.ensureActor("main")
	if err := actor.recheckStartupCapacity(ctx); err != nil {
		t.Fatalf("recheckStartupCapacity: %v", err)
	}
	fullAt = env.clk.Now()
	return brokenAt, pausedAt, fullAt
}

// TestTargetUnavailableBrokenPausedAndFullTransitions checks condition
// intervals open and close with real breakage, pause and capacity transitions.
func TestTargetUnavailableBrokenPausedAndFullTransitions(t *testing.T) {
	t.Run("broken and paused overlap and close independently", func(t *testing.T) {
		env := newBreakageTestEnv(t)
		ctx := context.Background()
		env.seedBaselineTarget("main", "head-1", tickTestBase.Add(-time.Hour))
		env.seedPushFailure("head-1", "TestTarget", 900, 77)
		if err := env.stageBreakage(ctx); err != nil {
			t.Fatalf("stageBreakage: %v", err)
		}
		brokenAt := tickTestBase
		open := unavailableTestOpenConditions(t, env.db, env.repo, "main")
		if len(open) != 1 || open["broken"].StartedAt.UTC() != brokenAt.UTC() {
			t.Fatalf("open conditions after breakage = %+v, want broken at %v", open, brokenAt)
		}
		events := env.events("main")
		if len(events) != 1 || events[0].Type != "target_breakage_opened" || !events[0].At.Equal(brokenAt) {
			t.Fatalf("events after breakage = %+v, want opened at %v", events, brokenAt)
		}

		env.clk.Advance(5 * time.Minute)
		pausedAt := env.clk.Now()
		if _, err := env.svc.Pause(ctx, PauseRequest{Target: "main", Reason: "incident", RequestedBy: "op"}); err != nil {
			t.Fatalf("Pause: %v", err)
		}
		open = unavailableTestOpenConditions(t, env.db, env.repo, "main")
		if len(open) != 2 || open["broken"].StartedAt.UTC() != brokenAt.UTC() || open["paused"].StartedAt.UTC() != pausedAt.UTC() {
			t.Fatalf("open conditions after pause = %+v, want broken at %v paused at %v", open, brokenAt, pausedAt)
		}

		env.clk.Advance(time.Minute)
		if _, err := env.svc.Pause(ctx, PauseRequest{Target: "main", Reason: "again", RequestedBy: "op"}); err != nil {
			t.Fatalf("idempotent Pause: %v", err)
		}
		if rows := unavailableTestRows(t, env.db, env.repo, "main"); len(rows) != 2 {
			t.Fatalf("rows after idempotent pause = %d, want 2", len(rows))
		}

		env.clk.Advance(2 * time.Minute)
		env.bgh.setJobLog(77, "--- FAIL: TestRefresh (0.01s)\n")
		if err := env.stageBreakage(ctx); err != nil {
			t.Fatalf("refreshing breakage: %v", err)
		}
		open = unavailableTestOpenConditions(t, env.db, env.repo, "main")
		if len(open) != 2 || open["broken"].StartedAt.UTC() != brokenAt.UTC() || open["paused"].StartedAt.UTC() != pausedAt.UTC() {
			t.Fatalf("open conditions after breakage refresh = %+v, want unchanged starts", open)
		}

		env.clk.Advance(3 * time.Minute)
		resumedAt := env.clk.Now()
		if _, err := env.svc.Resume(ctx, ResumeRequest{Target: "main", Reason: "resolved", RequestedBy: "op"}); err != nil {
			t.Fatalf("Resume: %v", err)
		}
		open = unavailableTestOpenConditions(t, env.db, env.repo, "main")
		if len(open) != 1 || open["broken"].StartedAt.UTC() != brokenAt.UTC() {
			t.Fatalf("open conditions after resume = %+v, want only broken still open", open)
		}
		rows := unavailableTestRows(t, env.db, env.repo, "main")
		if len(rows) != 2 {
			t.Fatalf("rows after resume = %d, want 2", len(rows))
		}
		var pausedRow targetUnavailableRow
		for _, row := range rows {
			if row.Condition == "paused" {
				pausedRow = row
			}
		}
		if pausedRow.EndedAt == nil || !pausedRow.EndedAt.Equal(resumedAt) {
			t.Errorf("paused interval ended_at = %v, want %v", pausedRow.EndedAt, resumedAt)
		}

		env.clk.Advance(4 * time.Minute)
		closedAt := env.clk.Now()
		row := env.loadTarget("main")
		fixID := int64(9)
		row.TargetHead = "head-2"
		row.NextBase = "head-2"
		row.LastLandedHead = "head-2"
		row.FixSegmentID = &fixID
		if err := env.svc.store.updateTarget(env.db, row); err != nil {
			t.Fatalf("advancing target head for fix: %v", err)
		}
		env.seedHealthyChecks("head-2")
		if err := env.stageBreakage(ctx); err != nil {
			t.Fatalf("closing breakage: %v", err)
		}
		rows = unavailableTestRows(t, env.db, env.repo, "main")
		if len(rows) != 2 {
			t.Fatalf("rows after breakage close = %d, want 2", len(rows))
		}
		for _, row := range rows {
			if row.Condition != "broken" {
				continue
			}
			if row.EndedAt == nil || !row.EndedAt.Equal(closedAt) {
				t.Errorf("broken interval ended_at = %v, want %v", row.EndedAt, closedAt)
			}
		}
		if open := unavailableTestOpenRows(t, env.db, env.repo, "main"); len(open) != 0 {
			t.Errorf("open intervals after breakage close = %+v, want none", open)
		}
	})

	t.Run("submit fills capacity and landing releases it", func(t *testing.T) {
		cfg := submitTestConfig()
		cfg.TrainCapacity = 1
		env := newSubmitTestService(t, submitTestServiceOptions{cfg: cfg})
		base := submitTestSHA('1')
		head := submitTestSHA('2')
		env.gh.setBranch("main", base)
		env.gh.setBranch("train/main/1", head)
		submitRegisterTarget(t, env, "main", base)
		repo := env.svc.repoKey()
		if _, err := env.svc.Submit(context.Background(), SubmitRequest{
			Target: "main", Branch: "train/main/1", Head: head, Base: base, RequestedBy: "dev",
		}); err != nil {
			t.Fatalf("Submit: %v", err)
		}
		open := unavailableTestOpenConditions(t, env.db, repo, "main")
		if len(open) != 1 || open["full"].StartedAt.UTC() != submitTestTime.UTC() {
			t.Fatalf("open conditions after submit = %+v, want full at %v", open, submitTestTime)
		}
		rows := capacityEventRows(t, env.db, repo, "main")
		if len(rows) != 1 || rows[0].Type != eventTypeSegmentAccepted || !rows[0].At.Equal(submitTestTime) {
			t.Fatalf("submit events = %+v, want segment_accepted at %v", rows, submitTestTime)
		}
		if available := capacityAvailableRows(t, env.db, repo, "main"); len(available) != 0 {
			t.Errorf("target_capacity_available rows = %+v, want none", available)
		}
	})

	t.Run("landing fills then releases capacity", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.svc.cfg.TrainCapacity = 1
		env.seedBaselineTarget("main", "base-0", tickTestBase.Add(-time.Hour))
		env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		env.seedSegment("main", "train/main/2", "head-1", "head-2", "passed", nil)
		actor := env.ensureActor("main")
		capacityLand(t, actor)
		open := unavailableTestOpenConditions(t, env.db, env.repo, "main")
		if len(open) != 1 || open["full"].StartedAt.UTC() != tickTestBase.UTC() {
			t.Fatalf("open conditions after first landing = %+v, want full at %v", open, tickTestBase)
		}
		env.clk.Advance(5 * time.Minute)
		releasedAt := env.clk.Now()
		capacityLand(t, actor)
		rows := unavailableTestRows(t, env.db, env.repo, "main")
		if len(rows) != 1 || rows[0].Condition != "full" || rows[0].EndedAt == nil || !rows[0].EndedAt.Equal(releasedAt) {
			t.Fatalf("full interval after second landing = %+v, want ended at %v", rows, releasedAt)
		}
	})

	t.Run("voiding the last open segment releases capacity", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.svc.cfg.TrainCapacity = 1
		env.seedBaselineTarget("main", "base-0", tickTestBase.Add(-time.Hour))
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "accepted", nil)
		actor := env.ensureActor("main")
		if err := actor.recheckStartupCapacity(context.Background()); err != nil {
			t.Fatalf("recheckStartupCapacity: %v", err)
		}
		open := unavailableTestOpenConditions(t, env.db, env.repo, "main")
		if len(open) != 1 || open["full"].StartedAt.UTC() != tickTestBase.UTC() {
			t.Fatalf("open conditions after capacity recheck = %+v, want full at %v", open, tickTestBase)
		}
		env.clk.Advance(6 * time.Minute)
		voidedAt := env.clk.Now()
		env.gh.setBranch(seg.Branch, "moved-head")
		if _, hookErr, err := actor.tickBranchHeads(context.Background(), env.gh, "base-0", voidedAt); err != nil {
			t.Fatalf("tickBranchHeads: %v", err)
		} else if hookErr != nil {
			t.Fatalf("tickBranchHeads hookErr: %v", hookErr)
		}
		rows := unavailableTestRows(t, env.db, env.repo, "main")
		if len(rows) != 1 || rows[0].Condition != "full" || rows[0].EndedAt == nil || !rows[0].EndedAt.Equal(voidedAt) {
			t.Fatalf("full interval after void = %+v, want ended at %v", rows, voidedAt)
		}
	})

	t.Run("cancelling the last open segment releases capacity", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.svc.cfg.TrainCapacity = 1
		env.seedBaselineTarget("main", "base-0", tickTestBase.Add(-time.Hour))
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "accepted", nil)
		actor := env.ensureActor("main")
		if err := actor.recheckStartupCapacity(context.Background()); err != nil {
			t.Fatalf("recheckStartupCapacity: %v", err)
		}
		env.clk.Advance(6 * time.Minute)
		cancelledAt := env.clk.Now()
		if _, err := env.svc.Cancel(context.Background(), CancelRequest{ID: seg.ID, RequestedBy: "op"}); err != nil {
			t.Fatalf("Cancel: %v", err)
		}
		rows := unavailableTestRows(t, env.db, env.repo, "main")
		if len(rows) != 1 || rows[0].Condition != "full" || rows[0].EndedAt == nil || !rows[0].EndedAt.Equal(cancelledAt) {
			t.Fatalf("full interval after cancel = %+v, want ended at %v", rows, cancelledAt)
		}
	})

	t.Run("startup capacity recheck opens, stays idempotent and closes", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.svc.cfg.TrainCapacity = 1
		capacityDisableTicks(t, env.svc)
		env.seedBaselineTarget("main", "head-main", tickTestBase.Add(-time.Hour))
		env.seedSegment("main", "train/main/1", "head-main", "head-1", "accepted", nil)
		env.seedSegment("main", "train/main/2", "head-1", "head-2", "accepted", nil)

		capacityStart(t, env.svc)
		open := unavailableTestOpenConditions(t, env.db, env.repo, "main")
		if len(open) != 1 || open["full"].StartedAt.UTC() != tickTestBase.UTC() {
			t.Fatalf("open conditions after lowered capacity start = %+v, want full at %v", open, tickTestBase)
		}
		capacityStop(t, env.svc)
		env.clk.Advance(10 * time.Minute)
		capacityStart(t, env.svc)
		rows := unavailableTestRows(t, env.db, env.repo, "main")
		if len(rows) != 1 || rows[0].EndedAt != nil || rows[0].StartedAt.UTC() != tickTestBase.UTC() {
			t.Fatalf("full interval after unchanged restart = %+v, want one open row from %v", rows, tickTestBase)
		}
		capacityStop(t, env.svc)

		env.clk.Advance(5 * time.Minute)
		closedAt := env.clk.Now()
		env.svc.cfg.TrainCapacity = 5
		capacityStart(t, env.svc)
		rows = unavailableTestRows(t, env.db, env.repo, "main")
		if len(rows) != 1 || rows[0].EndedAt == nil || !rows[0].EndedAt.Equal(closedAt) {
			t.Fatalf("full interval after higher capacity start = %+v, want ended at %v", rows, closedAt)
		}
	})
}

// TestTargetUnavailableInvalidTarget checks invalidation and re-registration
// close and reopen intervals without attributing the invalid period.
func TestTargetUnavailableInvalidTarget(t *testing.T) {
	t.Run("tick target_missing closes all and re-registration starts new open rows", func(t *testing.T) {
		env := newBreakageTestEnv(t)
		ctx := context.Background()
		brokenAt, pausedAt, fullAt := unavailableTestOpenAllThree(t, env)
		open := unavailableTestOpenConditions(t, env.db, env.repo, "main")
		if len(open) != 3 {
			t.Fatalf("open conditions = %+v, want 3", open)
		}
		if open["broken"].StartedAt.UTC() != brokenAt.UTC() ||
			open["paused"].StartedAt.UTC() != pausedAt.UTC() ||
			open["full"].StartedAt.UTC() != fullAt.UTC() {
			t.Errorf("open interval starts = broken %v paused %v full %v, want %v/%v/%v",
				open["broken"].StartedAt, open["paused"].StartedAt, open["full"].StartedAt,
				brokenAt, pausedAt, fullAt)
		}

		env.clk.Advance(3 * time.Minute)
		invalidAt := env.clk.Now()
		env.bgh.removeBranch("main")
		if err := env.svc.TickNow(ctx, "main"); err != nil {
			t.Fatalf("TickNow target_missing: %v", err)
		}
		target := env.loadTarget("main")
		if target.InvalidAt == nil || !target.InvalidAt.Equal(invalidAt) {
			t.Fatalf("invalid_at = %v, want %v", target.InvalidAt, invalidAt)
		}
		if target.AtCapacity {
			t.Error("invalid target at_capacity = true, want false")
		}
		rows := unavailableTestRows(t, env.db, env.repo, "main")
		if len(rows) != 3 {
			t.Fatalf("rows after invalidation = %d, want 3", len(rows))
		}
		for _, row := range rows {
			if row.EndedAt == nil || !row.EndedAt.Equal(invalidAt) {
				t.Errorf("row %+v ended_at = %v, want %v", row, row.EndedAt, invalidAt)
			}
		}
		sawMissing := false
		for _, ev := range env.events("main") {
			if ev.Type == "target_missing" {
				sawMissing = true
				if !ev.At.Equal(invalidAt) {
					t.Errorf("target_missing at = %v, want %v", ev.At, invalidAt)
				}
			}
		}
		if !sawMissing {
			t.Fatal("events lack target_missing")
		}

		env.clk.Advance(2 * time.Minute)
		if err := env.svc.TickNow(ctx, "main"); err != nil {
			t.Fatalf("TickNow while invalid: %v", err)
		}
		if _, perr := env.svc.actorFor(ctx, "main", targetAutoRegister); perr == nil {
			t.Fatal("actorFor while branch missing succeeded")
		}
		if _, perr := env.svc.actorFor(ctx, "main", targetExistingOnly); perr == nil {
			t.Fatal("actorFor existingOnly on invalid target succeeded")
		}
		if invalidRows := unavailableTestRows(t, env.db, env.repo, "main"); len(invalidRows) != 3 {
			t.Fatalf("rows while invalid = %d, want 3", len(invalidRows))
		}
		if open := unavailableTestOpenRows(t, env.db, env.repo, "main"); len(open) != 0 {
			t.Fatalf("open rows while invalid = %+v, want none", open)
		}

		env.clk.Advance(5 * time.Minute)
		returnedAt := env.clk.Now()
		env.bgh.setBranch("main", "new-head")
		actor, perr := env.svc.actorFor(ctx, "main", targetAutoRegister)
		if perr != nil || actor == nil {
			t.Fatalf("re-registering target = actor %v err %v", actor, perr)
		}
		open = unavailableTestOpenConditions(t, env.db, env.repo, "main")
		if len(open) != 2 {
			t.Fatalf("open conditions after re-registration = %+v, want broken and paused", open)
		}
		for _, condition := range []string{"broken", "paused"} {
			row, ok := open[condition]
			if !ok || row.StartedAt.UTC() != returnedAt.UTC() {
				t.Errorf("%s open interval after re-registration = %+v, want start %v", condition, row, returnedAt)
			}
		}
		if _, ok := open["full"]; ok {
			t.Errorf("full interval reopened after invalidation: %+v", open["full"])
		}
		rows = unavailableTestRows(t, env.db, env.repo, "main")
		if len(rows) != 5 {
			t.Fatalf("rows after re-registration = %d, want 3 closed plus 2 open", len(rows))
		}
		for _, row := range rows[:3] {
			if row.EndedAt == nil || !row.EndedAt.Equal(invalidAt) {
				t.Errorf("old interval %+v changed after re-registration", row)
			}
		}
		if _, err := env.svc.Pause(ctx, PauseRequest{Target: "main", Reason: "still paused", RequestedBy: "op"}); err != nil {
			t.Fatalf("idempotent Pause after re-registration: %v", err)
		}
		if rows := unavailableTestRows(t, env.db, env.repo, "main"); len(rows) != 5 {
			t.Errorf("rows after idempotent pause following re-registration = %d, want 5", len(rows))
		}
	})

	t.Run("registration missing closes all at invalid_at", func(t *testing.T) {
		env := newBreakageTestEnv(t)
		ctx := context.Background()
		_, _, _ = unavailableTestOpenAllThree(t, env)
		row := env.loadTarget("main")
		row.TargetHead = ""
		row.NextBase = ""
		row.LastLandedHead = ""
		if err := env.svc.store.updateTarget(env.db, row); err != nil {
			t.Fatalf("clearing baseline for registration path: %v", err)
		}
		env.clk.Advance(3 * time.Minute)
		invalidAt := env.clk.Now()
		env.bgh.removeBranch("main")
		if _, perr := env.svc.actorFor(ctx, "main", targetAutoRegister); perr == nil {
			t.Fatal("actorFor on missing branch succeeded")
		}
		target := env.loadTarget("main")
		if target.InvalidAt == nil || !target.InvalidAt.Equal(invalidAt) {
			t.Fatalf("invalid_at = %v, want %v", target.InvalidAt, invalidAt)
		}
		rows := unavailableTestRows(t, env.db, env.repo, "main")
		if len(rows) != 3 {
			t.Fatalf("rows after registration missing = %d, want 3", len(rows))
		}
		for _, row := range rows {
			if row.EndedAt == nil || !row.EndedAt.Equal(invalidAt) {
				t.Errorf("row %+v ended_at = %v, want %v", row, row.EndedAt, invalidAt)
			}
		}
	})

	t.Run("unregistered and failed registration write no intervals", func(t *testing.T) {
		env := newTickTestEnv(t)
		ctx := context.Background()
		env.seedBaselineTarget("main", "head-main", tickTestBase.Add(-time.Hour))
		env.svc.cfg.MaxTargets = 1
		env.gh.setBranch("release", "head-release")
		if _, perr := env.svc.actorFor(ctx, "release", targetAutoRegister); perr == nil {
			t.Fatal("actorFor at max targets succeeded")
		}
		if rows := unavailableTestRows(t, env.db, env.repo, "release"); len(rows) != 0 {
			t.Errorf("release intervals = %+v, want none", rows)
		}
		env.svc.cfg.MaxTargets = 10
		if _, perr := env.svc.actorFor(ctx, "other", targetAutoRegister); perr == nil {
			t.Fatal("actorFor missing unregistered branch succeeded")
		}
		if rows := unavailableTestRows(t, env.db, env.repo, "other"); len(rows) != 0 {
			t.Errorf("other intervals = %+v, want none", rows)
		}
	})
}

// TestTargetUnavailableAtomicity checks interval write failures roll back the
// target state, events and interval table together.
func TestTargetUnavailableAtomicity(t *testing.T) {
	t.Run("pause insert and resume update failures roll back", func(t *testing.T) {
		env := wi1NewEnv(t, nil)
		env.start()
		ctx := context.Background()
		wi1SetBaseline(t, env, "main", "head-0", env.now())
		before := wi1LoadTarget(t, env, "main")

		if err := env.db.Exec(`CREATE TRIGGER unavailable_test_fail_insert BEFORE INSERT ON train_target_unavailable
			BEGIN SELECT RAISE(ABORT, 'unavailable insert failed'); END;`).Error; err != nil {
			t.Fatalf("creating insert failure trigger: %v", err)
		}
		if _, err := env.svc.Pause(ctx, PauseRequest{Target: "main", Reason: "r", RequestedBy: "op"}); err == nil {
			t.Fatal("Pause succeeded despite unavailable insert failure")
		}
		after := wi1LoadTarget(t, env, "main")
		if after.Paused || after.PausedSince != nil || after.PausedReason != "" || !after.Updated.Equal(before.Updated) {
			t.Errorf("failed Pause left target state %+v, want unchanged %+v", after, before)
		}
		if events := wi1Events(t, env, "main"); len(events) != 0 {
			t.Errorf("events after failed Pause = %+v, want none", events)
		}
		if rows := unavailableTestRows(t, env.db, env.repo, "main"); len(rows) != 0 {
			t.Errorf("intervals after failed Pause = %+v, want none", rows)
		}
		if err := env.db.Exec(`DROP TRIGGER unavailable_test_fail_insert`).Error; err != nil {
			t.Fatalf("dropping insert failure trigger: %v", err)
		}

		pausedAt := env.now()
		if _, err := env.svc.Pause(ctx, PauseRequest{Target: "main", Reason: "r", RequestedBy: "op"}); err != nil {
			t.Fatalf("Pause after removing failure: %v", err)
		}
		open := unavailableTestOpenConditions(t, env.db, env.repo, "main")
		if len(open) != 1 || open["paused"].StartedAt.UTC() != pausedAt.UTC() {
			t.Fatalf("open intervals after Pause = %+v, want paused at %v", open, pausedAt)
		}
		eventsBeforeFailure := wi1Events(t, env, "main")

		if err := env.db.Exec(`CREATE TRIGGER unavailable_test_fail_update BEFORE UPDATE ON train_target_unavailable
			BEGIN SELECT RAISE(ABORT, 'unavailable update failed'); END;`).Error; err != nil {
			t.Fatalf("creating update failure trigger: %v", err)
		}
		env.clk.Advance(time.Minute)
		if _, err := env.svc.Resume(ctx, ResumeRequest{Target: "main", Reason: "r", RequestedBy: "op"}); err == nil {
			t.Fatal("Resume succeeded despite unavailable update failure")
		}
		stillPaused := wi1LoadTarget(t, env, "main")
		if !stillPaused.Paused || stillPaused.PausedSince == nil || !stillPaused.PausedSince.Equal(pausedAt) {
			t.Errorf("failed Resume changed target %+v, want still paused since %v", stillPaused, pausedAt)
		}
		if events := wi1Events(t, env, "main"); len(events) != len(eventsBeforeFailure) {
			t.Errorf("events after failed Resume = %d, want %d", len(events), len(eventsBeforeFailure))
		}
		open = unavailableTestOpenConditions(t, env.db, env.repo, "main")
		if len(open) != 1 || open["paused"].StartedAt.UTC() != pausedAt.UTC() {
			t.Errorf("intervals after failed Resume = %+v, want paused still open from %v", open, pausedAt)
		}
		if err := env.db.Exec(`DROP TRIGGER unavailable_test_fail_update`).Error; err != nil {
			t.Fatalf("dropping update failure trigger: %v", err)
		}

		resumedAt := env.now()
		if _, err := env.svc.Resume(ctx, ResumeRequest{Target: "main", Reason: "r", RequestedBy: "op"}); err != nil {
			t.Fatalf("Resume after removing failure: %v", err)
		}
		rows := unavailableTestRows(t, env.db, env.repo, "main")
		if len(rows) != 1 || rows[0].EndedAt == nil || !rows[0].EndedAt.Equal(resumedAt) {
			t.Fatalf("interval after successful Resume = %+v, want ended at %v", rows, resumedAt)
		}
		if events := wi1Events(t, env, "main"); len(events) != len(eventsBeforeFailure)+1 {
			t.Errorf("events after successful Resume = %d, want %d", len(events), len(eventsBeforeFailure)+1)
		}
	})

	t.Run("breakage insert failure rolls back breakage", func(t *testing.T) {
		env := newBreakageTestEnv(t)
		ctx := context.Background()
		env.seedBaselineTarget("main", "head-1", tickTestBase.Add(-time.Hour))
		env.seedPushFailure("head-1", "TestTarget", 900, 77)
		if err := env.db.Exec(`CREATE TRIGGER unavailable_test_fail_insert BEFORE INSERT ON train_target_unavailable
			BEGIN SELECT RAISE(ABORT, 'unavailable insert failed'); END;`).Error; err != nil {
			t.Fatalf("creating insert failure trigger: %v", err)
		}
		if err := env.stageBreakage(ctx); err == nil {
			t.Fatal("stageBreakage succeeded despite unavailable insert failure")
		}
		target := env.loadTarget("main")
		if target.BrokenAt != nil || target.BrokenHead != "" || target.BrokenDetail != "" {
			t.Errorf("failed breakage left target %+v, want unbroken", target)
		}
		if events := env.events("main"); len(events) != 0 {
			t.Errorf("events after failed breakage = %+v, want none", events)
		}
		if rows := unavailableTestRows(t, env.db, env.repo, "main"); len(rows) != 0 {
			t.Errorf("intervals after failed breakage = %+v, want none", rows)
		}
		if err := env.db.Exec(`DROP TRIGGER unavailable_test_fail_insert`).Error; err != nil {
			t.Fatalf("dropping insert failure trigger: %v", err)
		}
		if err := env.stageBreakage(ctx); err != nil {
			t.Fatalf("stageBreakage after removing failure: %v", err)
		}
		open := unavailableTestOpenConditions(t, env.db, env.repo, "main")
		if len(open) != 1 || open["broken"].StartedAt.UTC() != tickTestBase.UTC() {
			t.Fatalf("open intervals after breakage retry = %+v, want broken at %v", open, tickTestBase)
		}
	})

	t.Run("capacity insert failure rolls back submit", func(t *testing.T) {
		cfg := submitTestConfig()
		cfg.TrainCapacity = 1
		env := newSubmitTestService(t, submitTestServiceOptions{cfg: cfg})
		base := submitTestSHA('1')
		head := submitTestSHA('2')
		env.gh.setBranch("main", base)
		env.gh.setBranch("train/main/1", head)
		submitRegisterTarget(t, env, "main", base)
		repo := env.svc.repoKey()
		req := SubmitRequest{Target: "main", Branch: "train/main/1", Head: head, Base: base, RequestedBy: "dev"}
		if err := env.db.Exec(`CREATE TRIGGER unavailable_test_fail_insert BEFORE INSERT ON train_target_unavailable
			BEGIN SELECT RAISE(ABORT, 'unavailable insert failed'); END;`).Error; err != nil {
			t.Fatalf("creating insert failure trigger: %v", err)
		}
		if _, err := env.svc.Submit(context.Background(), req); err == nil {
			t.Fatal("Submit succeeded despite unavailable insert failure")
		}
		target, found, err := env.svc.store.targetByKey(env.db, repo, "main")
		if err != nil || !found {
			t.Fatalf("loading target: found=%v err=%v", found, err)
		}
		if target.AtCapacity {
			t.Error("failed Submit left target at_capacity = true, want false")
		}
		var segments int64
		if err := env.db.Table("train_segments").Where("repo = ? AND target = ?", repo, "main").Count(&segments).Error; err != nil {
			t.Fatalf("counting segments: %v", err)
		}
		if segments != 0 {
			t.Errorf("segments after failed Submit = %d, want 0", segments)
		}
		if events := capacityEventRows(t, env.db, repo, "main"); len(events) != 0 {
			t.Errorf("events after failed Submit = %+v, want none", events)
		}
		if rows := unavailableTestRows(t, env.db, repo, "main"); len(rows) != 0 {
			t.Errorf("intervals after failed Submit = %+v, want none", rows)
		}
		if err := env.db.Exec(`DROP TRIGGER unavailable_test_fail_insert`).Error; err != nil {
			t.Fatalf("dropping insert failure trigger: %v", err)
		}
		if _, err := env.svc.Submit(context.Background(), req); err != nil {
			t.Fatalf("Submit after removing failure: %v", err)
		}
		open := unavailableTestOpenConditions(t, env.db, repo, "main")
		if len(open) != 1 || open["full"].StartedAt.UTC() != submitTestTime.UTC() {
			t.Fatalf("open intervals after submit retry = %+v, want full at %v", open, submitTestTime)
		}
	})
}

// TestTargetUnavailableClockRollback clamps a close earlier than its start to
// zero length and allows an independent reopen.
func TestTargetUnavailableClockRollback(t *testing.T) {
	env := wi1NewEnv(t, nil)
	env.start()
	ctx := context.Background()
	wi1SetBaseline(t, env, "main", "head-0", env.now())
	openedAt := env.now()
	if _, err := env.svc.Pause(ctx, PauseRequest{Target: "main", Reason: "r", RequestedBy: "op"}); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	unavailableTestSetWi1Clock(env.clk, openedAt.Add(-5*time.Minute))
	if _, err := env.svc.Resume(ctx, ResumeRequest{Target: "main", Reason: "r", RequestedBy: "op"}); err != nil {
		t.Fatalf("Resume with rolled back clock: %v", err)
	}
	rows := unavailableTestRows(t, env.db, env.repo, "main")
	if len(rows) != 1 || rows[0].EndedAt == nil || !rows[0].EndedAt.Equal(openedAt) || !rows[0].StartedAt.Equal(openedAt) {
		t.Fatalf("rolled back interval = %+v, want zero length at %v", rows, openedAt)
	}
	reopenedAt := openedAt.Add(10 * time.Minute)
	unavailableTestSetWi1Clock(env.clk, reopenedAt)
	if _, err := env.svc.Pause(ctx, PauseRequest{Target: "main", Reason: "r", RequestedBy: "op"}); err != nil {
		t.Fatalf("second Pause: %v", err)
	}
	rows = unavailableTestRows(t, env.db, env.repo, "main")
	if len(rows) != 2 {
		t.Fatalf("rows after reopen = %d, want 2", len(rows))
	}
	if rows[1].EndedAt != nil || !rows[1].StartedAt.Equal(reopenedAt) {
		t.Errorf("reopened interval = %+v, want open at %v", rows[1], reopenedAt)
	}
}

// TestTargetUnavailableRestartAndCleanup checks intervals survive restart and
// retention cleanup while runtime start does not duplicate open rows.
func TestTargetUnavailableRestartAndCleanup(t *testing.T) {
	t.Run("restart preserves intervals and does not duplicate open rows", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "state.db")
		db, closeFirst := openTrainMigrationsAt(t, path)
		clk := newEngineTestClock()
		gh := newEngineTestGitHub(map[string]string{"main": "head-main"})
		svc := engineTestNewServiceWithSeams(t, engineTestProject(), engineTestConfig(), db, &engineTestExternal{}, gh, clk, engineTestDefaultSeams())
		engineTestStart(t, svc)
		ctx := context.Background()
		openedAt := clk.Now()
		if _, err := svc.Pause(ctx, PauseRequest{Target: "main", Reason: "r", RequestedBy: "op"}); err != nil {
			t.Fatalf("Pause: %v", err)
		}
		unavailableTestSetEngineClock(clk, openedAt.Add(5*time.Minute))
		closedAt := clk.Now()
		if _, err := svc.Resume(ctx, ResumeRequest{Target: "main", Reason: "r", RequestedBy: "op"}); err != nil {
			t.Fatalf("Resume: %v", err)
		}
		reopenedAt := openedAt.Add(7 * time.Minute)
		unavailableTestSetEngineClock(clk, reopenedAt)
		if _, err := svc.Pause(ctx, PauseRequest{Target: "main", Reason: "r", RequestedBy: "op"}); err != nil {
			t.Fatalf("second Pause: %v", err)
		}
		stopCtx, cancel := context.WithTimeout(ctx, engineTestHang)
		if err := svc.Stop(stopCtx); err != nil {
			cancel()
			t.Fatalf("Stop first service: %v", err)
		}
		cancel()
		closeFirst()

		db2, _ := openTrainMigrationsAt(t, path)
		clk2 := newEngineTestClock()
		unavailableTestSetEngineClock(clk2, reopenedAt.Add(2*time.Minute))
		svc2 := engineTestNewServiceWithSeams(t, engineTestProject(), engineTestConfig(), db2, &engineTestExternal{},
			newEngineTestGitHub(map[string]string{"main": "head-main"}), clk2, engineTestDefaultSeams())
		engineTestStart(t, svc2)
		repo := svc2.repoKey()
		rows := unavailableTestRows(t, db2, repo, "main")
		if len(rows) != 2 {
			t.Fatalf("rows after restart = %d, want 2", len(rows))
		}
		if rows[0].EndedAt == nil || !rows[0].StartedAt.Equal(openedAt) || !rows[0].EndedAt.Equal(closedAt) {
			t.Errorf("closed interval after restart = %+v, want %v..%v", rows[0], openedAt, closedAt)
		}
		if rows[1].EndedAt != nil || !rows[1].StartedAt.Equal(reopenedAt) {
			t.Errorf("open interval after restart = %+v, want open from %v", rows[1], reopenedAt)
		}
		if open := unavailableTestOpenRows(t, db2, repo, "main"); len(open) != 1 {
			t.Fatalf("open intervals after restart = %+v, want 1", open)
		}
		secondClosedAt := clk2.Now()
		if _, err := svc2.Resume(ctx, ResumeRequest{Target: "main", Reason: "r", RequestedBy: "op"}); err != nil {
			t.Fatalf("Resume after restart: %v", err)
		}
		rows = unavailableTestRows(t, db2, repo, "main")
		if len(rows) != 2 || rows[1].EndedAt == nil || !rows[1].EndedAt.Equal(secondClosedAt) {
			t.Fatalf("intervals after restart resume = %+v, want second ended at %v", rows, secondClosedAt)
		}
	})

	t.Run("cleanup removes expired events but keeps intervals", func(t *testing.T) {
		env := newCleanupTestEnv(t, func(cfg *Config) {
			cfg.HistoryRetention = 30 * 24 * time.Hour
			cfg.EventRetention = 45 * 24 * time.Hour
			cfg.CleanupInterval = time.Hour
		})
		repo := env.svc.repoKey()
		old := env.clk.Now()
		storeTestSeedTarget(t, env.db, env.svc.store, repo, "main")
		storeTestAppend(t, env.db, env.svc.store, repo, "main",
			cleanupTestEventDraft(old.Add(-2*time.Hour), "old"))
		openStart := old.Add(-3 * time.Hour)
		if err := env.svc.store.openTargetUnavailableTx(env.db, repo, "main", targetUnavailableBroken, openStart); err != nil {
			t.Fatalf("seeding open interval: %v", err)
		}
		closedStart := old.Add(-4 * time.Hour)
		closedEnd := old.Add(-3 * time.Hour)
		if err := env.svc.store.openTargetUnavailableTx(env.db, repo, "main", targetUnavailablePaused, closedStart); err != nil {
			t.Fatalf("seeding closed interval open: %v", err)
		}
		if err := env.svc.store.closeTargetUnavailableTx(env.db, repo, "main", targetUnavailablePaused, closedEnd); err != nil {
			t.Fatalf("seeding closed interval close: %v", err)
		}

		env.clk.Advance(60 * 24 * time.Hour)
		loop := newCleanupLoop(env.svc)
		stats, err := loop.runRound(context.Background())
		if err != nil {
			t.Fatalf("cleanup round: %v", err)
		}
		if stats.events == 0 {
			t.Fatal("cleanup deleted no expired events")
		}
		rows := unavailableTestRows(t, env.db, repo, "main")
		if len(rows) != 2 {
			t.Fatalf("intervals after cleanup = %+v, want 2 preserved", rows)
		}
		if rows[0].Condition != "broken" || rows[0].EndedAt != nil || !rows[0].StartedAt.Equal(openStart) {
			t.Errorf("open interval after cleanup = %+v", rows[0])
		}
		if rows[1].Condition != "paused" || rows[1].EndedAt == nil || !rows[1].StartedAt.Equal(closedStart) || !rows[1].EndedAt.Equal(closedEnd) {
			t.Errorf("closed interval after cleanup = %+v", rows[1])
		}
	})
}
