package train

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	github "github.com/wangzw/devflow/internal/external/github"
)

type landingRefCall struct {
	Branch string
	SHA    string
}

type landingTestGitHub struct {
	*tickTestGitHub

	mu        sync.Mutex
	updateErr error
	updateFn  func(ctx context.Context, branch, sha string) error
	attempts  []landingRefCall
}

var _ github.Client = (*landingTestGitHub)(nil)

func newLandingTestGitHub(base *tickTestGitHub) *landingTestGitHub {
	return &landingTestGitHub{tickTestGitHub: base}
}

func (g *landingTestGitHub) setUpdateErr(err error) {
	g.mu.Lock()
	g.updateErr = err
	g.mu.Unlock()
}

func (g *landingTestGitHub) setUpdateFn(fn func(ctx context.Context, branch, sha string) error) {
	g.mu.Lock()
	g.updateFn = fn
	g.mu.Unlock()
}

func (g *landingTestGitHub) UpdateRef(ctx context.Context, branch, sha string) error {
	g.mu.Lock()
	g.attempts = append(g.attempts, landingRefCall{Branch: branch, SHA: sha})
	fn := g.updateFn
	err := g.updateErr
	g.mu.Unlock()
	if fn != nil {
		if fnErr := fn(ctx, branch, sha); fnErr != nil {
			return fnErr
		}
	}
	return err
}

func (g *landingTestGitHub) RequiredChecks(context.Context, string) (github.RequiredChecks, error) {
	return github.RequiredChecks{}, nil
}

func (g *landingTestGitHub) CheckRuns(context.Context, string, github.CheckFilter) ([]github.CheckRun, error) {
	return nil, nil
}

func (g *landingTestGitHub) CommitStatuses(context.Context, string, []string) ([]github.CommitStatus, error) {
	return nil, nil
}

func (g *landingTestGitHub) updateAttempts() []landingRefCall {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]landingRefCall(nil), g.attempts...)
}

type landingEnqueueCall struct {
	repo    string
	intent  actionIntent
	created time.Time
}

type landingTestActionRuntime struct {
	svc *Service

	mu       sync.Mutex
	kicks    int
	enqueued []landingEnqueueCall
}

var _ actionRuntime = (*landingTestActionRuntime)(nil)

func (a *landingTestActionRuntime) Start(context.Context) error    { return nil }
func (a *landingTestActionRuntime) Stop(context.Context) error     { return nil }
func (a *landingTestActionRuntime) WaitIdle(context.Context) error { return nil }

func (a *landingTestActionRuntime) Enqueue(ctx context.Context, tx *gorm.DB, repo string, intent actionIntent) (int64, error) {
	created := time.Now().UTC()
	if a.svc != nil {
		created = a.svc.clockNow()
	}
	return a.enqueueAction(ctx, tx, repo, intent, created)
}

func (a *landingTestActionRuntime) enqueueAction(_ context.Context, tx *gorm.DB, repo string, intent actionIntent, created time.Time) (int64, error) {
	a.mu.Lock()
	a.enqueued = append(a.enqueued, landingEnqueueCall{repo: repo, intent: intent, created: utcTime(created)})
	a.mu.Unlock()
	if a.svc == nil || a.svc.store == nil {
		return 0, nil
	}
	raw, err := json.Marshal(intent)
	if err != nil {
		return 0, err
	}
	return a.svc.store.insertAction(tx, actionRow{
		Repo:    repo,
		Target:  intent.Target,
		Kind:    intent.Kind,
		Intent:  string(raw),
		Status:  string(actionPending),
		Created: utcTime(created),
	})
}

func (a *landingTestActionRuntime) Register(string, actionHandler) {}

func (a *landingTestActionRuntime) Kick() {
	a.mu.Lock()
	a.kicks++
	a.mu.Unlock()
}

func (a *landingTestActionRuntime) ReconcilePending(context.Context) error { return nil }

func (a *landingTestActionRuntime) writePendingResult(context.Context, int64, actionResult) error {
	return nil
}

func (a *landingTestActionRuntime) kickCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.kicks
}

func (a *landingTestActionRuntime) enqueuedCalls() []landingEnqueueCall {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]landingEnqueueCall(nil), a.enqueued...)
}

type landingLegacyHook struct {
	mu      sync.Mutex
	err     error
	calls   int
	targets []string
	ids     []int64
}

func (h *landingLegacyHook) SegmentLanded(_ context.Context, target string, segmentID int64) error {
	h.mu.Lock()
	h.calls++
	h.targets = append(h.targets, target)
	h.ids = append(h.ids, segmentID)
	err := h.err
	h.mu.Unlock()
	return err
}

func (h *landingLegacyHook) SegmentsVoided(context.Context, string, []int64) error { return nil }

func landingSameTimePtr(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

func landingActionsByKind(rows []actionRow, kind string) []actionRow {
	var out []actionRow
	for _, row := range rows {
		if row.Kind == kind {
			out = append(out, row)
		}
	}
	return out
}

func landingArbReleases(arb *tickTestArbiter) []int {
	arb.mu.Lock()
	defer arb.mu.Unlock()
	return append([]int(nil), arb.releases...)
}

func landingClaimWithLock(t *testing.T, actor *targetActor, st *tickState) (*landingClaim, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), tickTestTimeout)
	defer cancel()
	unlock, err := actor.lockWork(ctx)
	if err != nil {
		t.Fatalf("acquiring work lock: %v", err)
	}
	defer unlock()
	return actor.claimLanding(context.Background(), st)
}

func landingRecordWithLock(t *testing.T, actor *targetActor, claim landingClaim, pushErr error) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), tickTestTimeout)
	defer cancel()
	unlock, err := actor.lockWork(ctx)
	if err != nil {
		t.Fatalf("acquiring work lock: %v", err)
	}
	defer unlock()
	return actor.recordLanding(claim, pushErr)
}

func landingStageWithLock(t *testing.T, env *tickTestEnv, actor *targetActor, arb failureArbiterRuntime, act actionRuntime, st *tickState) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), tickTestTimeout)
	defer cancel()
	unlock, err := actor.lockWork(ctx)
	if err != nil {
		t.Fatalf("acquiring work lock: %v", err)
	}
	defer unlock()
	return stageLanding(context.Background(), env.svc, arb, act, actor, st)
}

func landingSeedLandActionRaw(t *testing.T, env *tickTestEnv, target string, segID int64, branch, base, head, sha, status string, created time.Time, result *actionResult) int64 {
	t.Helper()
	rawIntent, err := json.Marshal(actionIntent{
		Kind:      actionKindLand,
		Target:    target,
		SegmentID: segID,
		Branch:    branch,
		Base:      base,
		Head:      head,
		SHA:       sha,
	})
	if err != nil {
		t.Fatalf("encoding land intent: %v", err)
	}
	resultJSON := ""
	if result != nil {
		raw, resultErr := json.Marshal(result)
		if resultErr != nil {
			t.Fatalf("encoding action result: %v", resultErr)
		}
		resultJSON = string(raw)
	}
	id, err := env.svc.store.insertAction(env.db, actionRow{
		Repo:    env.repo,
		Target:  target,
		Kind:    actionKindLand,
		Intent:  string(rawIntent),
		Result:  resultJSON,
		Status:  status,
		Created: created,
	})
	if err != nil {
		t.Fatalf("seeding land action: %v", err)
	}
	return id
}

func landingSeedPendingLandAction(t *testing.T, env *tickTestEnv, seg segmentRow, target string, created time.Time, result *actionResult) int64 {
	t.Helper()
	return landingSeedLandActionRaw(t, env, target, seg.ID, seg.Branch, seg.Base, seg.Head, seg.Head, string(actionPending), created, result)
}

func landingClaimFresh(t *testing.T, env *tickTestEnv, checkPR *int) (*targetActor, landingClaim, segmentRow) {
	t.Helper()
	observed := tickTestBase.Add(-time.Hour)
	env.seedTarget("main", "base-0", "base-0", "base-0", tickTestTimePtr(observed), nil)
	seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", checkPR)
	actor := env.ensureActor("main")
	claim, err := landingClaimWithLock(t, actor, &tickState{})
	if err != nil || claim == nil {
		t.Fatalf("claimLanding = (%+v, %v), want claim", claim, err)
	}
	if claim.SegmentID != seg.ID {
		t.Fatalf("claim segment = %d, want %d", claim.SegmentID, seg.ID)
	}
	return actor, *claim, seg
}

// TestLandingClaimConditions checks each landing precondition skips the claim without writing.
func TestLandingClaimConditions(t *testing.T) {
	t.Run("target missing", func(t *testing.T) {
		env := newTickTestEnv(t)
		actor := env.ensureActor("main")
		claim, err := landingClaimWithLock(t, actor, &tickState{})
		if err != nil || claim != nil {
			t.Fatalf("claimLanding = (%+v, %v), want nil, nil", claim, err)
		}
		if lands := landingActionsByKind(env.actions("main"), actionKindLand); len(lands) != 0 {
			t.Errorf("land actions = %+v, want none", lands)
		}
	})

	t.Run("target invalid", func(t *testing.T) {
		env := newTickTestEnv(t)
		invalid := tickTestBase.Add(-time.Minute)
		env.seedTarget("main", "base-0", "base-0", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), &invalid)
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		actor := env.ensureActor("main")
		landingRequireClaimSkipped(t, env, actor, &tickState{}, seg)
	})

	t.Run("target paused", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedTarget("main", "base-0", "base-0", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
		target := env.loadTarget("main")
		since := tickTestBase
		target.Paused = true
		target.PausedSince = &since
		target.PausedReason = "maintenance"
		if err := env.svc.store.updateTarget(env.db, target); err != nil {
			t.Fatalf("pausing target: %v", err)
		}
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		actor := env.ensureActor("main")
		landingRequireClaimSkipped(t, env, actor, &tickState{}, seg)
	})

	t.Run("first open segment not passed", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedTarget("main", "base-0", "base-0", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "checking", nil)
		actor := env.ensureActor("main")
		landingRequireClaimSkipped(t, env, actor, &tickState{}, seg)
	})

	t.Run("target head differs from segment base", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedTarget("main", "other-base", "other-base", "other-base", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		actor := env.ensureActor("main")
		landingRequireClaimSkipped(t, env, actor, &tickState{}, seg)
	})

	t.Run("segment branch changed this round", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedTarget("main", "base-0", "base-0", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		actor := env.ensureActor("main")
		landingRequireClaimSkipped(t, env, actor, &tickState{BranchChanged: []int64{seg.ID}}, seg)
	})

	t.Run("earlier unlanded blocking segment", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedTarget("main", "base-0", "base-0", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
		earlier := env.seedSegment("main", "train/main/earlier", "base-0", "head-0", "passed", nil)
		earlier.Ended = tickTestTimePtr(tickTestBase)
		if err := env.svc.store.updateSegment(env.db, earlier); err != nil {
			t.Fatalf("ending earlier segment: %v", err)
		}
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		actor := env.ensureActor("main")
		landingRequireClaimSkipped(t, env, actor, &tickState{}, seg)
	})

	t.Run("missing GitHub client", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedTarget("main", "base-0", "base-0", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
		env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		env.svc.githubClient = nil
		env.svc.githubFactory = nil
		actor := env.ensureActor("main")
		claim, err := landingClaimWithLock(t, actor, &tickState{})
		if err == nil || claim != nil {
			t.Fatalf("claimLanding with missing client = (%+v, %v), want error", claim, err)
		}
		if lands := landingActionsByKind(env.actions("main"), actionKindLand); len(lands) != 0 {
			t.Errorf("land actions after missing client = %+v, want none", lands)
		}
	})
}

