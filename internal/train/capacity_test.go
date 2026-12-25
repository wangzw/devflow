package train

import (
	"context"
	"encoding/json"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/vislake/speed/pkg/db/sqlite"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
)

func capacityEventRows(t *testing.T, db *gorm.DB, repo, target string) []eventRow {
	t.Helper()
	var rows []eventRow
	if err := db.Table("train_events").
		Where("repo = ? AND target = ?", repo, target).
		Order("id ASC").
		Find(&rows).Error; err != nil {
		t.Fatalf("loading events for %s/%s: %v", repo, target, err)
	}
	return rows
}

func capacityAvailableRows(t *testing.T, db *gorm.DB, repo, target string) []eventRow {
	t.Helper()
	var out []eventRow
	for _, row := range capacityEventRows(t, db, repo, target) {
		if row.Type == eventTypeTargetCapacityAvailable {
			out = append(out, row)
		}
	}
	return out
}

func capacityAvailablePayload(t *testing.T, row eventRow) TargetCapacityAvailablePayload {
	t.Helper()
	var payload TargetCapacityAvailablePayload
	if err := json.Unmarshal([]byte(row.Payload), &payload); err != nil {
		t.Fatalf("decoding target_capacity_available payload %q: %v", row.Payload, err)
	}
	return payload
}

func capacityAssertPayload(t *testing.T, row eventRow, target string, open, capacity int) {
	t.Helper()
	payload := capacityAvailablePayload(t, row)
	if payload.Target != target || payload.SchemaVersion != storeEventSchemaVersion ||
		payload.Open != open || payload.Capacity != capacity {
		t.Errorf("target_capacity_available payload = %+v, want target %q schema %d open %d capacity %d",
			payload, target, storeEventSchemaVersion, open, capacity)
	}
	if row.SegmentBranch != "" || row.SegmentHead != "" || row.SegmentSessionID != nil {
		t.Errorf("target_capacity_available row segment columns = %q/%q/%v, want empty",
			row.SegmentBranch, row.SegmentHead, row.SegmentSessionID)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(row.Payload), &fields); err != nil {
		t.Fatalf("decoding target_capacity_available fields: %v", err)
	}
	for _, key := range []string{"target", "schema_version", "open", "capacity"} {
		if _, ok := fields[key]; !ok {
			t.Errorf("target_capacity_available payload lacks %q: %s", key, row.Payload)
		}
	}
	for _, key := range []string{"segment_id", "branch", "head"} {
		if _, ok := fields[key]; ok {
			t.Errorf("target_capacity_available payload unexpectedly has %q: %s", key, row.Payload)
		}
	}
}

func capacityAssertNullActor(t *testing.T, row eventRow) {
	t.Helper()
	if row.ActorSessionID != nil {
		t.Errorf("event %d (%s) actor_session_id = %d, want NULL", row.ID, row.Type, *row.ActorSessionID)
	}
}

func capacityAssertActor(t *testing.T, row eventRow, want int64) {
	t.Helper()
	if row.ActorSessionID == nil || *row.ActorSessionID != want {
		t.Errorf("event %d (%s) actor_session_id = %v, want %d", row.ID, row.Type, row.ActorSessionID, want)
	}
}

func capacitySetTargetFlag(t *testing.T, st *store, db *gorm.DB, repo, target string, atCapacity bool) {
	t.Helper()
	row, found, err := st.targetByKey(db, repo, target)
	if err != nil || !found {
		t.Fatalf("loading target %s/%s: found=%v err=%v", repo, target, found, err)
	}
	row.AtCapacity = atCapacity
	if err := st.updateTarget(db, row); err != nil {
		t.Fatalf("setting at_capacity for %s/%s: %v", repo, target, err)
	}
}

func capacityDisableTicks(t *testing.T, svc *Service) {
	t.Helper()
	saved := runtimeSeams
	runtimeSeams.tryTick = func(*targetActor, context.Context) (bool, error) { return false, nil }
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), tickTestTimeout)
		defer cancel()
		_ = svc.Stop(ctx)
		runtimeSeams = saved
	})
}

func capacityStart(t *testing.T, svc *Service) {
	t.Helper()
	if err := svc.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
}

func capacityStop(t *testing.T, svc *Service) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), tickTestTimeout)
	defer cancel()
	if err := svc.Stop(ctx); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
}

func capacityEventTypes(rows []eventRow) []string {
	out := make([]string, len(rows))
	for i, row := range rows {
		out[i] = row.Type
	}
	return out
}

func capacityAssertTypes(t *testing.T, rows []eventRow, want ...string) {
	t.Helper()
	types := capacityEventTypes(rows)
	if len(types) != len(want) {
		t.Fatalf("event types = %v, want %v", types, want)
	}
	for i := range want {
		if types[i] != want[i] {
			t.Fatalf("event types = %v, want %v", types, want)
		}
	}
}

func capacityLandingEnv(t *testing.T, capacity int) (*tickTestEnv, *targetActor, segmentRow) {
	t.Helper()
	env := newTickTestEnv(t)
	env.svc.cfg.TrainCapacity = capacity
	env.seedBaselineTarget("main", "base-0", tickTestBase.Add(-time.Hour))
	seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
	capacitySetTargetFlag(t, env.svc.store, env.db, env.repo, "main", true)
	actor := env.ensureActor("main")
	return env, actor, seg
}

func capacityLand(t *testing.T, actor *targetActor) {
	t.Helper()
	claim, err := landingClaimWithLock(t, actor, &tickState{})
	if err != nil || claim == nil {
		t.Fatalf("claimLanding = (%+v, %v), want claim", claim, err)
	}
	if err := landingRecordWithLock(t, actor, *claim, nil); err != nil {
		t.Fatalf("recordLanding = %v", err)
	}
}

// TestTargetCapacityWritePaths checks every write transaction that changes the
// open segment count writes train_targets.at_capacity and emits
// target_capacity_available only on a valid full-to-not-full transition.
func TestTargetCapacityWritePaths(t *testing.T) {
	t.Run("normal submit fills capacity without event", func(t *testing.T) {
		cfg := submitTestConfig()
		cfg.TrainCapacity = 1
		env := newSubmitTestService(t, submitTestServiceOptions{cfg: cfg})
		base := submitTestSHA('1')
		head := submitTestSHA('2')
		env.gh.setBranch("main", base)
		env.gh.setBranch("train/main/1", head)
		submitRegisterTarget(t, env, "main", base)
		if _, err := env.svc.Submit(context.Background(), SubmitRequest{
			Target: "main", Branch: "train/main/1", Head: head, Base: base, RequestedBy: "dev",
		}); err != nil {
			t.Fatalf("Submit: %v", err)
		}
		target, found, err := env.svc.store.targetByKey(env.db, env.svc.repoKey(), "main")
		if err != nil || !found {
			t.Fatalf("loading target: found=%v err=%v", found, err)
		}
		if !target.AtCapacity {
			t.Error("target at_capacity = false, want true after reaching capacity")
		}
		if rows := capacityAvailableRows(t, env.db, env.svc.repoKey(), "main"); len(rows) != 0 {
			t.Errorf("target_capacity_available rows = %+v, want none", rows)
		}
		capacityAssertTypes(t, capacityEventRows(t, env.db, env.svc.repoKey(), "main"), eventTypeSegmentAccepted)
	})

	t.Run("urgent submit uses net open count and appends event last", func(t *testing.T) {
		cfg := submitTestConfig()
		cfg.TrainCapacity = 3
		env := newSubmitTestService(t, submitTestServiceOptions{cfg: cfg})
		base := submitTestSHA('1')
		seg1 := submitTestSHA('2')
		seg2 := submitTestSHA('3')
		seg3 := submitTestSHA('4')
		urgentHead := submitTestSHA('5')
		env.gh.setBranch("main", base)
		env.gh.setBranch("train/main/one", seg1)
		env.gh.setBranch("train/main/two", seg2)
		env.gh.setBranch("train/main/three", seg3)
		env.gh.setBranch("train/main/urgent", urgentHead)
		submitRegisterTarget(t, env, "main", base)
		for _, req := range []SubmitRequest{
			{Target: "main", Branch: "train/main/one", Head: seg1, Base: base, RequestedBy: "dev"},
			{Target: "main", Branch: "train/main/two", Head: seg2, Base: seg1, RequestedBy: "dev"},
			{Target: "main", Branch: "train/main/three", Head: seg3, Base: seg2, RequestedBy: "dev"},
		} {
			if _, err := env.svc.Submit(context.Background(), req); err != nil {
				t.Fatalf("Submit %s: %v", req.Branch, err)
			}
		}
		target, _, err := env.svc.store.targetByKey(env.db, env.svc.repoKey(), "main")
		if err != nil {
			t.Fatalf("loading target: %v", err)
		}
		if !target.AtCapacity {
			t.Fatal("target at_capacity = false before urgent submit, want true")
		}
		resp, err := env.svc.Submit(context.Background(), SubmitRequest{
			Target: "main", Branch: "train/main/urgent", Head: urgentHead, Base: seg1,
			RequestedBy: "alice", Mode: "urgent", Reason: "security fix",
		})
		if err != nil {
			t.Fatalf("urgent Submit: %v", err)
		}
		if len(resp.VoidedSegments) != 2 {
			t.Fatalf("voided segments = %v, want 2", resp.VoidedSegments)
		}
		target, _, err = env.svc.store.targetByKey(env.db, env.svc.repoKey(), "main")
		if err != nil {
			t.Fatalf("reloading target: %v", err)
		}
		if target.AtCapacity {
			t.Error("target at_capacity = true after urgent net reduction, want false")
		}
		rows := capacityEventRows(t, env.db, env.svc.repoKey(), "main")
		if got := len(rows); got != 7 {
			t.Fatalf("event rows = %d, want 7: %v", got, capacityEventTypes(rows))
		}
		capacityAssertTypes(t, rows[3:],
			eventTypeSegmentVoided, eventTypeSegmentVoided, eventTypeSegmentAccepted, eventTypeTargetCapacityAvailable)
		capacityAvailable := capacityAvailableRows(t, env.db, env.svc.repoKey(), "main")
		if len(capacityAvailable) != 1 {
			t.Fatalf("target_capacity_available rows = %d, want 1", len(capacityAvailable))
		}
		capacityAssertPayload(t, capacityAvailable[0], "main", 2, 3)
		capacityAssertNullActor(t, capacityAvailable[0])
	})

	t.Run("urgent net change staying full writes record without event", func(t *testing.T) {
		cfg := submitTestConfig()
		cfg.TrainCapacity = 2
		env := newSubmitTestService(t, submitTestServiceOptions{cfg: cfg})
		base := submitTestSHA('1')
		seg1 := submitTestSHA('2')
		seg2 := submitTestSHA('3')
		urgentHead := submitTestSHA('4')
		env.gh.setBranch("main", base)
		env.gh.setBranch("train/main/one", seg1)
		env.gh.setBranch("train/main/two", seg2)
		env.gh.setBranch("train/main/urgent", urgentHead)
		submitRegisterTarget(t, env, "main", base)
		for _, req := range []SubmitRequest{
			{Target: "main", Branch: "train/main/one", Head: seg1, Base: base, RequestedBy: "dev"},
			{Target: "main", Branch: "train/main/two", Head: seg2, Base: seg1, RequestedBy: "dev"},
		} {
			if _, err := env.svc.Submit(context.Background(), req); err != nil {
				t.Fatalf("Submit %s: %v", req.Branch, err)
			}
		}
		if _, err := env.svc.Submit(context.Background(), SubmitRequest{
			Target: "main", Branch: "train/main/urgent", Head: urgentHead, Base: seg1,
			RequestedBy: "alice", Mode: "urgent", Reason: "hotfix",
		}); err != nil {
			t.Fatalf("urgent Submit: %v", err)
		}
		target, _, err := env.svc.store.targetByKey(env.db, env.svc.repoKey(), "main")
		if err != nil {
			t.Fatalf("loading target: %v", err)
		}
		if !target.AtCapacity {
			t.Error("target at_capacity = false after urgent net count stayed at capacity, want true")
		}
		if rows := capacityAvailableRows(t, env.db, env.svc.repoKey(), "main"); len(rows) != 0 {
			t.Errorf("target_capacity_available rows = %+v, want none", rows)
		}
	})

	t.Run("landing full to not full appends once", func(t *testing.T) {
		env, actor, _ := capacityLandingEnv(t, 1)
		capacityLand(t, actor)
		target := env.loadTarget("main")
		if target.AtCapacity {
			t.Error("target at_capacity = true after landing, want false")
		}
		rows := capacityEventRows(t, env.db, env.repo, "main")
		capacityAssertTypes(t, rows, eventTypeSegmentLanded, eventTypeTargetCapacityAvailable)
		capacityAvailable := capacityAvailableRows(t, env.db, env.repo, "main")
		if len(capacityAvailable) != 1 {
			t.Fatalf("target_capacity_available rows = %d, want 1", len(capacityAvailable))
		}
		capacityAssertPayload(t, capacityAvailable[0], "main", 0, 1)
		capacityAssertNullActor(t, capacityAvailable[0])
		if !capacityAvailable[0].At.Equal(tickTestBase) {
			t.Errorf("capacity event at = %v, want %v", capacityAvailable[0].At, tickTestBase)
		}
	})

	t.Run("consecutive landings append only the first", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.svc.cfg.TrainCapacity = 2
		env.seedBaselineTarget("main", "base-0", tickTestBase.Add(-time.Hour))
		env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		env.seedSegment("main", "train/main/2", "head-1", "head-2", "passed", nil)
		capacitySetTargetFlag(t, env.svc.store, env.db, env.repo, "main", true)
		actor := env.ensureActor("main")

		capacityLand(t, actor)
		rows := capacityAvailableRows(t, env.db, env.repo, "main")
		if len(rows) != 1 {
			t.Fatalf("target_capacity_available rows after first landing = %d, want 1", len(rows))
		}
		capacityAssertPayload(t, rows[0], "main", 1, 2)
		if target := env.loadTarget("main"); target.AtCapacity {
			t.Error("target at_capacity = true after first landing, want false")
		}
		capacityLand(t, actor)
		if rows := capacityAvailableRows(t, env.db, env.repo, "main"); len(rows) != 1 {
			t.Fatalf("target_capacity_available rows after second landing = %d, want 1", len(rows))
		}
		events := capacityEventRows(t, env.db, env.repo, "main")
		capacityAssertTypes(t, events, eventTypeSegmentLanded, eventTypeTargetCapacityAvailable, eventTypeSegmentLanded)
	})

	t.Run("landing while still full writes record without event", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.svc.cfg.TrainCapacity = 1
		env.seedBaselineTarget("main", "base-0", tickTestBase.Add(-time.Hour))
		env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		env.seedSegment("main", "train/main/2", "head-1", "head-2", "passed", nil)
		capacitySetTargetFlag(t, env.svc.store, env.db, env.repo, "main", true)
		actor := env.ensureActor("main")

		capacityLand(t, actor)
		if target := env.loadTarget("main"); !target.AtCapacity {
			t.Error("target at_capacity = false after landing while still at capacity, want true")
		}
		if rows := capacityAvailableRows(t, env.db, env.repo, "main"); len(rows) != 0 {
			t.Errorf("target_capacity_available rows = %+v, want none", rows)
		}
		capacityLand(t, actor)
		if target := env.loadTarget("main"); target.AtCapacity {
			t.Error("target at_capacity = true after final landing, want false")
		}
		rows := capacityEventRows(t, env.db, env.repo, "main")
		capacityAssertTypes(t, rows, eventTypeSegmentLanded, eventTypeSegmentLanded, eventTypeTargetCapacityAvailable)
		capacityAvailable := capacityAvailableRows(t, env.db, env.repo, "main")
		if len(capacityAvailable) != 1 {
			t.Fatalf("target_capacity_available rows = %d, want 1", len(capacityAvailable))
		}
		capacityAssertPayload(t, capacityAvailable[0], "main", 0, 1)
	})

	t.Run("tick verified landing appends capacity event", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.svc.cfg.TrainCapacity = 1
		env.seedBaselineTarget("main", "base-0", tickTestBase.Add(-time.Hour))
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		capacitySetTargetFlag(t, env.svc.store, env.db, env.repo, "main", true)
		env.gh.setBranch("main", seg.Head)
		env.gh.setBranch(seg.Branch, seg.Head)
		if err := env.svc.TickNow(context.Background(), "main"); err != nil {
			t.Fatalf("TickNow: %v", err)
		}
		if target := env.loadTarget("main"); target.AtCapacity {
			t.Error("target at_capacity = true after tick verified landing, want false")
		}
		rows := capacityEventRows(t, env.db, env.repo, "main")
		capacityAssertTypes(t, rows, eventTypeSegmentLanded, eventTypeTargetCapacityAvailable)
		capacityAvailable := capacityAvailableRows(t, env.db, env.repo, "main")
		if len(capacityAvailable) != 1 {
			t.Fatalf("target_capacity_available rows = %d, want 1", len(capacityAvailable))
		}
		capacityAssertPayload(t, capacityAvailable[0], "main", 0, 1)
	})

	t.Run("failure timeout voids segments and appends capacity event", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.svc.cfg.TrainCapacity = 2
		now := tickTestBase
		env.seedBaselineTarget("main", "target-head", now.Add(-time.Hour))
		capacitySetTargetFlag(t, env.svc.store, env.db, env.repo, "main", true)
		failedAt := now.Add(-30 * time.Minute)
		seg1 := wi4SeedFailedSegment(t, env, "main", "train/main/t1", "base-0", "head-1", "failed", nil, &failedAt)
		seg2 := env.seedSegment("main", "train/main/t2", "head-1", "head-2", "accepted", nil)
		actor := env.ensureActor("main")
		voided, err := stageFailureTimeout(context.Background(), env.svc, nil, nil, actor,
			wi4FailureTimeoutState(env, "main", now), now, 30*time.Minute)
		if err != nil {
			t.Fatalf("stageFailureTimeout: %v", err)
		}
		if len(voided) != 2 {
			t.Fatalf("voided segments = %v, want 2", voided)
		}
		if target := env.loadTarget("main"); target.AtCapacity {
			t.Error("target at_capacity = true after timeout void, want false")
		}
		rows := capacityEventRows(t, env.db, env.repo, "main")
		capacityAssertTypes(t, rows, eventTypeSegmentVoided, eventTypeSegmentVoided, eventTypeTargetCapacityAvailable)
		capacityAvailable := capacityAvailableRows(t, env.db, env.repo, "main")
		if len(capacityAvailable) != 1 {
			t.Fatalf("target_capacity_available rows = %d, want 1", len(capacityAvailable))
		}
		capacityAssertPayload(t, capacityAvailable[0], "main", 0, 2)
		capacityAssertNullActor(t, capacityAvailable[0])
		_ = seg1
		_ = seg2
	})

	t.Run("branch content change voids segments and appends capacity event", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.svc.cfg.TrainCapacity = 2
		env.seedBaselineTarget("main", "base-0", tickTestBase.Add(-time.Hour))
		capacitySetTargetFlag(t, env.svc.store, env.db, env.repo, "main", true)
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "accepted", nil)
		env.gh.setBranch(seg.Branch, "moved-head")
		actor := env.ensureActor("main")
		if _, hookErr, err := actor.tickBranchHeads(context.Background(), env.gh, "base-0", env.clk.Now()); err != nil {
			t.Fatalf("tickBranchHeads: %v", err)
		} else if hookErr != nil {
			t.Fatalf("tickBranchHeads hookErr: %v", hookErr)
		}
		if target := env.loadTarget("main"); target.AtCapacity {
			t.Error("target at_capacity = true after branch change void, want false")
		}
		if got := env.loadSegment(seg.ID); got.State != "voided" {
			t.Errorf("segment state = %q, want voided", got.State)
		}
		rows := capacityEventRows(t, env.db, env.repo, "main")
		capacityAssertTypes(t, rows, eventTypeSegmentVoided, eventTypeTargetCapacityAvailable)
		capacityAvailable := capacityAvailableRows(t, env.db, env.repo, "main")
		if len(capacityAvailable) != 1 {
			t.Fatalf("target_capacity_available rows = %d, want 1", len(capacityAvailable))
		}
		capacityAssertPayload(t, capacityAvailable[0], "main", 0, 2)
	})

	t.Run("external target change voids segments and appends capacity event", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.svc.cfg.TrainCapacity = 2
		env.seedBaselineTarget("main", "head-0", tickTestBase.Add(-time.Hour))
		capacitySetTargetFlag(t, env.svc.store, env.db, env.repo, "main", true)
		seg := env.seedSegment("main", "train/main/1", "head-0", "seg-head-1", "accepted", nil)
		env.gh.setBranch("main", "new-head")
		env.gh.setBranch(seg.Branch, seg.Head)
		if err := env.svc.TickNow(context.Background(), "main"); err != nil {
			t.Fatalf("TickNow: %v", err)
		}
		if target := env.loadTarget("main"); target.AtCapacity {
			t.Error("target at_capacity = true after external change, want false")
		}
		rows := capacityEventRows(t, env.db, env.repo, "main")
		capacityAssertTypes(t, rows, eventTypeSegmentVoided, eventTypeTargetChangedExternally, eventTypeTargetCapacityAvailable)
		capacityAvailable := capacityAvailableRows(t, env.db, env.repo, "main")
		if len(capacityAvailable) != 1 {
			t.Fatalf("target_capacity_available rows = %d, want 1", len(capacityAvailable))
		}
		capacityAssertPayload(t, capacityAvailable[0], "main", 0, 2)
	})

	t.Run("target missing writes not full without event", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.svc.cfg.TrainCapacity = 2
		env.seedBaselineTarget("main", "head-0", tickTestBase.Add(-time.Hour))
		capacitySetTargetFlag(t, env.svc.store, env.db, env.repo, "main", true)
		env.seedSegment("main", "train/main/1", "head-0", "seg-head-1", "accepted", nil)
		env.gh.removeBranch("main")
		if err := env.svc.TickNow(context.Background(), "main"); err != nil {
			t.Fatalf("TickNow: %v", err)
		}
		target := env.loadTarget("main")
		if target.InvalidAt == nil {
			t.Error("target invalid_at = nil, want set")
		}
		if target.AtCapacity {
			t.Error("target at_capacity = true after target missing, want false")
		}
		rows := capacityEventRows(t, env.db, env.repo, "main")
		capacityAssertTypes(t, rows, eventTypeSegmentVoided, eventTypeTargetMissing)
		if capacityAvailable := capacityAvailableRows(t, env.db, env.repo, "main"); len(capacityAvailable) != 0 {
			t.Errorf("target_capacity_available rows = %+v, want none", capacityAvailable)
		}
	})
}