func landingRequireClaimSkipped(t *testing.T, env *tickTestEnv, actor *targetActor, st *tickState, seg segmentRow) {
	t.Helper()
	beforeSeg := env.loadSegment(seg.ID)
	beforeTarget := env.loadTarget("main")
	claim, err := landingClaimWithLock(t, actor, st)
	if err != nil {
		t.Fatalf("claimLanding error = %v, want nil", err)
	}
	if claim != nil {
		t.Fatalf("claimLanding = %+v, want nil", claim)
	}
	if lands := landingActionsByKind(env.actions("main"), actionKindLand); len(lands) != 0 {
		t.Fatalf("land actions after skipped claim = %+v, want none", lands)
	}
	afterSeg := env.loadSegment(seg.ID)
	if afterSeg.State != beforeSeg.State || !landingSameTimePtr(afterSeg.Ended, beforeSeg.Ended) {
		t.Errorf("segment changed after skipped claim: before=%+v after=%+v", beforeSeg, afterSeg)
	}
	afterTarget := env.loadTarget("main")
	if afterTarget.TargetHead != beforeTarget.TargetHead ||
		afterTarget.LastLandedHead != beforeTarget.LastLandedHead ||
		afterTarget.NextBase != beforeTarget.NextBase ||
		afterTarget.Paused != beforeTarget.Paused ||
		!landingSameTimePtr(afterTarget.InvalidAt, beforeTarget.InvalidAt) {
		t.Errorf("target changed after skipped claim: before=%+v after=%+v", beforeTarget, afterTarget)
	}
}

// TestLandingClaimNewAndReusedIntent checks claim timestamps and pending intent reuse.
func TestLandingClaimNewAndReusedIntent(t *testing.T) {
	t.Run("new intent samples clock and writes unknown_at", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedTarget("main", "base-0", "base-0", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		actor := env.ensureActor("main")
		env.clk.Advance(3 * time.Second)
		claim, err := landingClaimWithLock(t, actor, &tickState{})
		if err != nil || claim == nil {
			t.Fatalf("claimLanding = (%+v, %v), want claim", claim, err)
		}
		if claim.ActionID <= 0 || claim.SegmentID != seg.ID || claim.Base != "base-0" || claim.Head != "head-1" {
			t.Errorf("claim = %+v, want segment %d base-0 head-1", claim, seg.ID)
		}
		if claim.PrevUnknownAt != nil {
			t.Errorf("PrevUnknownAt = %v, want nil", claim.PrevUnknownAt)
		}
		wantAt := env.clk.Now()
		row := env.loadAction(claim.ActionID)
		if row.Status != string(actionPending) || row.Target != "main" || !row.Created.Equal(wantAt) {
			t.Fatalf("land action = %+v, want pending target main created %v", row, wantAt)
		}
		result := decodeActionResult(row.Result)
		if result.UnknownAt == nil || !result.UnknownAt.Equal(wantAt) {
			t.Errorf("unknown_at = %v, want %v", result.UnknownAt, wantAt)
		}
		intent, err := decodeActionIntent(row)
		if err != nil || intent.SegmentID != seg.ID || intent.Branch != seg.Branch ||
			intent.Base != seg.Base || intent.Head != seg.Head || intent.SHA != seg.Head {
			t.Errorf("intent = %+v err=%v", intent, err)
		}
		if lands := landingActionsByKind(env.actions("main"), actionKindLand); len(lands) != 1 {
			t.Errorf("land actions = %+v, want one", lands)
		}
	})

	t.Run("target head falls back to last landed head", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedTarget("main", "", "base-0", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		env.gh.setBranch("main", "base-0")
		env.gh.setBranch(seg.Branch, seg.Head)
		gh := newLandingTestGitHub(env.gh)
		env.svc.githubClient = gh
		act := &landingTestActionRuntime{svc: env.svc}
		env.svc.act = act
		arb := &tickTestArbiter{}
		env.svc.arb = arb
		env.svc.tickExtension = newPipelineDeps(env.svc, arb, act)
		actor := env.ensureActor("main")
		claim, err := landingClaimWithLock(t, actor, &tickState{})
		if err != nil || claim == nil {
			t.Fatalf("claimLanding = (%+v, %v), want claim", claim, err)
		}
		if claim.SegmentID != seg.ID || claim.Base != "base-0" || claim.Head != "head-1" {
			t.Errorf("claim = %+v, want segment %d base-0 head-1", claim, seg.ID)
		}
		lands := landingActionsByKind(env.actions("main"), actionKindLand)
		if len(lands) != 1 || lands[0].ID != claim.ActionID || lands[0].Status != string(actionPending) {
			t.Fatalf("land actions = %+v, want one pending %d", lands, claim.ActionID)
		}
		if err := env.svc.TickNow(context.Background(), "main"); err != nil {
			t.Fatalf("TickNow: %v", err)
		}
		attempts := gh.updateAttempts()
		if len(attempts) != 1 || attempts[0].Branch != "main" || attempts[0].SHA != seg.Head {
			t.Errorf("UpdateRef attempts = %+v, want one main %s", attempts, seg.Head)
		}
		if got := env.loadSegment(seg.ID); got.State != "landed" || got.Ended == nil {
			t.Errorf("segment after tick = state %q ended %v, want landed", got.State, got.Ended)
		}
	})

	t.Run("reused intent with unknown_at uses previous", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedTarget("main", "base-0", "base-0", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		oldUnknown := tickTestBase.Add(-25 * time.Second)
		id := landingSeedPendingLandAction(t, env, seg, "main", tickTestBase.Add(-time.Minute), &actionResult{UnknownAt: &oldUnknown})
		actor := env.ensureActor("main")
		env.clk.Advance(4 * time.Second)
		claim, err := landingClaimWithLock(t, actor, &tickState{})
		if err != nil || claim == nil {
			t.Fatalf("claimLanding = (%+v, %v), want claim", claim, err)
		}
		if claim.ActionID != id {
			t.Errorf("ActionID = %d, want reused %d", claim.ActionID, id)
		}
		if claim.PrevUnknownAt == nil || !claim.PrevUnknownAt.Equal(oldUnknown) {
			t.Errorf("PrevUnknownAt = %v, want %v", claim.PrevUnknownAt, oldUnknown)
		}
		row := env.loadAction(id)
		result := decodeActionResult(row.Result)
		if result.UnknownAt == nil || !result.UnknownAt.Equal(env.clk.Now()) {
			t.Errorf("unknown_at = %v, want %v", result.UnknownAt, env.clk.Now())
		}
		if lands := landingActionsByKind(env.actions("main"), actionKindLand); len(lands) != 1 {
			t.Fatalf("land actions = %+v, want one reused", lands)
		}
	})

	t.Run("reused intent without unknown_at uses created", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedTarget("main", "base-0", "base-0", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		created := tickTestBase.Add(-40 * time.Second)
		id := landingSeedPendingLandAction(t, env, seg, "main", created, nil)
		actor := env.ensureActor("main")
		env.clk.Advance(5 * time.Second)
		claim, err := landingClaimWithLock(t, actor, &tickState{})
		if err != nil || claim == nil {
			t.Fatalf("claimLanding = (%+v, %v), want claim", claim, err)
		}
		if claim.ActionID != id {
			t.Errorf("ActionID = %d, want reused %d", claim.ActionID, id)
		}
		if claim.PrevUnknownAt == nil || !claim.PrevUnknownAt.Equal(created) {
			t.Errorf("PrevUnknownAt = %v, want created %v", claim.PrevUnknownAt, created)
		}
		row := env.loadAction(id)
		result := decodeActionResult(row.Result)
		if result.UnknownAt == nil || !result.UnknownAt.Equal(env.clk.Now()) {
			t.Errorf("unknown_at = %v, want %v", result.UnknownAt, env.clk.Now())
		}
	})

	t.Run("ignores other tickState fields", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedTarget("main", "base-0", "base-0", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		actor := env.ensureActor("main")
		invalid := tickTestBase
		st := &tickState{
			Target: targetRow{InvalidAt: &invalid, Paused: true},
			At:     tickTestBase.Add(-time.Hour),
		}
		claim, err := landingClaimWithLock(t, actor, st)
		if err != nil || claim == nil {
			t.Fatalf("claimLanding = (%+v, %v), want claim", claim, err)
		}
		if claim.SegmentID != seg.ID {
			t.Errorf("claim segment = %d, want %d", claim.SegmentID, seg.ID)
		}
		if lands := landingActionsByKind(env.actions("main"), actionKindLand); len(lands) != 1 {
			t.Errorf("land actions = %+v, want one", lands)
		}
	})
}