// TestTargetCapacityEvents checks capacity event payload fields, ordering,
// caller session inheritance, sync attribution and non-capacity operations.
func TestTargetCapacityEvents(t *testing.T) {
	t.Run("capacity event payload and target level columns", func(t *testing.T) {
		env, actor, _ := capacityLandingEnv(t, 1)
		capacityLand(t, actor)
		rows := capacityAvailableRows(t, env.db, env.repo, "main")
		if len(rows) != 1 {
			t.Fatalf("target_capacity_available rows = %d, want 1", len(rows))
		}
		row := rows[0]
		if row.Repo != env.repo || row.Target != "main" || row.Type != eventTypeTargetCapacityAvailable {
			t.Errorf("event row = %+v, want target_capacity_available for main", row)
		}
		capacityAssertPayload(t, row, "main", 0, 1)
		capacityAssertNullActor(t, row)
	})

	t.Run("capacity event is last and single in a multi-event transaction", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.svc.cfg.TrainCapacity = 2
		env.ext.relation = external.CommitAhead
		env.seedBaselineTarget("main", "base-0", tickTestBase.Add(-time.Hour))
		capacitySetTargetFlag(t, env.svc.store, env.db, env.repo, "main", true)
		seg1 := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		env.seedLandAction(seg1, tickTestTimePtr(tickTestBase.Add(-10*time.Second)), "main")
		env.seedSegment("main", "train/main/2", "head-1", "head-2", "accepted", nil)
		env.gh.setBranch("main", "observed-head")
		env.gh.setBranch(seg1.Branch, seg1.Head)

		if err := env.svc.TickNow(context.Background(), "main"); err != nil {
			t.Fatalf("TickNow: %v", err)
		}
		rows := capacityEventRows(t, env.db, env.repo, "main")
		capacityAssertTypes(t, rows,
			eventTypeSegmentLanded, eventTypeSegmentVoided, eventTypeTargetChangedExternally, eventTypeTargetCapacityAvailable)
		for i, row := range rows {
			if !row.At.Equal(tickTestBase) {
				t.Errorf("event %d (%s) at = %v, want %v", i, row.Type, row.At, tickTestBase)
			}
		}
		capacityAvailable := capacityAvailableRows(t, env.db, env.repo, "main")
		if len(capacityAvailable) != 1 {
			t.Fatalf("target_capacity_available rows = %d, want 1", len(capacityAvailable))
		}
		capacityAssertPayload(t, capacityAvailable[0], "main", 0, 2)
		capacityAssertNullActor(t, capacityAvailable[0])
		if target := env.loadTarget("main"); target.AtCapacity {
			t.Error("target at_capacity = true after landing plus external change, want false")
		}
	})

	t.Run("cancel own segment emits capacity event with caller session", func(t *testing.T) {
		env := newLCEnv(t, func(cfg *Config, _ *lcGitHub) { cfg.TrainCapacity = 1 })
		env.seedTarget(func(row *targetRow) { row.AtCapacity = true })
		submitter := int64(91)
		seg := env.seedSegment("train/main/one", "head-one", "segment", "accepted", nil, func(row *segmentRow) {
			row.SessionID = &submitter
		})
		sess := &eventMetadataSessions{}
		sess.setCaller(91)
		env.svc.sessions = sess
		resp, err := env.svc.Cancel(context.Background(), CancelRequest{ID: seg.ID, RequestedBy: "op", Reason: "withdraw"})
		if err != nil {
			t.Fatalf("Cancel: %v", err)
		}
		if len(resp.VoidedSegments) != 1 || resp.VoidedSegments[0] != seg.ID {
			t.Fatalf("voided segments = %v, want [%d]", resp.VoidedSegments, seg.ID)
		}
		target := wi2TargetRow(t, env)
		if target.AtCapacity {
			t.Error("target at_capacity = true after cancel, want false")
		}
		rows := capacityEventRows(t, env.db, env.repo, env.target)
		capacityAssertTypes(t, rows, eventTypeSegmentVoided, eventTypeTargetCapacityAvailable)
		for _, row := range rows {
			capacityAssertActor(t, row, 91)
		}
		capacityAvailable := capacityAvailableRows(t, env.db, env.repo, env.target)
		if len(capacityAvailable) != 1 {
			t.Fatalf("target_capacity_available rows = %d, want 1", len(capacityAvailable))
		}
		capacityAssertPayload(t, capacityAvailable[0], env.target, 0, 1)
		calls, txNil := sess.snapshot()
		if calls != 1 || txNil {
			t.Errorf("Require calls = %d txNil=%v, want 1 call inside a transaction", calls, txNil)
		}
	})

	t.Run("cancel rollback keeps at_capacity and open segments", func(t *testing.T) {
		env := newLCEnv(t, func(cfg *Config, _ *lcGitHub) { cfg.TrainCapacity = 1 })
		env.seedTarget(func(row *targetRow) { row.AtCapacity = true })
		seg := env.seedSegment("train/main/one", "head-one", "segment", "accepted", nil, nil)
		if err := env.db.Exec(`CREATE TRIGGER capacity_test_fail_events BEFORE INSERT ON train_events BEGIN SELECT RAISE(ABORT, 'event insert failed'); END;`).Error; err != nil {
			t.Fatalf("creating event failure trigger: %v", err)
		}
		if _, err := env.svc.Cancel(context.Background(), CancelRequest{ID: seg.ID, RequestedBy: "op", Reason: "withdraw"}); err == nil {
			t.Fatal("Cancel succeeded despite event insert failure")
		}
		if target := wi2TargetRow(t, env); !target.AtCapacity {
			t.Error("target at_capacity = false after rolled back cancel, want true")
		}
		if got := env.segment(seg.ID); got.State != "accepted" || got.Ended != nil {
			t.Errorf("segment after rolled back cancel = %+v, want open accepted", got)
		}
		if rows := capacityAvailableRows(t, env.db, env.repo, env.target); len(rows) != 0 {
			t.Errorf("target_capacity_available rows = %+v, want none", rows)
		}
	})

	t.Run("retry and accept do not recheck capacity", func(t *testing.T) {
		env := newLCEnv(t, func(cfg *Config, _ *lcGitHub) { cfg.TrainCapacity = 5 })
		env.seedTarget(func(row *targetRow) { row.AtCapacity = true })
		retrySeg := wi2FailedSegment(t, env, "train/main/retry", "head-retry", nil)
		wi2SeedRunFailure(t, env, retrySeg.ID, 1201, 1, `{"hosted":1}`)
		acceptSeg := wi2FailedSegment(t, env, "train/main/accept", "head-accept", nil)
		wi2SeedRunFailure(t, env, acceptSeg.ID, 1202, 1, `{"hosted":1}`)

		if _, err := env.svc.Retry(context.Background(), RetryRequest{ID: retrySeg.ID, RequestedBy: "op"}); err != nil {
			t.Fatalf("Retry: %v", err)
		}
		if _, err := env.svc.Accept(context.Background(), AcceptRequest{ID: acceptSeg.ID, Reason: "known flaky", RequestedBy: "op"}); err != nil {
			t.Fatalf("Accept: %v", err)
		}
		if target := wi2TargetRow(t, env); !target.AtCapacity {
			t.Error("target at_capacity = false after retry/accept, want unchanged true")
		}
		rows := capacityEventRows(t, env.db, env.repo, env.target)
		capacityAssertTypes(t, rows, eventTypeSegmentRetryRequested, eventTypeSegmentPassed)
	})

	t.Run("sync capacity event has null actor session", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.svc.cfg.TrainCapacity = 1
		env.seedBaselineTarget("main", "head-0", tickTestBase.Add(-time.Hour))
		capacitySetTargetFlag(t, env.svc.store, env.db, env.repo, "main", true)
		seg := env.seedSegment("main", "train/main/1", "head-0", "seg-head-1", "accepted", nil)
		env.gh.setBranch("main", "new-head")
		env.gh.setBranch(seg.Branch, seg.Head)
		sess := &eventMetadataSessions{}
		sess.setCaller(88)
		env.svc.sessions = sess

		if _, err := env.svc.Sync(context.Background(), SyncRequest{Target: "main"}); err != nil {
			t.Fatalf("Sync: %v", err)
		}
		rows := capacityEventRows(t, env.db, env.repo, "main")
		capacityAssertTypes(t, rows, eventTypeSegmentVoided, eventTypeTargetChangedExternally, eventTypeTargetCapacityAvailable)
		capacityAvailable := capacityAvailableRows(t, env.db, env.repo, "main")
		if len(capacityAvailable) != 1 {
			t.Fatalf("target_capacity_available rows = %d, want 1", len(capacityAvailable))
		}
		capacityAssertPayload(t, capacityAvailable[0], "main", 0, 1)
		capacityAssertNullActor(t, capacityAvailable[0])
		if calls, _ := sess.snapshot(); calls != 0 {
			t.Errorf("session Require calls during sync = %d, want 0", calls)
		}
	})
}