// TestLandingStageClaimsPushesRecords checks the stage push flow, retry and pushes skipped on failed claims.
func TestLandingStageClaimsPushesRecords(t *testing.T) {
	t.Run("success records landing and cleanup actions", func(t *testing.T) {
		env := newTickTestEnv(t)
		observed := tickTestBase.Add(-time.Hour)
		env.seedTarget("main", "base-0", "base-0", "base-0", tickTestTimePtr(observed), nil)
		pr := 301
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", &pr)
		actor := env.ensureActor("main")
		gh := newLandingTestGitHub(env.gh)
		env.svc.githubClient = gh
		act := &landingTestActionRuntime{svc: env.svc}
		env.svc.act = act
		arb := &tickTestArbiter{}
		env.svc.arb = arb

		var (
			duringRows      []actionRow
			duringRowsErr   error
			duringSeg       segmentRow
			duringSegFound  bool
			duringSegErr    error
			duringTarget    targetRow
			duringTargetOK  bool
			duringTargetErr error
		)
		gh.setUpdateFn(func(context.Context, string, string) error {
			duringRows, duringRowsErr = func() ([]actionRow, error) {
				var rows []actionRow
				err := env.db.Table("train_actions").
					Where("repo = ? AND target = ? AND kind = ?", env.repo, "main", actionKindLand).
					Order("id ASC").Find(&rows).Error
				return rows, err
			}()
			duringSeg, duringSegFound, duringSegErr = env.svc.store.segmentByID(env.db, env.repo, seg.ID)
			duringTarget, duringTargetOK, duringTargetErr = env.svc.store.targetByKey(env.db, env.repo, "main")
			return nil
		})

		if err := landingStageWithLock(t, env, actor, arb, act, &tickState{}); err != nil {
			t.Fatalf("stageLanding: %v", err)
		}
		if duringRowsErr != nil || len(duringRows) != 1 {
			t.Fatalf("land actions during UpdateRef = %+v err=%v, want one", duringRows, duringRowsErr)
		}
		if duringRows[0].Status != string(actionPending) || !duringRows[0].Created.Equal(tickTestBase) {
			t.Errorf("land action during UpdateRef = %+v, want pending created %v", duringRows[0], tickTestBase)
		}
		if intent, err := decodeActionIntent(duringRows[0]); err != nil || intent.SegmentID != seg.ID || intent.SHA != seg.Head {
			t.Errorf("land intent during UpdateRef = %+v err=%v", intent, err)
		}
		if duringSegErr != nil || !duringSegFound || duringSeg.State != "passed" || duringSeg.Ended != nil {
			t.Errorf("segment during UpdateRef = %+v found=%v err=%v, want passed", duringSeg, duringSegFound, duringSegErr)
		}
		if duringTargetErr != nil || !duringTargetOK || duringTarget.TargetHead != "base-0" || duringTarget.LastLandedHead != "base-0" {
			t.Errorf("target during UpdateRef = %+v found=%v err=%v, want base-0", duringTarget, duringTargetOK, duringTargetErr)
		}

		attempts := gh.updateAttempts()
		if len(attempts) != 1 || attempts[0].Branch != "main" || attempts[0].SHA != "head-1" {
			t.Errorf("UpdateRef attempts = %+v, want one main head-1", attempts)
		}
		got := env.loadSegment(seg.ID)
		if got.State != "landed" || got.Ended == nil || !got.Ended.Equal(tickTestBase) {
			t.Errorf("segment after landing = %+v, want landed at %v", got, tickTestBase)
		}
		target := env.loadTarget("main")
		if target.TargetHead != "head-1" || target.LastLandedHead != "head-1" || target.NextBase != "head-1" {
			t.Errorf("target heads = %q/%q/%q, want head-1", target.TargetHead, target.LastLandedHead, target.NextBase)
		}
		if target.ObservedAt == nil || !target.ObservedAt.Equal(tickTestBase) || !target.Updated.Equal(tickTestBase) {
			t.Errorf("target times = %v/%v, want %v", target.ObservedAt, target.Updated, tickTestBase)
		}
		landRow := env.loadAction(duringRows[0].ID)
		if landRow.Status != string(actionDone) || landRow.Finished == nil || !landRow.Finished.Equal(tickTestBase) {
			t.Errorf("land action = %+v, want done", landRow)
		}
		if res := decodeActionResult(landRow.Result); res.HeadSHA != "head-1" {
			t.Errorf("land result = %+v, want head_sha head-1", res)
		}
		events := env.events("main")
		if len(events) != 1 || events[0].Type != "segment_landed" || events[0].SegmentID != seg.ID ||
			events[0].Base != "base-0" || events[0].Head != "head-1" || !events[0].At.Equal(tickTestBase) ||
			events[0].DurationSeconds != 5 {
			t.Errorf("events = %+v, want segment_landed duration 5", events)
		}
		actions := env.actions("main")
		closes := landingActionsByKind(actions, actionKindCloseCheckRequest)
		if len(closes) != 1 || closes[0].Status != string(actionPending) ||
			closes[0].Repo != env.repo || closes[0].Target != "main" || !closes[0].Created.Equal(tickTestBase) {
			t.Fatalf("close_check_request actions = %+v, want one pending", closes)
		}
		var closeIntent closeCheckRequestIntent
		if err := json.Unmarshal([]byte(closes[0].Intent), &closeIntent); err != nil || closeIntent.Number != pr ||
			closeIntent.Branch != seg.Branch || closeIntent.Head != seg.Head {
			t.Errorf("close intent = %+v err=%v", closeIntent, err)
		}
		deletes := landingActionsByKind(actions, actionKindDeleteBranch)
		if len(deletes) != 1 || deletes[0].Status != string(actionPending) ||
			deletes[0].Repo != env.repo || deletes[0].Target != "main" || !deletes[0].Created.Equal(tickTestBase) {
			t.Fatalf("delete_branch actions = %+v, want one pending", deletes)
		}
		if intent, err := decodeActionIntent(deletes[0]); err != nil || intent.SegmentID != seg.ID ||
			intent.Branch != seg.Branch || intent.Head != seg.Head {
			t.Errorf("delete intent = %+v err=%v", intent, err)
		}
		enqueued := act.enqueuedCalls()
		if len(enqueued) != 1 || enqueued[0].repo != env.repo || enqueued[0].intent.Kind != actionKindDeleteBranch ||
			enqueued[0].intent.Target != "main" || enqueued[0].intent.SegmentID != seg.ID || !enqueued[0].created.Equal(tickTestBase) {
			t.Errorf("enqueued = %+v, want one delete_branch", enqueued)
		}
		if act.kickCount() != 1 {
			t.Errorf("act kicks = %d, want 1", act.kickCount())
		}
		if releases := landingArbReleases(arb); len(releases) != 1 || releases[0] != int(seg.ID) {
			t.Errorf("arbiter releases = %v, want [%d]", releases, seg.ID)
		}
	})

	t.Run("claim skipped does not push", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedTarget("main", "base-0", "base-0", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "checking", nil)
		actor := env.ensureActor("main")
		gh := newLandingTestGitHub(env.gh)
		env.svc.githubClient = gh
		act := &landingTestActionRuntime{svc: env.svc}
		arb := &tickTestArbiter{}
		if err := landingStageWithLock(t, env, actor, arb, act, &tickState{}); err != nil {
			t.Fatalf("stageLanding: %v", err)
		}
		if attempts := gh.updateAttempts(); len(attempts) != 0 {
			t.Errorf("UpdateRef attempts = %+v, want none", attempts)
		}
		if got := env.loadSegment(seg.ID); got.State != "checking" || got.Ended != nil {
			t.Errorf("segment = %+v, want unchanged", got)
		}
		if actions := env.actions("main"); len(actions) != 0 {
			t.Errorf("actions = %+v, want none", actions)
		}
		if events := env.events("main"); len(events) != 0 {
			t.Errorf("events = %+v, want none", events)
		}
		if releases := landingArbReleases(arb); len(releases) != 0 || act.kickCount() != 0 {
			t.Errorf("releases = %v kicks = %d, want none", releases, act.kickCount())
		}
	})

	t.Run("missing GitHub client returns error", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedTarget("main", "base-0", "base-0", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
		env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		env.svc.githubClient = nil
		env.svc.githubFactory = nil
		actor := env.ensureActor("main")
		if err := landingStageWithLock(t, env, actor, &tickTestArbiter{}, &landingTestActionRuntime{svc: env.svc}, &tickState{}); err == nil {
			t.Fatal("stageLanding without client = nil, want error")
		}
		if actions := env.actions("main"); len(actions) != 0 {
			t.Errorf("actions = %+v, want none", actions)
		}
	})

	t.Run("conflict fails intent and retry succeeds", func(t *testing.T) {
		env := newTickTestEnv(t)
		observed := tickTestBase.Add(-time.Hour)
		env.seedTarget("main", "base-0", "base-0", "base-0", tickTestTimePtr(observed), nil)
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		actor := env.ensureActor("main")
		gh := newLandingTestGitHub(env.gh)
		gh.setUpdateErr(&github.Error{Kind: github.Conflict, Status: 422, Message: "Update is not a fast forward", CurrentHead: "remote-head"})
		env.svc.githubClient = gh
		act := &landingTestActionRuntime{svc: env.svc}
		env.svc.act = act
		arb := &tickTestArbiter{}

		if err := landingStageWithLock(t, env, actor, arb, act, &tickState{}); err != nil {
			t.Fatalf("first stageLanding: %v", err)
		}
		lands := landingActionsByKind(env.actions("main"), actionKindLand)
		if len(lands) != 1 || lands[0].Status != string(actionFailed) || lands[0].Finished == nil || !lands[0].Finished.Equal(tickTestBase) {
			t.Fatalf("land actions after conflict = %+v, want one failed", lands)
		}
		res := decodeActionResult(lands[0].Result)
		if res.ErrorKind != "conflict" || res.ConflictHead != "remote-head" || res.Error == "" || res.UnknownAt != nil {
			t.Errorf("conflict result = %+v, want conflict remote-head", res)
		}
		if got := env.loadSegment(seg.ID); got.State != "passed" || got.Ended != nil {
			t.Errorf("segment after conflict = %+v, want passed", got)
		}
		target := env.loadTarget("main")
		if target.TargetHead != "base-0" || target.LastLandedHead != "base-0" || target.ObservedAt == nil || !target.ObservedAt.Equal(observed) {
			t.Errorf("target after conflict = %+v, want unchanged baseline", target)
		}
		if events := env.events("main"); len(events) != 0 {
			t.Errorf("events after conflict = %+v, want none", events)
		}
		if len(act.enqueuedCalls()) != 0 || act.kickCount() != 0 || len(landingArbReleases(arb)) != 0 {
			t.Errorf("cleanup ran on failed landing: enqueued=%v kicks=%d releases=%v", act.enqueuedCalls(), act.kickCount(), landingArbReleases(arb))
		}

		gh.setUpdateErr(nil)
		if err := landingStageWithLock(t, env, actor, arb, act, &tickState{}); err != nil {
			t.Fatalf("retry stageLanding: %v", err)
		}
		if attempts := gh.updateAttempts(); len(attempts) != 2 || attempts[1].Branch != "main" || attempts[1].SHA != "head-1" {
			t.Errorf("UpdateRef attempts = %+v, want two", attempts)
		}
		lands = landingActionsByKind(env.actions("main"), actionKindLand)
		if len(lands) != 2 || lands[0].Status != string(actionFailed) || lands[1].Status != string(actionDone) {
			t.Fatalf("land actions after retry = %+v, want failed then done", lands)
		}
		if res := decodeActionResult(lands[1].Result); res.HeadSHA != "head-1" {
			t.Errorf("retry land result = %+v, want head_sha head-1", res)
		}
		if got := env.loadSegment(seg.ID); got.State != "landed" {
			t.Errorf("segment after retry = %+v, want landed", got)
		}
		if target := env.loadTarget("main"); target.TargetHead != "head-1" || target.LastLandedHead != "head-1" {
			t.Errorf("target after retry = %+v, want head-1", target)
		}
		if events := env.events("main"); len(events) != 1 || events[0].Type != "segment_landed" {
			t.Errorf("events after retry = %+v, want one segment_landed", events)
		}
		actions := env.actions("main")
		if len(landingActionsByKind(actions, actionKindCloseCheckRequest)) != 0 {
			t.Errorf("unexpected close_check_request without check pr: %+v", actions)
		}
		if deletes := landingActionsByKind(actions, actionKindDeleteBranch); len(deletes) != 1 || deletes[0].Status != string(actionPending) {
			t.Errorf("delete_branch actions = %+v, want one", deletes)
		}
		if len(act.enqueuedCalls()) != 1 || act.kickCount() != 1 {
			t.Errorf("enqueued=%v kicks=%d, want one each", act.enqueuedCalls(), act.kickCount())
		}
		if releases := landingArbReleases(arb); len(releases) != 1 || releases[0] != int(seg.ID) {
			t.Errorf("arbiter releases = %v, want [%d]", releases, seg.ID)
		}
	})
}

// TestLandRecordFailurePaths checks determinate failures, unknown results and validation errors.
func TestLandRecordFailurePaths(t *testing.T) {
	classify := []struct {
		name         string
		pushErr      error
		wantKind     string
		wantConflict string
		wantStatus   int
		wantCode     apperr.Code
	}{
		{
			name:         "conflict with remote head",
			pushErr:      &github.Error{Kind: github.Conflict, Status: 422, Message: "not fast forward", CurrentHead: "remote-head"},
			wantKind:     "conflict",
			wantConflict: "remote-head",
		},
		{
			name:     "conflict at base",
			pushErr:  &github.Error{Kind: github.Conflict, Status: 422, Message: "not fast forward", CurrentHead: "base-0"},
			wantKind: "github-error",
		},
		{
			name:     "not sent",
			pushErr:  &github.Error{Kind: github.GitHub, Status: 0, Message: "dial failed"},
			wantKind: "not-sent",
		},
		{
			name:       "branch protected",
			pushErr:    &github.Error{Kind: github.BranchProtected, Status: 422, Message: "protected"},
			wantKind:   "branch-protected",
			wantStatus: 409,
			wantCode:   apperr.BranchProtected,
		},
		{
			name:       "auth error",
			pushErr:    &github.Error{Kind: github.Auth, Status: 403, Message: "Forbidden"},
			wantKind:   "auth-error",
			wantStatus: 502,
			wantCode:   apperr.AuthError,
		},
		{
			name:       "not found",
			pushErr:    &github.Error{Kind: github.NotFound, Status: 404, Message: "missing"},
			wantKind:   "not-found",
			wantStatus: 404,
			wantCode:   apperr.NotFound,
		},
		{
			name:     "rate limited",
			pushErr:  &github.Error{Kind: github.RateLimited, Status: 429, Message: "slow down"},
			wantKind: "rate-limited",
		},
		{
			name:     "github error",
			pushErr:  &github.Error{Kind: github.GitHub, Status: 502, Message: "bad gateway"},
			wantKind: "github-error",
		},
	}
	for _, tc := range classify {
		t.Run(tc.name, func(t *testing.T) {
			env := newTickTestEnv(t)
			actor, claim, seg := landingClaimFresh(t, env, nil)
			err := landingRecordWithLock(t, actor, claim, tc.pushErr)
			if tc.wantStatus != 0 {
				tickTestRequireProblem(t, err, tc.wantStatus, tc.wantCode)
			} else if err != nil {
				t.Fatalf("recordLanding error = %v, want nil", err)
			}
			row := env.loadAction(claim.ActionID)
			if row.Status != string(actionFailed) || row.Finished == nil || !row.Finished.Equal(tickTestBase) {
				t.Fatalf("land action = %+v, want failed with finished", row)
			}
			res := decodeActionResult(row.Result)
			if res.ErrorKind != tc.wantKind || res.ConflictHead != tc.wantConflict || res.Error == "" || res.UnknownAt != nil {
				t.Errorf("result = %+v, want kind %q conflict %q", res, tc.wantKind, tc.wantConflict)
			}
			if tc.wantKind == "branch-protected" && res.Error != "protected" {
				t.Errorf("branch-protected result error = %q, want GitHub message %q", res.Error, "protected")
			}
			if got := env.loadSegment(seg.ID); got.State != "passed" || got.Ended != nil {
				t.Errorf("segment = %+v, want passed", got)
			}
			target := env.loadTarget("main")
			if target.TargetHead != "base-0" || target.LastLandedHead != "base-0" {
				t.Errorf("target = %+v, want unchanged base-0", target)
			}
			events := env.events("main")
			if tc.wantKind == "branch-protected" {
				if len(events) != 1 || events[0].Type != "segment_blocked" || events[0].SegmentID != seg.ID {
					t.Errorf("events = %+v, want one segment_blocked for segment %d", events, seg.ID)
				}
			} else if len(events) != 0 {
				t.Errorf("events = %+v, want none", events)
			}
			if actions := env.actions("main"); len(actions) != 1 {
				t.Errorf("actions = %+v, want only the land intent", actions)
			}
		})
	}

	t.Run("unknown result keeps pending intent", func(t *testing.T) {
		env := newTickTestEnv(t)
		actor, claim, seg := landingClaimFresh(t, env, nil)
		env.clk.Advance(10 * time.Second)
		pushErr := &github.Error{Kind: github.GitHub, Status: 502, Message: "bad gateway", MayHaveSucceeded: true}
		if err := landingRecordWithLock(t, actor, claim, pushErr); err != nil {
			t.Fatalf("recordLanding unknown: %v", err)
		}
		row := env.loadAction(claim.ActionID)
		if row.Status != string(actionPending) || row.Finished != nil {
			t.Fatalf("intent = status %q finished %v, want pending", row.Status, row.Finished)
		}
		res := decodeActionResult(row.Result)
		if res.UnknownAt == nil || !res.UnknownAt.Equal(tickTestBase) || res.ErrorKind != "" {
			t.Errorf("result = %+v, want unchanged unknown_at %v", res, tickTestBase)
		}
		if got := env.loadSegment(seg.ID); got.State != "passed" || got.Ended != nil {
			t.Errorf("segment = %+v, want passed", got)
		}
		if events := env.events("main"); len(events) != 0 {
			t.Errorf("events = %+v, want none", events)
		}
	})

	t.Run("canceled push is unknown", func(t *testing.T) {
		env := newTickTestEnv(t)
		actor, claim, seg := landingClaimFresh(t, env, nil)
		if err := landingRecordWithLock(t, actor, claim, context.Canceled); err != nil {
			t.Fatalf("recordLanding canceled: %v", err)
		}
		row := env.loadAction(claim.ActionID)
		if row.Status != string(actionPending) || row.Finished != nil {
			t.Fatalf("intent = status %q finished %v, want pending", row.Status, row.Finished)
		}
		if res := decodeActionResult(row.Result); res.UnknownAt == nil || !res.UnknownAt.Equal(tickTestBase) || res.ErrorKind != "" {
			t.Errorf("result = %+v, want unchanged unknown_at", res)
		}
		if got := env.loadSegment(seg.ID); got.State != "passed" {
			t.Errorf("segment = %+v, want passed", got)
		}
	})

	t.Run("determinate failure after previous unknown restores unknown_at", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedTarget("main", "base-0", "base-0", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		oldUnknown := tickTestBase.Add(-30 * time.Second)
		id := landingSeedPendingLandAction(t, env, seg, "main", tickTestBase.Add(-time.Minute), &actionResult{UnknownAt: &oldUnknown})
		actor := env.ensureActor("main")
		claim, err := landingClaimWithLock(t, actor, &tickState{})
		if err != nil || claim == nil || claim.PrevUnknownAt == nil {
			t.Fatalf("claimLanding = (%+v, %v), want claim with PrevUnknownAt", claim, err)
		}
		if err := landingRecordWithLock(t, actor, *claim, &github.Error{Kind: github.Auth, Status: 403, Message: "Forbidden"}); err != nil {
			t.Fatalf("recordLanding failure after unknown: %v", err)
		}
		row := env.loadAction(id)
		if row.Status != string(actionPending) || row.Finished != nil {
			t.Fatalf("intent = status %q finished %v, want pending", row.Status, row.Finished)
		}
		res := decodeActionResult(row.Result)
		if res.UnknownAt == nil || !res.UnknownAt.Equal(oldUnknown) || res.ErrorKind != "" {
			t.Errorf("result = %+v, want restored unknown_at %v", res, oldUnknown)
		}
		if got := env.loadSegment(seg.ID); got.State != "passed" || got.Ended != nil {
			t.Errorf("segment = %+v, want passed", got)
		}
		if events := env.events("main"); len(events) != 0 {
			t.Errorf("events = %+v, want none", events)
		}
	})

	t.Run("ended intent rejected", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedTarget("main", "base-0", "base-0", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		actionID := landingSeedLandActionRaw(t, env, "main", seg.ID, seg.Branch, seg.Base, seg.Head, seg.Head, string(actionDone), tickTestBase.Add(-time.Minute), &actionResult{HeadSHA: seg.Head})
		actor := env.ensureActor("main")
		beforeTarget := env.loadTarget("main")
		claim := landingClaim{ActionID: actionID, SegmentID: seg.ID, Base: seg.Base, Head: seg.Head}
		if err := landingRecordWithLock(t, actor, claim, nil); err == nil {
			t.Fatal("recordLanding = nil, want error for ended intent")
		}
		if got := env.loadSegment(seg.ID); got.State != "passed" || got.Ended != nil {
			t.Errorf("segment = %+v, want unchanged", got)
		}
		afterTarget := env.loadTarget("main")
		if afterTarget.TargetHead != beforeTarget.TargetHead || afterTarget.LastLandedHead != beforeTarget.LastLandedHead || afterTarget.NextBase != beforeTarget.NextBase {
			t.Errorf("target changed: before=%+v after=%+v", beforeTarget, afterTarget)
		}
		if row := env.loadAction(actionID); row.Status != string(actionDone) {
			t.Errorf("intent status = %q, want unchanged done", row.Status)
		}
		if events := env.events("main"); len(events) != 0 {
			t.Errorf("events = %+v, want none", events)
		}
	})

	t.Run("ended segment rejected", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedTarget("main", "base-0", "base-0", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		actionID := landingSeedPendingLandAction(t, env, seg, "main", tickTestBase, &actionResult{UnknownAt: tickTestTimePtr(tickTestBase)})
		segRow := env.loadSegment(seg.ID)
		segRow.State = "voided"
		segRow.Ended = tickTestTimePtr(tickTestBase)
		if err := env.svc.store.updateSegment(env.db, segRow); err != nil {
			t.Fatalf("voiding segment: %v", err)
		}
		actor := env.ensureActor("main")
		beforeTarget := env.loadTarget("main")
		claim := landingClaim{ActionID: actionID, SegmentID: seg.ID, Base: seg.Base, Head: seg.Head}
		if err := landingRecordWithLock(t, actor, claim, nil); err == nil {
			t.Fatal("recordLanding = nil, want error for ended segment")
		}
		if got := env.loadSegment(seg.ID); got.State != "voided" || got.Ended == nil {
			t.Errorf("segment = %+v, want unchanged voided", got)
		}
		afterTarget := env.loadTarget("main")
		if afterTarget.TargetHead != beforeTarget.TargetHead || afterTarget.LastLandedHead != beforeTarget.LastLandedHead {
			t.Errorf("target changed: before=%+v after=%+v", beforeTarget, afterTarget)
		}
		if row := env.loadAction(actionID); row.Status != string(actionPending) {
			t.Errorf("intent status = %q, want unchanged pending", row.Status)
		}
		if events := env.events("main"); len(events) != 0 {
			t.Errorf("events = %+v, want none", events)
		}
	})
}

// TestLandingIntentMatchingAndRetry checks pending intent matching and claim ownership.
func TestLandingIntentMatchingAndRetry(t *testing.T) {
	t.Run("pending matching by segment and head", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedTarget("main", "base-0", "base-0", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
		seg1 := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		seg2 := env.seedSegment("main", "train/main/2", "head-1", "head-2", "passed", nil)
		other := landingSeedLandActionRaw(t, env, "main", seg2.ID, seg2.Branch, seg2.Base, seg2.Head, seg2.Head, string(actionPending), tickTestBase.Add(-3*time.Minute), nil)
		match := landingSeedLandActionRaw(t, env, "main", seg1.ID, seg1.Branch, seg1.Base, seg1.Head, seg1.Head, string(actionPending), tickTestBase.Add(-2*time.Minute), nil)
		legacy := landingSeedLandActionRaw(t, env, "main", 0, "", "", "legacy-head", "", string(actionPending), tickTestBase.Add(-time.Minute), nil)

		found, err := findPendingLandAction(env.svc.store, env.db, env.repo, "main", seg1.ID, seg1.Head)
		if err != nil || found == nil || found.ID != match {
			t.Fatalf("findPendingLandAction = %+v err=%v, want %d", found, err, match)
		}
		if found, err := findPendingLandAction(env.svc.store, env.db, env.repo, "main", seg1.ID, "other-head"); err != nil || found != nil {
			t.Errorf("findPendingLandAction wrong head = %+v err=%v, want nil", found, err)
		}
		if found, err := findPendingLandAction(env.svc.store, env.db, env.repo, "main", seg1.ID, "legacy-head"); err != nil || found == nil || found.ID != legacy {
			t.Errorf("findPendingLandAction legacy = %+v err=%v, want %d", found, err, legacy)
		}
		if found, err := findPendingLandAction(env.svc.store, env.db, env.repo, "main", seg2.ID, seg2.Head); err != nil || found == nil || found.ID != other {
			t.Errorf("findPendingLandAction seg2 = %+v err=%v, want %d", found, err, other)
		}
		if !landIntentMatches(actionIntent{SegmentID: seg1.ID, SHA: "head-1"}, seg1.ID, "head-1") {
			t.Error("landIntentMatches rejected matching segment and head")
		}
		if landIntentMatches(actionIntent{SegmentID: seg1.ID, SHA: "head-1"}, seg1.ID, "other-head") {
			t.Error("landIntentMatches accepted mismatched head")
		}
		if !landIntentMatches(actionIntent{SegmentID: seg1.ID, SHA: "head-1"}, seg1.ID, "") {
			t.Error("landIntentMatches rejected empty head for matching segment")
		}
		if !landIntentMatches(actionIntent{Head: "legacy-head"}, seg1.ID, "legacy-head") {
			t.Error("landIntentMatches rejected matching legacy head")
		}
		if landIntentMatches(actionIntent{Head: "legacy-head"}, seg1.ID, "") {
			t.Error("landIntentMatches accepted legacy intent with empty head")
		}
	})

	t.Run("claim reuses own pending intent and ignores other segments", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedTarget("main", "base-0", "base-0", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		oldResult := actionResult{UnknownAt: tickTestTimePtr(tickTestBase.Add(-15 * time.Second))}
		otherID := landingSeedLandActionRaw(t, env, "main", seg.ID+100, "train/main/other", "base-0", "other-head", "other-head", string(actionPending), tickTestBase.Add(-time.Minute), &oldResult)
		actor := env.ensureActor("main")

		claim, err := landingClaimWithLock(t, actor, &tickState{})
		if err != nil || claim == nil {
			t.Fatalf("claimLanding = (%+v, %v), want claim", claim, err)
		}
		if claim.ActionID == otherID {
			t.Fatalf("claim reused unrelated land intent %d", otherID)
		}
		if lands := landingActionsByKind(env.actions("main"), actionKindLand); len(lands) != 2 {
			t.Fatalf("land actions = %+v, want two", lands)
		}
		if other := env.loadAction(otherID); other.Status != string(actionPending) || decodeActionResult(other.Result).UnknownAt == nil ||
			!decodeActionResult(other.Result).UnknownAt.Equal(tickTestBase.Add(-15*time.Second)) {
			t.Errorf("unrelated land intent changed: %+v", other)
		}
		createdAt := claim.ActionID
		env.clk.Advance(2 * time.Second)
		again, err := landingClaimWithLock(t, actor, &tickState{})
		if err != nil || again == nil {
			t.Fatalf("second claimLanding = (%+v, %v), want claim", again, err)
		}
		if again.ActionID != createdAt {
			t.Errorf("second claim action = %d, want reused %d", again.ActionID, createdAt)
		}
		if again.PrevUnknownAt == nil || !again.PrevUnknownAt.Equal(tickTestBase) {
			t.Errorf("PrevUnknownAt = %v, want %v", again.PrevUnknownAt, tickTestBase)
		}
		if lands := landingActionsByKind(env.actions("main"), actionKindLand); len(lands) != 2 {
			t.Errorf("land actions after reuse = %+v, want two", lands)
		}
		if row := env.loadAction(createdAt); row.Status != string(actionPending) {
			t.Errorf("reused action status = %q, want pending", row.Status)
		}
	})
}