// TestTargetCapacityStartup checks Service.Start rechecks every valid target
// synchronously and skips invalid targets.
func TestTargetCapacityStartup(t *testing.T) {
	t.Run("new default target starts not full without event", func(t *testing.T) {
		env := newTickTestEnv(t)
		capacityDisableTicks(t, env.svc)
		capacityStart(t, env.svc)
		target := env.loadTarget("main")
		if target.AtCapacity {
			t.Error("default target at_capacity = true, want false")
		}
		if rows := capacityEventRows(t, env.db, env.repo, "main"); len(rows) != 0 {
			t.Errorf("events = %+v, want none", rows)
		}
	})

	t.Run("newly registered target starts not full without event", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.gh.setBranch("release", "head-release")
		if _, perr := env.svc.actorFor(context.Background(), "release", targetAutoRegister); perr != nil {
			t.Fatalf("actorFor(release): %v", perr)
		}
		target := env.loadTarget("release")
		if target.AtCapacity {
			t.Error("registered target at_capacity = true, want false")
		}
		if rows := capacityEventRows(t, env.db, env.repo, "release"); len(rows) != 0 {
			t.Errorf("events = %+v, want none", rows)
		}
	})

	t.Run("rechecks valid targets and skips invalid targets", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.svc.cfg.TrainCapacity = 2
		capacityDisableTicks(t, env.svc)
		sess := &eventMetadataSessions{}
		sess.setCaller(77)
		env.svc.sessions = sess
		env.seedBaselineTarget("main", "head-main", tickTestBase.Add(-time.Hour))
		env.seedSegment("main", "train/main/1", "head-main", "head-1", "accepted", nil)
		capacitySetTargetFlag(t, env.svc.store, env.db, env.repo, "main", true)

		invalidAt := tickTestBase.Add(-time.Hour)
		env.seedTarget("bad", "head-bad", "head-bad", "head-bad", tickTestTimePtr(invalidAt), &invalidAt)
		env.seedSegment("bad", "train/bad/1", "head-bad", "head-bad-1", "accepted", nil)
		capacitySetTargetFlag(t, env.svc.store, env.db, env.repo, "bad", true)

		capacityStart(t, env.svc)
		if target := env.loadTarget("main"); target.AtCapacity {
			t.Error("main at_capacity = true after startup recheck, want false")
		}
		rows := capacityAvailableRows(t, env.db, env.repo, "main")
		if len(rows) != 1 {
			t.Fatalf("main target_capacity_available rows = %d, want 1", len(rows))
		}
		capacityAssertPayload(t, rows[0], "main", 1, 2)
		capacityAssertNullActor(t, rows[0])
		if !rows[0].At.Equal(tickTestBase) {
			t.Errorf("startup capacity event at = %v, want %v", rows[0].At, tickTestBase)
		}
		if target := env.loadTarget("bad"); !target.AtCapacity {
			t.Error("invalid target at_capacity = false, want skipped and left true")
		}
		if rows := capacityEventRows(t, env.db, env.repo, "bad"); len(rows) != 0 {
			t.Errorf("invalid target events = %+v, want none", rows)
		}
		if _, ok := env.svc.actorByTarget("bad"); ok {
			t.Error("invalid target actor was created during Start")
		}
		if calls, _ := sess.snapshot(); calls != 0 {
			t.Errorf("session Require calls during Start = %d, want 0", calls)
		}
	})

	t.Run("higher capacity restart emits once and unchanged restart does not append", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.svc.cfg.TrainCapacity = 5
		capacityDisableTicks(t, env.svc)
		env.seedBaselineTarget("main", "head-main", tickTestBase.Add(-time.Hour))
		env.seedSegment("main", "train/main/1", "head-main", "head-1", "accepted", nil)
		env.seedSegment("main", "train/main/2", "head-1", "head-2", "accepted", nil)
		capacitySetTargetFlag(t, env.svc.store, env.db, env.repo, "main", true)

		capacityStart(t, env.svc)
		if target := env.loadTarget("main"); target.AtCapacity {
			t.Error("main at_capacity = true after higher capacity start, want false")
		}
		rows := capacityAvailableRows(t, env.db, env.repo, "main")
		if len(rows) != 1 {
			t.Fatalf("target_capacity_available rows after first start = %d, want 1", len(rows))
		}
		capacityAssertPayload(t, rows[0], "main", 2, 5)

		capacityStop(t, env.svc)
		capacityStart(t, env.svc)
		if rows := capacityAvailableRows(t, env.db, env.repo, "main"); len(rows) != 1 {
			t.Fatalf("target_capacity_available rows after unchanged restart = %d, want 1", len(rows))
		}
		if target := env.loadTarget("main"); target.AtCapacity {
			t.Error("main at_capacity = true after unchanged restart, want false")
		}
	})

	t.Run("lowered capacity restart marks full without event", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.svc.cfg.TrainCapacity = 1
		capacityDisableTicks(t, env.svc)
		env.seedBaselineTarget("main", "head-main", tickTestBase.Add(-time.Hour))
		env.seedSegment("main", "train/main/1", "head-main", "head-1", "accepted", nil)
		env.seedSegment("main", "train/main/2", "head-1", "head-2", "accepted", nil)

		capacityStart(t, env.svc)
		if target := env.loadTarget("main"); !target.AtCapacity {
			t.Error("main at_capacity = false after lowered capacity start, want true")
		}
		if rows := capacityAvailableRows(t, env.db, env.repo, "main"); len(rows) != 0 {
			t.Errorf("target_capacity_available rows = %d, want 0", len(rows))
		}
		capacityStop(t, env.svc)
		capacityStart(t, env.svc)
		if target := env.loadTarget("main"); !target.AtCapacity {
			t.Error("main at_capacity = false after lowered capacity restart, want true")
		}
		if rows := capacityAvailableRows(t, env.db, env.repo, "main"); len(rows) != 0 {
			t.Errorf("target_capacity_available rows after restart = %d, want 0", len(rows))
		}
	})

	t.Run("startup recheck error fails Start", func(t *testing.T) {
		env := newTickTestEnv(t)
		capacityDisableTicks(t, env.svc)
		if err := env.db.Exec(`CREATE TRIGGER capacity_test_fail_target_update BEFORE UPDATE ON train_targets BEGIN SELECT RAISE(ABORT, 'update failed'); END;`).Error; err != nil {
			t.Fatalf("creating target update failure trigger: %v", err)
		}
		err := env.svc.Start(context.Background())
		if err == nil {
			t.Fatal("Start succeeded despite target update failure")
		}
		if !strings.Contains(err.Error(), "checking capacity for target main") {
			t.Errorf("Start error = %v, want capacity check failure", err)
		}
		env.svc.mu.Lock()
		started := env.svc.started
		env.svc.mu.Unlock()
		if started {
			t.Error("service started = true after failed capacity check, want false")
		}
	})
}