// TestLandUnknownLandingSegmentLookup checks unknown landing lookup and timeout handling.
func TestLandUnknownLandingSegmentLookup(t *testing.T) {
	t.Run("returns nil without pending intent", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedTarget("main", "base-0", "base-0", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
		env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		seg, row, err := findUnknownLandingSegment(env.svc.store, env.db, env.repo, "main")
		if err != nil || seg != nil || row != nil {
			t.Fatalf("findUnknownLandingSegment = (%+v, %+v, %v), want nil, nil, nil", seg, row, err)
		}
	})

	t.Run("returns passed segment with pending intent", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedTarget("main", "base-0", "base-0", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		rowID := landingSeedPendingLandAction(t, env, seg, "main", tickTestBase, &actionResult{UnknownAt: tickTestTimePtr(tickTestBase)})
		unknownSeg, unknownRow, err := findUnknownLandingSegment(env.svc.store, env.db, env.repo, "main")
		if err != nil || unknownSeg == nil || unknownRow == nil {
			t.Fatalf("findUnknownLandingSegment = (%+v, %+v, %v), want segment and row", unknownSeg, unknownRow, err)
		}
		if unknownSeg.ID != seg.ID || unknownRow.ID != rowID {
			t.Errorf("findUnknownLandingSegment = segment %d row %d, want %d/%d", unknownSeg.ID, unknownRow.ID, seg.ID, rowID)
		}
	})

	t.Run("ignores when first open is not passed", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedTarget("main", "base-0", "base-0", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "checking", nil)
		landingSeedPendingLandAction(t, env, seg, "main", tickTestBase, &actionResult{UnknownAt: tickTestTimePtr(tickTestBase)})
		unknownSeg, unknownRow, err := findUnknownLandingSegment(env.svc.store, env.db, env.repo, "main")
		if err != nil || unknownSeg != nil || unknownRow != nil {
			t.Fatalf("findUnknownLandingSegment = (%+v, %+v, %v), want nil, nil, nil", unknownSeg, unknownRow, err)
		}
	})

	t.Run("stage push timeout is unknown", func(t *testing.T) {
		env := newTickTestEnv(t)
		observed := tickTestBase.Add(-time.Hour)
		env.seedTarget("main", "base-0", "base-0", "base-0", tickTestTimePtr(observed), nil)
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		actor := env.ensureActor("main")
		gh := newLandingTestGitHub(env.gh)
		env.svc.pushTimeout = 20 * time.Millisecond
		env.svc.githubClient = gh
		act := &landingTestActionRuntime{svc: env.svc}
		env.svc.act = act
		arb := &tickTestArbiter{}
		var hadDeadline bool
		gh.setUpdateFn(func(ctx context.Context, _, _ string) error {
			_, hadDeadline = ctx.Deadline()
			<-ctx.Done()
			return ctx.Err()
		})
		if err := landingStageWithLock(t, env, actor, arb, act, &tickState{}); err != nil {
			t.Fatalf("stageLanding timeout: %v", err)
		}
		if !hadDeadline {
			t.Error("UpdateRef context had no deadline")
		}
		if attempts := gh.updateAttempts(); len(attempts) != 1 {
			t.Fatalf("UpdateRef attempts = %+v, want one", attempts)
		}
		lands := landingActionsByKind(env.actions("main"), actionKindLand)
		if len(lands) != 1 || lands[0].Status != string(actionPending) || lands[0].Finished != nil {
			t.Fatalf("land actions = %+v, want one pending", lands)
		}
		if res := decodeActionResult(lands[0].Result); res.UnknownAt == nil || !res.UnknownAt.Equal(tickTestBase) || res.ErrorKind != "" {
			t.Errorf("result = %+v, want unknown_at %v", res, tickTestBase)
		}
		if got := env.loadSegment(seg.ID); got.State != "passed" || got.Ended != nil {
			t.Errorf("segment = %+v, want passed", got)
		}
		target := env.loadTarget("main")
		if target.TargetHead != "base-0" || target.LastLandedHead != "base-0" || target.ObservedAt == nil || !target.ObservedAt.Equal(observed) {
			t.Errorf("target = %+v, want unchanged", target)
		}
		if events := env.events("main"); len(events) != 0 {
			t.Errorf("events = %+v, want none", events)
		}
		if len(act.enqueuedCalls()) != 0 || act.kickCount() != 0 || len(landingArbReleases(arb)) != 0 {
			t.Errorf("cleanup ran after unknown result: enqueued=%v kicks=%d releases=%v", act.enqueuedCalls(), act.kickCount(), landingArbReleases(arb))
		}
	})
}

// TestCompleteLandingIdempotentAndCleanupActions checks completion, cleanup actions and idempotence.
func TestCompleteLandingIdempotentAndCleanupActions(t *testing.T) {
	t.Run("completes with event cleanup and matching intents", func(t *testing.T) {
		env := newTickTestEnv(t)
		observed := tickTestBase.Add(-time.Hour)
		env.seedTarget("main", "base-0", "base-0", "base-0", tickTestTimePtr(observed), nil)
		target := env.loadTarget("main")
		target.BrokenAt = tickTestTimePtr(tickTestBase.Add(-time.Hour))
		target.BrokenHead = "base-0"
		if err := env.svc.store.updateTarget(env.db, target); err != nil {
			t.Fatalf("marking target broken: %v", err)
		}
		pr := 401
		seg1 := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", &pr)
		seg2 := env.seedSegment("main", "train/main/2", "head-1", "head-2", "checking", nil)
		oldUnknown := tickTestBase.Add(-5 * time.Second)
		intent1 := landingSeedLandActionRaw(t, env, "main", seg1.ID, seg1.Branch, seg1.Base, seg1.Head, seg1.Head, string(actionPending), tickTestBase.Add(-time.Minute), &actionResult{UnknownAt: &oldUnknown})
		intent2 := landingSeedLandActionRaw(t, env, "main", seg1.ID, seg1.Branch, seg1.Base, seg1.Head, seg1.Head, string(actionPending), tickTestBase.Add(-30*time.Second), nil)
		other := landingSeedLandActionRaw(t, env, "main", seg2.ID, seg2.Branch, seg2.Base, seg2.Head, seg2.Head, string(actionPending), tickTestBase.Add(-time.Minute), nil)
		actor := env.ensureActor("main")
		act := &landingTestActionRuntime{svc: env.svc}
		env.svc.act = act

		_, err := actor.commit(context.Background(), func(tx *gorm.DB, b *eventBatch) error {
			return completeLandingTx(context.Background(), env.svc, act, tx, env.repo, "main", seg1.ID, tickTestBase, b)
		})
		if err != nil {
			t.Fatalf("completeLandingTx: %v", err)
		}
		if got := env.loadSegment(seg1.ID); got.State != "landed" || got.Ended == nil || !got.Ended.Equal(tickTestBase) {
			t.Errorf("seg1 = %+v, want landed", got)
		}
		if got := env.loadSegment(seg2.ID); got.State != "checking" || got.Ended != nil {
			t.Errorf("seg2 = %+v, want unchanged", got)
		}
		target = env.loadTarget("main")
		if target.TargetHead != "head-1" || target.LastLandedHead != "head-1" || target.NextBase != "head-2" {
			t.Errorf("target heads = %q/%q/%q, want head-1/head-1/head-2", target.TargetHead, target.LastLandedHead, target.NextBase)
		}
		if target.ObservedAt == nil || !target.ObservedAt.Equal(tickTestBase) || !target.Updated.Equal(tickTestBase) {
			t.Errorf("target times = %v/%v, want %v", target.ObservedAt, target.Updated, tickTestBase)
		}
		if target.FixSegmentID == nil || *target.FixSegmentID != seg1.ID {
			t.Errorf("FixSegmentID = %v, want %d", target.FixSegmentID, seg1.ID)
		}
		events := env.events("main")
		if len(events) != 1 || events[0].Type != "segment_landed" || events[0].SegmentID != seg1.ID ||
			events[0].Base != "base-0" || events[0].Head != "head-1" || !events[0].At.Equal(tickTestBase) ||
			events[0].DurationSeconds != 5 {
			t.Errorf("events = %+v, want segment_landed duration 5", events)
		}
		for _, id := range []int64{intent1, intent2} {
			row := env.loadAction(id)
			if row.Status != string(actionDone) || row.Finished == nil || !row.Finished.Equal(tickTestBase) {
				t.Errorf("matching intent %d = %+v, want done", id, row)
			}
			if res := decodeActionResult(row.Result); res.HeadSHA != "head-1" {
				t.Errorf("matching intent %d result = %+v, want head_sha", id, res)
			}
		}
		if row := env.loadAction(other); row.Status != string(actionPending) || row.Finished != nil {
			t.Errorf("other segment intent = %+v, want pending", row)
		}
		actions := env.actions("main")
		closes := landingActionsByKind(actions, actionKindCloseCheckRequest)
		if len(closes) != 1 || closes[0].Status != string(actionPending) ||
			closes[0].Repo != env.repo || closes[0].Target != "main" || !closes[0].Created.Equal(tickTestBase) {
			t.Fatalf("close_check_request = %+v, want one pending", closes)
		}
		var closeIntent closeCheckRequestIntent
		if err := json.Unmarshal([]byte(closes[0].Intent), &closeIntent); err != nil || closeIntent.Number != pr ||
			closeIntent.Branch != seg1.Branch || closeIntent.Head != seg1.Head {
			t.Errorf("close intent = %+v err=%v", closeIntent, err)
		}
		deletes := landingActionsByKind(actions, actionKindDeleteBranch)
		if len(deletes) != 1 || deletes[0].Status != string(actionPending) ||
			deletes[0].Repo != env.repo || deletes[0].Target != "main" || !deletes[0].Created.Equal(tickTestBase) {
			t.Fatalf("delete_branch = %+v, want one pending", deletes)
		}
		if intent, err := decodeActionIntent(deletes[0]); err != nil || intent.SegmentID != seg1.ID ||
			intent.Branch != seg1.Branch || intent.Head != seg1.Head {
			t.Errorf("delete intent = %+v err=%v", intent, err)
		}
		enqueued := act.enqueuedCalls()
		if len(enqueued) != 1 || enqueued[0].repo != env.repo || enqueued[0].intent.Kind != actionKindDeleteBranch ||
			enqueued[0].intent.SegmentID != seg1.ID || !enqueued[0].created.Equal(tickTestBase) {
			t.Errorf("enqueued = %+v, want one delete_branch", enqueued)
		}

		intent3 := landingSeedLandActionRaw(t, env, "main", seg1.ID, seg1.Branch, seg1.Base, seg1.Head, seg1.Head, string(actionPending), tickTestBase.Add(-time.Second), nil)
		if _, err := actor.commit(context.Background(), func(tx *gorm.DB, b *eventBatch) error {
			return completeLandingTx(context.Background(), env.svc, act, tx, env.repo, "main", seg1.ID, tickTestBase, b)
		}); err != nil {
			t.Fatalf("second completeLandingTx: %v", err)
		}
		if events := env.events("main"); len(events) != 1 {
			t.Errorf("events after idempotent completion = %+v, want one", events)
		}
		actions = env.actions("main")
		if closes := landingActionsByKind(actions, actionKindCloseCheckRequest); len(closes) != 1 {
			t.Errorf("close_check_request after idempotent completion = %+v, want one", closes)
		}
		if deletes := landingActionsByKind(actions, actionKindDeleteBranch); len(deletes) != 1 {
			t.Errorf("delete_branch after idempotent completion = %+v, want one", deletes)
		}
		if enqueued := act.enqueuedCalls(); len(enqueued) != 1 {
			t.Errorf("enqueued after idempotent completion = %+v, want one", enqueued)
		}
		if row := env.loadAction(intent3); row.Status != string(actionDone) || decodeActionResult(row.Result).HeadSHA != "head-1" {
			t.Errorf("intent3 = %+v, want done with head_sha", row)
		}
		if row := env.loadAction(other); row.Status != string(actionPending) {
			t.Errorf("other segment intent after idempotent completion = %+v, want pending", row)
		}
	})

	t.Run("cleanup without check pr only deletes branch", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedTarget("main", "base-0", "base-0", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
		actor := env.ensureActor("main")
		act := &landingTestActionRuntime{svc: env.svc}
		env.svc.act = act
		if _, err := actor.commit(context.Background(), func(tx *gorm.DB, b *eventBatch) error {
			return completeLandingTx(context.Background(), env.svc, act, tx, env.repo, "main", seg.ID, tickTestBase, b)
		}); err != nil {
			t.Fatalf("completeLandingTx: %v", err)
		}
		actions := env.actions("main")
		if closes := landingActionsByKind(actions, actionKindCloseCheckRequest); len(closes) != 0 {
			t.Errorf("close_check_request = %+v, want none", closes)
		}
		deletes := landingActionsByKind(actions, actionKindDeleteBranch)
		if len(deletes) != 1 || deletes[0].Status != string(actionPending) {
			t.Errorf("delete_branch = %+v, want one pending", deletes)
		}
		if events := env.events("main"); len(events) != 1 {
			t.Errorf("events = %+v, want one", events)
		}
	})

	t.Run("rejects non-passed segment", func(t *testing.T) {
		env := newTickTestEnv(t)
		env.seedTarget("main", "base-0", "base-0", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
		seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "checking", nil)
		intentID := landingSeedPendingLandAction(t, env, seg, "main", tickTestBase, &actionResult{UnknownAt: tickTestTimePtr(tickTestBase)})
		actor := env.ensureActor("main")
		act := &landingTestActionRuntime{svc: env.svc}
		beforeTarget := env.loadTarget("main")
		_, err := actor.commit(context.Background(), func(tx *gorm.DB, b *eventBatch) error {
			return completeLandingTx(context.Background(), env.svc, act, tx, env.repo, "main", seg.ID, tickTestBase, b)
		})
		tickTestRequireProblem(t, err, 409, apperr.InvalidState)
		if got := env.loadSegment(seg.ID); got.State != "checking" || got.Ended != nil {
			t.Errorf("segment = %+v, want unchanged", got)
		}
		afterTarget := env.loadTarget("main")
		if afterTarget.TargetHead != beforeTarget.TargetHead || afterTarget.LastLandedHead != beforeTarget.LastLandedHead {
			t.Errorf("target changed: before=%+v after=%+v", beforeTarget, afterTarget)
		}
		if row := env.loadAction(intentID); row.Status != string(actionPending) {
			t.Errorf("intent status = %q, want pending", row.Status)
		}
		if events := env.events("main"); len(events) != 0 {
			t.Errorf("events = %+v, want none", events)
		}
		if actions := env.actions("main"); len(actions) != 1 {
			t.Errorf("actions = %+v, want only the pending intent", actions)
		}
		if len(act.enqueuedCalls()) != 0 {
			t.Errorf("enqueued = %+v, want none", act.enqueuedCalls())
		}
	})

	t.Run("missing target rejected", func(t *testing.T) {
		env := newTickTestEnv(t)
		actor := env.ensureActor("main")
		act := &landingTestActionRuntime{svc: env.svc}
		_, err := actor.commit(context.Background(), func(tx *gorm.DB, b *eventBatch) error {
			return completeLandingTx(context.Background(), env.svc, act, tx, env.repo, "main", 1, tickTestBase, b)
		})
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("completeLandingTx error = %v, want record not found", err)
		}
		if events := env.events("main"); len(events) != 0 {
			t.Errorf("events = %+v, want none", events)
		}
	})
}

// TestLandingProjectIsolation checks landing rows and actions stay within one project repo.
func TestLandingProjectIsolation(t *testing.T) {
	db := newStoreTestDB(t)
	envA := newTickTestEnvWithProject(t, db, external.Project{ID: 71, Name: "acme/app", Target: "main"})
	envB := newTickTestEnvWithProject(t, db, external.Project{ID: 72, Name: "other/app", Target: "main"})
	observed := tickTestBase.Add(-time.Hour)
	envA.seedTarget("main", "base-0", "base-0", "base-0", tickTestTimePtr(observed), nil)
	envB.seedTarget("main", "base-0", "base-0", "base-0", tickTestTimePtr(observed), nil)
	prA := 501
	prB := 502
	segA := envA.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", &prA)
	segB := envB.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", &prB)
	oldUnknown := tickTestBase.Add(-20 * time.Second)
	landA := landingSeedPendingLandAction(t, envA, segA, "main", tickTestBase.Add(-time.Minute), &actionResult{UnknownAt: &oldUnknown})

	if got, row, err := findUnknownLandingSegment(envB.svc.store, db, envB.repo, "main"); err != nil || got != nil || row != nil {
		t.Fatalf("project B findUnknownLandingSegment = (%+v, %+v, %v), want nil", got, row, err)
	}
	if got, row, err := findUnknownLandingSegment(envA.svc.store, db, envA.repo, "main"); err != nil || got == nil || row == nil || got.ID != segA.ID || row.ID != landA {
		t.Fatalf("project A findUnknownLandingSegment = (%+v, %+v, %v), want seg/row", got, row, err)
	}

	actorB := envB.ensureActor("main")
	ghB := newLandingTestGitHub(envB.gh)
	envB.svc.githubClient = ghB
	actB := &landingTestActionRuntime{svc: envB.svc}
	envB.svc.act = actB
	arbB := &tickTestArbiter{}
	if err := landingStageWithLock(t, envB, actorB, arbB, actB, &tickState{}); err != nil {
		t.Fatalf("project B stageLanding: %v", err)
	}

	landsA := landingActionsByKind(envA.actions("main"), actionKindLand)
	if len(landsA) != 1 || landsA[0].ID != landA || landsA[0].Status != string(actionPending) ||
		landsA[0].Repo != envA.repo || landsA[0].Finished != nil {
		t.Errorf("project A land actions = %+v, want unchanged pending %d", landsA, landA)
	}
	if got := envA.loadSegment(segA.ID); got.State != "passed" || got.Ended != nil {
		t.Errorf("project A segment = %+v, want passed", got)
	}
	targetA := envA.loadTarget("main")
	if targetA.TargetHead != "base-0" || targetA.LastLandedHead != "base-0" || targetA.ObservedAt == nil || !targetA.ObservedAt.Equal(observed) {
		t.Errorf("project A target = %+v, want unchanged", targetA)
	}
	if actionsA := envA.actions("main"); len(actionsA) != 1 {
		t.Errorf("project A actions = %+v, want only pending land", actionsA)
	}
	if eventsA := envA.events("main"); len(eventsA) != 0 {
		t.Errorf("project A events = %+v, want none", eventsA)
	}

	landsB := landingActionsByKind(envB.actions("main"), actionKindLand)
	if len(landsB) != 1 || landsB[0].ID == landA || landsB[0].Status != string(actionDone) ||
		landsB[0].Repo != envB.repo || landsB[0].Target != "main" {
		t.Fatalf("project B land actions = %+v, want one done", landsB)
	}
	if res := decodeActionResult(landsB[0].Result); res.HeadSHA != "head-1" {
		t.Errorf("project B land result = %+v, want head_sha head-1", res)
	}
	if got := envB.loadSegment(segB.ID); got.State != "landed" || got.Ended == nil {
		t.Errorf("project B segment = %+v, want landed", got)
	}
	targetB := envB.loadTarget("main")
	if targetB.TargetHead != "head-1" || targetB.LastLandedHead != "head-1" || targetB.NextBase != "head-1" {
		t.Errorf("project B target = %+v, want head-1", targetB)
	}
	if eventsB := envB.events("main"); len(eventsB) != 1 || eventsB[0].Type != "segment_landed" || eventsB[0].SegmentID != segB.ID {
		t.Errorf("project B events = %+v, want one segment_landed", eventsB)
	}
	actionsB := envB.actions("main")
	closesB := landingActionsByKind(actionsB, actionKindCloseCheckRequest)
	if len(closesB) != 1 || closesB[0].Repo != envB.repo {
		t.Errorf("project B close actions = %+v, want one in repo %s", closesB, envB.repo)
	}
	deletesB := landingActionsByKind(actionsB, actionKindDeleteBranch)
	if len(deletesB) != 1 || deletesB[0].Repo != envB.repo {
		t.Errorf("project B delete actions = %+v, want one in repo %s", deletesB, envB.repo)
	}
	if found, err := findPendingLandAction(envB.svc.store, db, envB.repo, "main", segB.ID, segB.Head); err != nil || found != nil {
		t.Errorf("project B pending land action = %+v err=%v, want nil", found, err)
	}
	if found, err := findPendingLandAction(envA.svc.store, db, envA.repo, "main", segA.ID, segA.Head); err != nil || found == nil || found.ID != landA {
		t.Errorf("project A pending land action = %+v err=%v, want %d", found, err, landA)
	}
	if attempts := ghB.updateAttempts(); len(attempts) != 1 || attempts[0].Branch != "main" || attempts[0].SHA != "head-1" {
		t.Errorf("project B UpdateRef attempts = %+v, want one", attempts)
	}
	if releases := landingArbReleases(arbB); len(releases) != 1 || releases[0] != int(segB.ID) {
		t.Errorf("project B releases = %v, want [%d]", releases, segB.ID)
	}
}

// TestLandingRunLandedHook checks landed hook preference and the fallback release/kick path.
func TestLandingRunLandedHook(t *testing.T) {
	t.Run("preferred landed hook", func(t *testing.T) {
		env := newTickTestEnv(t)
		hook := &tickTestLandedHook{}
		env.svc.landedHook = hook
		arb := &tickTestArbiter{}
		env.svc.arb = arb
		act := &landingTestActionRuntime{}
		env.svc.act = act
		if err := env.svc.runLandedHook(context.Background(), "main", 12); err != nil {
			t.Fatalf("runLandedHook: %v", err)
		}
		if len(hook.ids) != 1 || hook.ids[0] != 12 || len(hook.targets) != 1 || hook.targets[0] != "main" {
			t.Errorf("landed hook calls = %v/%v, want main/12", hook.targets, hook.ids)
		}
		if releases := landingArbReleases(arb); len(releases) != 0 || act.kickCount() != 0 {
			t.Errorf("fallback ran after landed hook: releases=%v kicks=%d", releases, act.kickCount())
		}
		boom := errors.New("landed hook boom")
		env.svc.landedHook = &tickTestLandedHook{err: boom}
		if err := env.svc.runLandedHook(context.Background(), "main", 12); !errors.Is(err, boom) {
			t.Errorf("runLandedHook error = %v, want %v", err, boom)
		}
	})

	t.Run("legacy hook fallback", func(t *testing.T) {
		env := newTickTestEnv(t)
		boom := errors.New("legacy boom")
		legacy := &landingLegacyHook{err: boom}
		env.svc.voidSegmentHook = legacy
		arb := &tickTestArbiter{}
		env.svc.arb = arb
		act := &landingTestActionRuntime{}
		env.svc.act = act
		if err := env.svc.runLandedHook(context.Background(), "main", 13); !errors.Is(err, boom) {
			t.Errorf("runLandedHook error = %v, want %v", err, boom)
		}
		if legacy.calls != 1 || legacy.ids[0] != 13 || legacy.targets[0] != "main" {
			t.Errorf("legacy hook calls=%d targets=%v ids=%v", legacy.calls, legacy.targets, legacy.ids)
		}
		if releases := landingArbReleases(arb); len(releases) != 0 || act.kickCount() != 0 {
			t.Errorf("fallback ran after legacy hook: releases=%v kicks=%d", releases, act.kickCount())
		}
	})

	t.Run("fallback releases and kicks", func(t *testing.T) {
		env := newTickTestEnv(t)
		arb := &tickTestArbiter{}
		env.svc.arb = arb
		act := &landingTestActionRuntime{}
		env.svc.act = act
		if err := env.svc.runLandedHook(context.Background(), "main", 14); err != nil {
			t.Fatalf("runLandedHook: %v", err)
		}
		releases := landingArbReleases(arb)
		if len(releases) != 1 || releases[0] != 14 {
			t.Errorf("arbiter releases = %v, want [14]", releases)
		}
		if act.kickCount() != 1 {
			t.Errorf("act kicks = %d, want 1", act.kickCount())
		}
	})
}

const landingRequiredStatusMessage = `Required status check "ci/test" is failing.`

type landingRefHTTPCall struct {
	method string
	path   string
	body   string
}

type landingProtectedRefServer struct {
	mu    sync.Mutex
	calls []landingRefHTTPCall
}