// TestCapacityAvailableEvent verifies the capacity event is emitted as a
// target-level event with the frozen payload fields.
func TestCapacityAvailableEvent(t *testing.T) {
	env, actor, _ := capacityLandingEnv(t, 1)
	capacityLand(t, actor)
	rows := capacityAvailableRows(t, env.db, env.repo, "main")
	if len(rows) != 1 {
		t.Fatalf("target_capacity_available rows = %d, want 1", len(rows))
	}
	row := rows[0]
	if row.Repo != env.repo || row.Target != "main" || row.Type != eventTypeTargetCapacityAvailable {
		t.Errorf("event row = %+v, want target_capacity_available for main", row)
	}
	capacityAssertPayload(t, row, "main", 0, 1)
	capacityAssertNullActor(t, row)
}

// TestCapacitySeedUpgrade runs a 0001-only database through migration 0002 and
// checks the first Start emits target_capacity_available for an upgraded
// target seeded at capacity while a later unchanged Start appends nothing.
func TestCapacitySeedUpgrade(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	schema, err := fs.ReadFile(trainMigrations().FS, "sqlite/0001_train_schema.sql")
	if err != nil {
		t.Fatalf("reading 0001_train_schema.sql: %v", err)
	}
	raw, err := gorm.Open(sqlite.Dialector(dbtx.DSN(path)), slowStatementGormConfig())
	if err != nil {
		t.Fatalf("opening 0001-only database: %v", err)
	}
	mustExec := func(statement string, args ...any) {
		t.Helper()
		if execErr := raw.Exec(statement, args...).Error; execErr != nil {
			t.Fatalf("seeding %q: %v", statement, execErr)
		}
	}
	mustExec(string(schema))
	mustExec(`CREATE TABLE db_migrations (
		module TEXT NOT NULL,
		file TEXT NOT NULL,
		applied_at TIMESTAMP NOT NULL,
		PRIMARY KEY (module, file)
	)`)
	mustExec(`INSERT INTO db_migrations (module, file, applied_at) VALUES (?, ?, ?)`,
		trainMigrationModuleName, "0001_train_schema.sql", "2026-01-01T00:00:00Z")
	const seedAt = "2026-12-01T00:00:00Z"
	mustExec(`INSERT INTO train_targets (repo, target, updated) VALUES ('project:7', 'main', ?)`, seedAt)
	mustExec(`INSERT INTO train_targets (repo, target, updated) VALUES ('project:7', 'release', ?)`, seedAt)
	mustExec(`INSERT INTO train_segments (repo, target, branch, kind, base, head, requested_by, state, accepted_at)
		VALUES ('project:7', 'main', 'train/main/old', 'segment', 'base', 'head', 'tester', 'checking', ?)`, seedAt)
	sqlDB, err := raw.DB()
	if err != nil {
		t.Fatalf("raw db handle: %v", err)
	}
	if closeErr := sqlDB.Close(); closeErr != nil {
		t.Fatalf("closing 0001-only database: %v", closeErr)
	}

	db, closeUpgraded := openTrainMigrationsAt(t, path)
	t.Cleanup(closeUpgraded)
	var seeded int64
	if scanErr := db.Raw(`SELECT at_capacity FROM train_targets WHERE repo = 'project:7' AND target = 'main'`).
		Scan(&seeded).Error; scanErr != nil {
		t.Fatalf("reading migrated at_capacity: %v", scanErr)
	}
	if seeded != 1 {
		t.Fatalf("migrated main at_capacity = %d, want 1", seeded)
	}

	cfg := engineTestConfig()
	cfg.TrainCapacity = 5
	svc := engineTestNewServiceWithSeams(t, engineTestProject(), cfg, db, &engineTestExternal{},
		newEngineTestGitHub(map[string]string{"main": "head-main", "release": "head-release"}),
		newEngineTestClock(), engineTestDefaultSeams())
	sess := &eventMetadataSessions{}
	sess.setCaller(77)
	svc.sessions = sess
	capacityStart(t, svc)

	rows := capacityAvailableRows(t, db, "project:7", "main")
	if len(rows) != 1 {
		t.Fatalf("main target_capacity_available rows = %d, want 1", len(rows))
	}
	capacityAssertPayload(t, rows[0], "main", 1, 5)
	capacityAssertNullActor(t, rows[0])
	if rows := capacityAvailableRows(t, db, "project:7", "release"); len(rows) != 0 {
		t.Errorf("release target_capacity_available rows = %+v, want none", rows)
	}
	mainTarget, found, err := svc.store.targetByKey(db, "project:7", "main")
	if err != nil || !found {
		t.Fatalf("loading main target: found=%v err=%v", found, err)
	}
	if mainTarget.AtCapacity {
		t.Error("main at_capacity = true after first upgraded start, want false")
	}
	if calls, _ := sess.snapshot(); calls != 0 {
		t.Errorf("session Require calls during Start = %d, want 0", calls)
	}

	capacityStop(t, svc)
	capacityStart(t, svc)
	if rows := capacityAvailableRows(t, db, "project:7", "main"); len(rows) != 1 {
		t.Fatalf("main target_capacity_available rows after unchanged restart = %d, want 1", len(rows))
	}
}