func (s *landingProtectedRefServer) snapshot() []landingRefHTTPCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]landingRefHTTPCall(nil), s.calls...)
}

func newLandingProtectedRefServer(t *testing.T, message string) (*httptest.Server, *landingProtectedRefServer) {
	t.Helper()
	response, err := json.Marshal(map[string]string{"message": message})
	if err != nil {
		t.Fatalf("encoding GitHub response: %v", err)
	}
	recorder := &landingProtectedRefServer{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		recorder.mu.Lock()
		recorder.calls = append(recorder.calls, landingRefHTTPCall{method: r.Method, path: r.URL.Path, body: string(body)})
		recorder.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPatch && r.URL.Path == "/repos/acme/app/git/refs/heads/main" {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write(response)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	}))
	t.Cleanup(server.Close)
	return server, recorder
}

func newLandingProtectedTestEnv(t *testing.T, state string) (*tickTestEnv, *landingTestGitHub, *landingProtectedRefServer, segmentRow, targetRow) {
	t.Helper()
	server, recorder := newLandingProtectedRefServer(t, landingRequiredStatusMessage)
	factory, err := github.New(github.Config{
		Owner:          "acme",
		Repo:           "app",
		BaseURL:        server.URL,
		Token:          "test-token",
		HTTPClient:     server.Client(),
		RequestTimeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatalf("github.New: %v", err)
	}
	view := factory.View("main")
	env := newTickTestEnv(t)
	observed := tickTestBase.Add(-time.Hour)
	env.seedTarget("main", "base-0", "base-0", "base-0", tickTestTimePtr(observed), nil)
	seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", state, nil)
	env.gh.setBranch("main", "base-0")
	env.gh.setBranch(seg.Branch, seg.Head)
	gh := newLandingTestGitHub(env.gh)
	gh.setUpdateFn(func(ctx context.Context, branch, sha string) error {
		return view.UpdateRef(ctx, branch, sha)
	})
	env.svc.githubClient = gh
	act := &landingTestActionRuntime{svc: env.svc}
	env.svc.tickExtension = newPipelineDeps(env.svc, &tickTestArbiter{}, act)
	env.svc.statusSource = &serviceStatusSource{svc: env.svc}
	return env, gh, recorder, seg, env.loadTarget("main")
}

func landingRequireBranchProtectedProblem(t *testing.T, err error, wantMessage string) speedhttp.Problem {
	t.Helper()
	if err == nil {
		t.Fatal("error = nil, want 409 branch-protected")
	}
	var carrier interface {
		Problem() speedhttp.Problem
	}
	if !errors.As(err, &carrier) {
		t.Fatalf("error = %v, want problem error with code branch-protected", err)
	}
	problem := carrier.Problem()
	code := problem.Type
	if i := strings.LastIndex(code, ":"); i >= 0 {
		code = code[i+1:]
	}
	if problem.Status != http.StatusConflict || code != "branch-protected" {
		t.Fatalf("problem status=%d type=%q code=%q, want 409 branch-protected", problem.Status, problem.Type, code)
	}
	if problem.Title != "" && problem.Title != "branch protected" {
		t.Errorf("problem title = %q, want branch protected", problem.Title)
	}
	if !strings.Contains(problem.Detail, wantMessage) {
		t.Errorf("problem detail = %q, want containing %q", problem.Detail, wantMessage)
	}
	return problem
}

func landingAssertBranchProtectedLanding(t *testing.T, env *tickTestEnv, gh *landingTestGitHub, recorder *landingProtectedRefServer, seg segmentRow, before targetRow) []Event {
	t.Helper()
	err := env.svc.TickNow(context.Background(), "main")
	landingRequireBranchProtectedProblem(t, err, landingRequiredStatusMessage)

	attempts := gh.updateAttempts()
	if len(attempts) != 1 || attempts[0].Branch != "main" || attempts[0].SHA != seg.Head {
		t.Errorf("UpdateRef attempts = %+v, want one main %s", attempts, seg.Head)
	}
	requests := recorder.snapshot()
	if len(requests) != 1 || requests[0].method != http.MethodPatch || requests[0].path != "/repos/acme/app/git/refs/heads/main" {
		t.Fatalf("REST requests = %+v, want one PATCH main ref", requests)
	}
	var body struct {
		SHA   string `json:"sha"`
		Force bool   `json:"force"`
	}
	if decodeErr := json.Unmarshal([]byte(requests[0].body), &body); decodeErr != nil || body.SHA != seg.Head || body.Force {
		t.Errorf("REST PATCH body = %q decodeErr=%v, want sha %s force false", requests[0].body, decodeErr, seg.Head)
	}

	gotSeg := env.loadSegment(seg.ID)
	if gotSeg.State != "passed" || gotSeg.Ended != nil {
		t.Errorf("segment after branch-protected landing = %+v, want passed with Ended nil", gotSeg)
	}
	target := env.loadTarget("main")
	if target.TargetHead != before.TargetHead || target.LastLandedHead != before.LastLandedHead || target.NextBase != before.NextBase {
		t.Errorf("target heads = %q/%q/%q, want unchanged %q/%q/%q",
			target.TargetHead, target.LastLandedHead, target.NextBase,
			before.TargetHead, before.LastLandedHead, before.NextBase)
	}

	lands := landingActionsByKind(env.actions("main"), actionKindLand)
	if len(lands) != 1 || lands[0].Status != string(actionFailed) || lands[0].Finished == nil || !lands[0].Finished.Equal(tickTestBase) {
		t.Fatalf("land actions = %+v, want one failed action", lands)
	}
	result := decodeActionResult(lands[0].Result)
	if result.ErrorKind != "branch-protected" || !strings.Contains(result.Error, landingRequiredStatusMessage) || result.UnknownAt != nil {
		t.Errorf("land action result = %+v, want branch-protected detail %q without unknown_at", result, landingRequiredStatusMessage)
	}

	status, statusErr := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
	if statusErr != nil {
		t.Fatalf("Status: %v", statusErr)
	}
	if len(status.Segments) != 1 || status.Segments[0].SegmentID != seg.ID || status.Segments[0].State != "passed" {
		t.Fatalf("status segments = %+v, want passed segment %d", status.Segments, seg.ID)
	}
	blocked := status.Segments[0]
	if blocked.BlockedBy != "branch_protected" || blocked.BlockedDetail == nil || !strings.Contains(*blocked.BlockedDetail, landingRequiredStatusMessage) {
		t.Errorf("status block = %q/%v, want branch_protected detail containing %q", blocked.BlockedBy, blocked.BlockedDetail, landingRequiredStatusMessage)
	}
	rawStatus, marshalErr := json.Marshal(status)
	if marshalErr != nil {
		t.Fatalf("encoding status snapshot: %v", marshalErr)
	}
	var statusDoc struct {
		Segments []struct {
			BlockedBy     string  `json:"blocked_by"`
			BlockedDetail *string `json:"blocked_detail"`
		} `json:"segments"`
	}
	if unmarshalErr := json.Unmarshal(rawStatus, &statusDoc); unmarshalErr != nil {
		t.Fatalf("decoding status snapshot: %v", unmarshalErr)
	}
	if len(statusDoc.Segments) != 1 || statusDoc.Segments[0].BlockedBy != "branch_protected" ||
		statusDoc.Segments[0].BlockedDetail == nil || !strings.Contains(*statusDoc.Segments[0].BlockedDetail, landingRequiredStatusMessage) {
		t.Errorf("status JSON segments = %+v, want blocked_by branch_protected with detail", statusDoc.Segments)
	}

	events := env.events("main")
	for _, event := range events {
		if event.Type == "segment_landed" {
			t.Errorf("events after branch-protected landing = %+v, want no segment_landed", events)
			break
		}
	}
	return events
}

func landingAcceptFailedSegment(t *testing.T, env *tickTestEnv, segID int64, reason string) {
	t.Helper()
	request := AcceptRequest{ID: segID, Reason: reason, RequestedBy: "ops"}
	if perr := validateAcceptRequest(request); perr != nil {
		t.Fatalf("validateAcceptRequest: %v", perr)
	}
	type acceptService interface {
		Accept(context.Context, AcceptRequest) (AcceptResponse, error)
	}
	if accepter, ok := any(env.svc).(acceptService); ok {
		response, err := accepter.Accept(context.Background(), request)
		if err != nil {
			t.Fatalf("train.accept: %v", err)
		}
		if response.State != "passed" {
			t.Fatalf("train.accept state = %q, want passed", response.State)
		}
		return
	}
	// Base without the train.accept operation (#351): reproduce its SQLite-only
	// transition through store, actor and event primitives.
	actor := env.ensureActor("main")
	_, err := actor.commit(context.Background(), func(tx *gorm.DB, b *eventBatch) error {
		seg, found, err := env.svc.store.segmentByID(tx, env.repo, segID)
		if err != nil {
			return err
		}
		if !found {
			return gorm.ErrRecordNotFound
		}
		if perr := acceptableSegmentProblem(seg); perr != nil {
			return perr
		}
		target, found, err := env.svc.store.targetByKey(tx, env.repo, seg.Target)
		if err != nil {
			return err
		}
		if !found {
			return gorm.ErrRecordNotFound
		}
		runs, err := failedRunsForSegment(env.svc.store, tx, env.repo, seg.ID)
		if err != nil {
			return err
		}
		runIDs := make([]int64, 0, len(runs))
		for _, run := range runs {
			runIDs = append(runIDs, run.RunID)
		}
		seg.State = "passed"
		seg.AcceptedFailure = true
		seg.AcceptReason = reason
		seg.FailedAt = nil
		if err := env.svc.store.updateSegment(tx, seg); err != nil {
			return err
		}
		b.Add(EventDraft{
			Type: "segment_passed",
			At:   env.svc.clockNow(),
			Payload: SegmentPassedPayload{
				Target:          target.Target,
				SchemaVersion:   storeEventSchemaVersion,
				SegmentID:       seg.ID,
				RunIDs:          runIDs,
				AcceptedFailure: true,
				Reason:          reason,
			},
		})
		return nil
	})
	if err != nil {
		t.Fatalf("accepting failed segment: %v", err)
	}
}

// TestLandingRequiredStatusCheckProtected verifies that a required-status-check
// 422 from the real REST client maps to branch-protected on landing and status,
// and that accepting a failure only changes SQLite without bypassing protection.
func TestLandingRequiredStatusCheckProtected(t *testing.T) {
	t.Run("required status check 422 blocks landing", func(t *testing.T) {
		env, gh, recorder, seg, before := newLandingProtectedTestEnv(t, "passed")
		events := landingAssertBranchProtectedLanding(t, env, gh, recorder, seg, before)
		if len(events) != 1 || events[0].Type != "segment_blocked" || events[0].SegmentID != seg.ID {
			t.Errorf("events after branch-protected landing = %+v, want one segment_blocked", events)
		}
	})

	t.Run("train.accept changes SQLite only and does not bypass branch protection", func(t *testing.T) {
		env, gh, recorder, seg, before := newLandingProtectedTestEnv(t, "failed")
		landingAcceptFailedSegment(t, env, seg.ID, "known flaky")
		if got := env.loadSegment(seg.ID); got.State != "passed" || !got.AcceptedFailure || got.AcceptReason != "known flaky" || got.FailedAt != nil || got.Ended != nil {
			t.Fatalf("segment after accept = %+v, want passed accepted failure without ended", got)
		}
		if attempts := gh.updateAttempts(); len(attempts) != 0 {
			t.Errorf("UpdateRef attempts after accept = %+v, want none", attempts)
		}
		if requests := recorder.snapshot(); len(requests) != 0 {
			t.Errorf("REST requests after accept = %+v, want none", requests)
		}
		if calls := env.gh.branchHeadCount(); calls != 0 {
			t.Errorf("BranchHead calls after accept = %d, want 0", calls)
		}
		if actions := env.actions("main"); len(actions) != 0 {
			t.Errorf("actions after accept = %+v, want none", actions)
		}
		target := env.loadTarget("main")
		if target.TargetHead != before.TargetHead || target.NextBase != before.NextBase {
			t.Errorf("target after accept = %+v, want unchanged %+v", target, before)
		}

		events := landingAssertBranchProtectedLanding(t, env, gh, recorder, seg, before)
		if len(events) != 2 || events[0].Type != "segment_passed" || events[0].SegmentID != seg.ID || !events[0].AcceptedFailure ||
			events[1].Type != "segment_blocked" || events[1].SegmentID != seg.ID {
			t.Errorf("events after accepted failure landing = %+v, want one segment_passed accepted_failure and one segment_blocked", events)
		}
		if got := env.loadSegment(seg.ID); got.State != "passed" || got.Ended != nil || !got.AcceptedFailure {
			t.Errorf("segment after blocked accepted landing = %+v, want passed accepted failure not landed", got)
		}
	})
}

type landingFlexibleRefCall struct {
	method string
	path   string
	body   string
	status int
}

type landingFlexibleRefServer struct {
	mu               sync.Mutex
	calls            []landingFlexibleRefCall
	protectionStatus int
	protectionBody   string
}

func (s *landingFlexibleRefServer) snapshot() []landingFlexibleRefCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]landingFlexibleRefCall(nil), s.calls...)
}

func newLandingFlexibleRefServer(t *testing.T, protectionStatus int, protectionBody string) (*httptest.Server, *landingFlexibleRefServer) {
	t.Helper()
	recorder := &landingFlexibleRefServer{protectionStatus: protectionStatus, protectionBody: protectionBody}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		status := http.StatusNotFound
		response := `{"message":"Not Found"}`
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/app/branches/main/protection":
			status = recorder.protectionStatus
			if status == http.StatusOK {
				response = recorder.protectionBody
			} else {
				response = `{"message":"Branch not protected"}`
			}
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/app/rules/branches/main":
			status = http.StatusOK
			response = `[]`
		case r.Method == http.MethodPatch && r.URL.Path == "/repos/acme/app/git/refs/heads/main":
			status = http.StatusOK
			response = `{"ref":"refs/heads/main","object":{"sha":"head-1","type":"commit"}}`
		}
		recorder.mu.Lock()
		recorder.calls = append(recorder.calls, landingFlexibleRefCall{method: r.Method, path: r.URL.Path, body: string(body), status: status})
		recorder.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, response)
	}))
	t.Cleanup(server.Close)
	return server, recorder
}

type landingProtectionTestGitHub struct {
	*landingTestGitHub

	requiredClient github.Client
	mu             sync.Mutex
	requiredReads  []github.RequiredChecks
	requiredErrs   []error
}

func (g *landingProtectionTestGitHub) RequiredChecks(ctx context.Context, branch string) (github.RequiredChecks, error) {
	required, err := g.requiredClient.RequiredChecks(ctx, branch)
	g.mu.Lock()
	g.requiredReads = append(g.requiredReads, required)
	g.requiredErrs = append(g.requiredErrs, err)
	g.mu.Unlock()
	return required, err
}

func (g *landingProtectionTestGitHub) requiredSnapshot() ([]github.RequiredChecks, []error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]github.RequiredChecks(nil), g.requiredReads...), append([]error(nil), g.requiredErrs...)
}

func landingSeedCheckFailureRun(t *testing.T, env *tickTestEnv, segmentID, githubRunID int64) {
	t.Helper()
	ended := tickTestBase
	row := runRow{
		Repo:        env.repo,
		SegmentID:   segmentID,
		GitHubRunID: githubRunID,
		RunAttempt:  1,
		URL:         "https://example.test/runs/failed",
		Verdict:     "failed",
		Conclusion:  "failure",
		FailedJobs:  `["unit"]`,
		FailedTests: `["TestFail"]`,
		Ended:       &ended,
	}
	if err := env.svc.store.insertRun(env.db, &row); err != nil {
		t.Fatalf("seeding failed run %d: %v", githubRunID, err)
	}
	runID := row.ID
	failure := failureRow{
		RunID:      &runID,
		Source:     "check_run",
		CheckName:  "unit",
		AppID:      9,
		Test:       "TestFail",
		Job:        "unit",
		Conclusion: "failure",
		LogURL:     "https://example.test/jobs/1",
		Evidence:   `{"check":"unit","source":"check_run"}`,
	}
	if err := env.svc.store.insertFailure(env.db, env.repo, segmentID, failure, `[]`, 0); err != nil {
		t.Fatalf("seeding failure for segment %d: %v", segmentID, err)
	}
}

func newLandingFlexibleTestEnv(t *testing.T, protectionStatus int, protectionBody string) (*tickTestEnv, *landingProtectionTestGitHub, *landingFlexibleRefServer, segmentRow, targetRow) {
	t.Helper()
	server, recorder := newLandingFlexibleRefServer(t, protectionStatus, protectionBody)
	factory, err := github.New(github.Config{
		Owner:          "acme",
		Repo:           "app",
		BaseURL:        server.URL,
		Token:          "test-token",
		HTTPClient:     server.Client(),
		RequestTimeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatalf("github.New: %v", err)
	}
	view := factory.View("main")
	env := newTickTestEnv(t)
	observed := tickTestBase.Add(-time.Hour)
	env.seedTarget("main", "base-0", "base-0", "base-0", tickTestTimePtr(observed), nil)
	seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "failed", nil)
	segRow := env.loadSegment(seg.ID)
	segRow.FailedAt = tickTestTimePtr(tickTestBase)
	if err := env.svc.store.updateSegment(env.db, segRow); err != nil {
		t.Fatalf("marking segment failed: %v", err)
	}
	landingSeedCheckFailureRun(t, env, seg.ID, 701)
	env.gh.setBranch("main", "base-0")
	env.gh.setBranch(seg.Branch, seg.Head)
	baseGH := newLandingTestGitHub(env.gh)
	baseGH.setUpdateFn(func(ctx context.Context, branch, sha string) error {
		return view.UpdateRef(ctx, branch, sha)
	})
	gh := &landingProtectionTestGitHub{landingTestGitHub: baseGH, requiredClient: view}
	env.svc.githubClient = gh
	act := &landingTestActionRuntime{svc: env.svc}
	arb := &tickTestArbiter{}
	env.svc.act = act
	env.svc.tickExtension = newPipelineDeps(env.svc, arb, act)
	env.svc.statusSource = &serviceStatusSource{svc: env.svc}
	return env, gh, recorder, env.loadSegment(seg.ID), env.loadTarget("main")
}

func landingAssertFlexibleAcceptedLanding(t *testing.T, env *tickTestEnv, gh *landingProtectionTestGitHub, recorder *landingFlexibleRefServer, seg segmentRow, before targetRow) {
	t.Helper()
	reason := "known flaky check accepted for flexible landing"
	if actions := env.actions("main"); len(actions) != 0 {
		t.Fatalf("actions before accept = %+v, want none", actions)
	}
	landingAcceptFailedSegment(t, env, seg.ID, reason)
	got := env.loadSegment(seg.ID)
	if got.State != "passed" || !got.AcceptedFailure || got.AcceptReason != reason || got.FailedAt != nil || got.Ended != nil {
		t.Fatalf("segment after accept = %+v, want passed accepted failure without ended", got)
	}
	events := env.events("main")
	if len(events) != 1 || events[0].Type != "segment_passed" || events[0].SegmentID != seg.ID || !events[0].AcceptedFailure || events[0].Reason != reason {
		t.Fatalf("events after accept = %+v, want one segment_passed accepted_failure with reason", events)
	}
	if attempts := gh.updateAttempts(); len(attempts) != 0 {
		t.Errorf("UpdateRef attempts after accept = %+v, want none", attempts)
	}
	if calls := recorder.snapshot(); len(calls) != 0 {
		t.Errorf("REST requests after accept = %+v, want none", calls)
	}
	if calls := env.gh.branchHeadCount(); calls != 0 {
		t.Errorf("BranchHead calls after accept = %d, want 0", calls)
	}
	if actions := env.actions("main"); len(actions) != 0 {
		t.Errorf("actions after accept = %+v, want none", actions)
	}
	target := env.loadTarget("main")
	if target.TargetHead != before.TargetHead || target.LastLandedHead != before.LastLandedHead || target.NextBase != before.NextBase {
		t.Errorf("target after accept = %+v, want unchanged %+v", target, before)
	}

	if err := env.svc.TickNow(context.Background(), "main"); err != nil {
		t.Fatalf("TickNow after accept: %v", err)
	}
	attempts := gh.updateAttempts()
	if len(attempts) != 1 || attempts[0].Branch != "main" || attempts[0].SHA != seg.Head {
		t.Fatalf("UpdateRef attempts = %+v, want one main %s", attempts, seg.Head)
	}
	calls := recorder.snapshot()
	var patches []landingFlexibleRefCall
	for _, call := range calls {
		if call.method == http.MethodPatch {
			patches = append(patches, call)
		}
	}
	if len(patches) != 1 || patches[0].path != "/repos/acme/app/git/refs/heads/main" || patches[0].status != http.StatusOK {
		t.Fatalf("PATCH requests = %+v, want one successful PATCH main ref", patches)
	}
	var patchBody struct {
		SHA   string `json:"sha"`
		Force bool   `json:"force"`
	}
	if decodeErr := json.Unmarshal([]byte(patches[0].body), &patchBody); decodeErr != nil || patchBody.SHA != seg.Head || patchBody.Force {
		t.Errorf("PATCH body = %q decodeErr=%v, want sha %s force false", patches[0].body, decodeErr, seg.Head)
	}
	got = env.loadSegment(seg.ID)
	if got.State != "landed" || got.Ended == nil || !got.AcceptedFailure || got.AcceptReason != reason {
		t.Errorf("segment after landing = %+v, want landed accepted failure", got)
	}
	target = env.loadTarget("main")
	if target.TargetHead != seg.Head || target.LastLandedHead != seg.Head || target.NextBase != seg.Head {
		t.Errorf("target heads = %q/%q/%q, want %s", target.TargetHead, target.LastLandedHead, target.NextBase, seg.Head)
	}
	lands := landingActionsByKind(env.actions("main"), actionKindLand)
	if len(lands) != 1 || lands[0].Status != string(actionDone) || lands[0].Finished == nil {
		t.Fatalf("land actions = %+v, want one done", lands)
	}
	events = env.events("main")
	var passedCount, landedCount int
	for _, event := range events {
		switch event.Type {
		case "segment_passed":
			passedCount++
		case "segment_landed":
			landedCount++
			if event.SegmentID != seg.ID || event.Head != seg.Head {
				t.Errorf("segment_landed event = %+v, want segment %d head %s", event, seg.ID, seg.Head)
			}
		}
	}
	if passedCount != 1 || landedCount != 1 {
		t.Errorf("events after landing = %+v, want one segment_passed and one segment_landed", events)
	}
	requiredReads, requiredErrs := gh.requiredSnapshot()
	if len(requiredErrs) != 1 || requiredErrs[0] != nil {
		t.Fatalf("RequiredChecks errors = %v, want one nil error", requiredErrs)
	}
	if len(requiredReads) != 1 || !requiredReads[0].All || len(requiredReads[0].Checks) != 0 || len(requiredReads[0].Sources) != 0 {
		t.Errorf("RequiredChecks reads = %+v, want one All=true without checks or sources", requiredReads)
	}
	status, statusErr := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
	if statusErr != nil {
		t.Fatalf("Status: %v", statusErr)
	}
	if status.TargetHead != seg.Head {
		t.Errorf("status target_head = %q, want %s", status.TargetHead, seg.Head)
	}
	if len(status.Segments) != 0 {
		t.Errorf("status segments after landing = %+v, want no branch_protected for landed segment %d", status.Segments, seg.ID)
	}
}

// TestLandingProtectionWithoutRequiredStatusChecks verifies that accepted failures land on the next tick when branch protection declares no required status checks or is absent.
func TestLandingProtectionWithoutRequiredStatusChecks(t *testing.T) {
	const protectionWithoutRequiredChecks = `{"required_linear_history":{"enabled":true},"enforce_admins":{"enabled":true},"required_status_checks":null}`

	t.Run("protection present without required checks", func(t *testing.T) {
		env, gh, recorder, seg, before := newLandingFlexibleTestEnv(t, http.StatusOK, protectionWithoutRequiredChecks)
		landingAssertFlexibleAcceptedLanding(t, env, gh, recorder, seg, before)
	})

	t.Run("protection absent", func(t *testing.T) {
		env, gh, recorder, seg, before := newLandingFlexibleTestEnv(t, http.StatusNotFound, "")
		landingAssertFlexibleAcceptedLanding(t, env, gh, recorder, seg, before)
	})
}
