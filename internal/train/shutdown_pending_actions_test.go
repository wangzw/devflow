package train

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"
)

const shutdownWait = 5 * time.Second

type shutdownActionCall struct {
	kind string
	row  actionRow
}

type shutdownActionRecorder struct {
	mu    sync.Mutex
	calls []shutdownActionCall
}

func (r *shutdownActionRecorder) handler(kind string) actionHandler {
	return func(_ context.Context, _ *gorm.DB, row actionRow) (actionResult, actionOutcome, error) {
		r.mu.Lock()
		r.calls = append(r.calls, shutdownActionCall{kind: kind, row: row})
		r.mu.Unlock()
		return actionResult{}, actionDone, nil
	}
}

func (r *shutdownActionRecorder) snapshot() []shutdownActionCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]shutdownActionCall(nil), r.calls...)
}

func (r *shutdownActionRecorder) kinds() []string {
	calls := r.snapshot()
	out := make([]string, len(calls))
	for i, call := range calls {
		out[i] = call.kind
	}
	return out
}

func shutdownAttachActionExecutor(t *testing.T, svc *Service, rec *shutdownActionRecorder) *actionExecutor {
	t.Helper()
	act := newActionExecutor(svc)
	svc.act = act
	if rec != nil {
		for _, kind := range []string{
			actionKindCloseCheckRequest,
			actionKindDeleteBranch,
			actionKindCreateCheckRequest,
			actionKindCancelRun,
		} {
			act.Register(kind, rec.handler(kind))
		}
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), shutdownWait)
		defer cancel()
		_ = act.Stop(ctx)
	})
	return act
}

func shutdownStartStopExecutor(t *testing.T, act *actionExecutor) {
	t.Helper()
	if err := act.Start(context.Background()); err != nil {
		t.Fatalf("action executor Start: %v", err)
	}
	if err := act.Stop(context.Background()); err != nil {
		t.Fatalf("action executor Stop: %v", err)
	}
}

func shutdownWaitIdle(t *testing.T, act *actionExecutor) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), shutdownWait)
	defer cancel()
	if err := act.WaitIdle(ctx); err != nil {
		t.Fatalf("action executor WaitIdle: %v", err)
	}
}

func shutdownRestartExecutor(t *testing.T, act *actionExecutor) {
	t.Helper()
	if err := act.Start(context.Background()); err != nil {
		t.Fatalf("action executor restart: %v", err)
	}
	act.Kick()
	shutdownWaitIdle(t, act)
}

func shutdownMarkServiceStopping(svc *Service) {
	svc.mu.Lock()
	svc.stopping = true
	svc.mu.Unlock()
}

func shutdownLoadActions(t *testing.T, db *gorm.DB, repo string) []actionRow {
	t.Helper()
	var rows []actionRow
	if err := db.Table("train_actions").Where("repo = ?", repo).Order("id ASC").Find(&rows).Error; err != nil {
		t.Fatalf("listing actions: %v", err)
	}
	return rows
}

func shutdownPendingActions(t *testing.T, db *gorm.DB, repo string) []actionRow {
	t.Helper()
	var rows []actionRow
	if err := db.Table("train_actions").Where("repo = ? AND status = ?", repo, string(actionPending)).Order("id ASC").Find(&rows).Error; err != nil {
		t.Fatalf("listing pending actions: %v", err)
	}
	return rows
}

func shutdownActionsByKind(rows []actionRow) map[string][]actionRow {
	out := make(map[string][]actionRow)
	for _, row := range rows {
		out[row.Kind] = append(out[row.Kind], row)
	}
	return out
}

func shutdownLoadAction(t *testing.T, db *gorm.DB, repo string, id int64) actionRow {
	t.Helper()
	var row actionRow
	if err := db.Table("train_actions").Where("id = ? AND repo = ?", id, repo).Take(&row).Error; err != nil {
		t.Fatalf("loading action %d: %v", id, err)
	}
	return row
}

func shutdownDecodeIntent(t *testing.T, row actionRow) actionIntent {
	t.Helper()
	var intent actionIntent
	if err := json.Unmarshal([]byte(row.Intent), &intent); err != nil {
		t.Fatalf("decoding action %d intent %q: %v", row.ID, row.Intent, err)
	}
	return intent
}

// TestStopPreservesLandingCleanupPendingActions checks that a landing
// completion transaction still commits its cleanup pending actions when the
// action executor is stopped and the service is stopping, that they stay
// pending without handler or GitHub calls until restart, and that each runs
// once after restart.
func TestStopPreservesLandingCleanupPendingActions(t *testing.T) {
	env := newTickTestEnv(t)
	observed := tickTestBase.Add(-time.Hour)
	env.seedTarget("main", "base-0", "base-0", "base-0", tickTestTimePtr(observed), nil)
	pr := 301
	seg := env.seedSegment("main", "train/main/land-stop", "base-0", "head-land", "passed", &pr)
	landID := env.seedLandAction(seg, nil, "main")

	rec := &shutdownActionRecorder{}
	act := shutdownAttachActionExecutor(t, env.svc, rec)
	shutdownStartStopExecutor(t, act)
	actor := env.ensureActor("main")
	shutdownMarkServiceStopping(env.svc)

	_, err := actor.commit(context.Background(), func(tx *gorm.DB, b *eventBatch) error {
		return completeLandingTx(context.Background(), env.svc, env.svc.failureActionExecutor(), tx, env.repo, "main", seg.ID, tickTestBase, b)
	})
	if err != nil {
		t.Fatalf("completeLandingTx while stopped: %v", err)
	}

	got := env.loadSegment(seg.ID)
	if got.State != "landed" || got.Ended == nil || !got.Ended.Equal(tickTestBase) {
		t.Fatalf("segment after landing = %+v, want landed at %v", got, tickTestBase)
	}
	target := env.loadTarget("main")
	if target.TargetHead != seg.Head || target.LastLandedHead != seg.Head {
		t.Fatalf("target after landing = %+v, want head %q", target, seg.Head)
	}
	if land := shutdownLoadAction(t, env.db, env.repo, landID); land.Status != string(actionDone) {
		t.Fatalf("land action status = %q, want done", land.Status)
	}
	byKind := shutdownActionsByKind(shutdownLoadActions(t, env.db, env.repo))
	for _, kind := range []string{actionKindDeleteBranch, actionKindCloseCheckRequest} {
		rows := byKind[kind]
		if len(rows) != 1 || rows[0].Status != string(actionPending) {
			t.Fatalf("%s actions = %+v, want one pending", kind, rows)
		}
	}
	if calls := rec.snapshot(); len(calls) != 0 {
		t.Fatalf("handlers called while stopped = %+v, want none", calls)
	}

	act.Kick()
	shutdownWaitIdle(t, act)
	if calls := rec.snapshot(); len(calls) != 0 {
		t.Fatalf("handlers called after stopped Kick/WaitIdle = %+v, want none", calls)
	}

	shutdownRestartExecutor(t, act)
	snapshot := rec.snapshot()
	if len(snapshot) != 2 {
		t.Fatalf("handler calls after restart = %+v, want 2", snapshot)
	}
	counts := make(map[string]int)
	for _, call := range snapshot {
		counts[call.kind]++
	}
	if counts[actionKindDeleteBranch] != 1 || counts[actionKindCloseCheckRequest] != 1 {
		t.Fatalf("handler counts after restart = %v, want one delete_branch and one close_check_request", counts)
	}
	byKind = shutdownActionsByKind(shutdownLoadActions(t, env.db, env.repo))
	for _, kind := range []string{actionKindDeleteBranch, actionKindCloseCheckRequest} {
		if rows := byKind[kind]; len(rows) != 1 || rows[0].Status != string(actionDone) || rows[0].Finished == nil {
			t.Fatalf("%s actions after restart = %+v, want one done", kind, rows)
		}
	}

	act.Kick()
	shutdownWaitIdle(t, act)
	if calls := rec.snapshot(); len(calls) != 2 {
		t.Fatalf("handler calls after duplicate Kick = %d, want 2", len(calls))
	}
}

// TestStopPreservesStartCheckPendingAction checks that a startCheck commit
// racing with a stopped action executor still commits the segment checking
// transition and its create_check_request pending action, which runs once
// after restart.
func TestStopPreservesStartCheckPendingAction(t *testing.T) {
	env := newTickTestEnv(t)
	env.seedTarget("main", "head-main", "head-main", "head-main", tickTestTimePtr(tickTestBase), nil)
	seg := env.seedSegment("main", "train/main/check-stop", "base-check", "head-check", "accepted", nil)

	rec := &shutdownActionRecorder{}
	act := shutdownAttachActionExecutor(t, env.svc, rec)
	shutdownStartStopExecutor(t, act)
	arb := &tickTestArbiter{}
	env.svc.arb = arb
	actor := env.ensureActor("main")

	adm := admission{Target: "main", SegmentID: int(seg.ID), Granted: true}
	if err := startCheck(context.Background(), env.svc, arb, env.svc.failureActionExecutor(), actor, adm, tickTestBase); err != nil {
		t.Fatalf("startCheck while action executor stopped: %v", err)
	}

	if got := env.loadSegment(seg.ID); got.State != "checking" {
		t.Fatalf("segment state after startCheck = %q, want checking", got.State)
	}
	byKind := shutdownActionsByKind(shutdownLoadActions(t, env.db, env.repo))
	rows := byKind[actionKindCreateCheckRequest]
	if len(rows) != 1 || rows[0].Status != string(actionPending) {
		t.Fatalf("create_check_request actions = %+v, want one pending", rows)
	}
	intent := shutdownDecodeIntent(t, rows[0])
	if rows[0].Kind != actionKindCreateCheckRequest || intent.Target != "main" || intent.SegmentID != seg.ID || intent.Branch != seg.Branch || intent.Head != seg.Head {
		t.Fatalf("create_check_request intent = %+v, want segment %d", intent, seg.ID)
	}
	if calls := rec.snapshot(); len(calls) != 0 {
		t.Fatalf("handlers called while stopped = %+v, want none", calls)
	}
	act.Kick()
	shutdownWaitIdle(t, act)
	if calls := rec.snapshot(); len(calls) != 0 {
		t.Fatalf("handlers called after stopped Kick/WaitIdle = %+v, want none", calls)
	}

	shutdownRestartExecutor(t, act)
	snapshot := rec.snapshot()
	if len(snapshot) != 1 || snapshot[0].kind != actionKindCreateCheckRequest {
		t.Fatalf("handler calls after restart = %+v, want one create_check_request", snapshot)
	}
	row := shutdownLoadAction(t, env.db, env.repo, rows[0].ID)
	if row.Status != string(actionDone) || row.Finished == nil {
		t.Fatalf("create_check_request after restart = %+v, want done", row)
	}
}

type shutdownCancelRunGitHub struct {
	*rfClient
	cancelCalls atomic.Int64
}

func (g *shutdownCancelRunGitHub) CancelRun(context.Context, int64) error {
	g.cancelCalls.Add(1)
	return nil
}

// TestStopPreservesRunFollowerCancelPendingAction checks that a run-follower
// cancel_run transaction commits while the action executor is stopped with no
// GitHub CancelRun call, and that the pending row runs once after restart.
func TestStopPreservesRunFollowerCancelPendingAction(t *testing.T) {
	env := newRFEnv(t, nil)
	env.seedTarget(nil)
	gh := &shutdownCancelRunGitHub{rfClient: env.client}
	env.svc.githubClient = gh
	act := shutdownAttachActionExecutor(t, env.svc, nil)
	shutdownStartStopExecutor(t, act)

	pr := 11
	branch, head := "train/main/after-void-stop", "head-after-void-stop"
	ended := lcBaseTime.Add(-time.Minute)
	seg := env.seedVoidedSegmentAt(branch, head, &pr, ended)
	started := lcBaseTime.Add(-30 * time.Second)
	run := rfLookupRun(9401, "pull_request", head, branch, 8101, 1, "in_progress", "", started, started)
	env.seedRequiredUnitSuite(seg, 8101)
	env.gh.setWorkflowRuns(head, run)

	if err := env.follower.runRound(context.Background()); err != nil {
		t.Fatalf("runRound while action executor stopped: %v", err)
	}
	actions := env.cancelRunActions(seg.ID)
	if len(actions) != 1 {
		t.Fatalf("cancel_run actions = %+v, want 1", actions)
	}
	row := actions[0]
	if row.Status != string(actionPending) || row.Finished != nil {
		t.Fatalf("cancel_run action = %+v, want pending", row)
	}
	if calls := gh.cancelCalls.Load(); calls != 0 {
		t.Fatalf("CancelRun calls while stopped = %d, want 0", calls)
	}

	act.Kick()
	shutdownWaitIdle(t, act)
	if calls := gh.cancelCalls.Load(); calls != 0 {
		t.Fatalf("CancelRun calls after stopped Kick/WaitIdle = %d, want 0", calls)
	}
	if row = shutdownLoadAction(t, env.db, env.repo, row.ID); row.Status != string(actionPending) {
		t.Fatalf("cancel_run status while stopped = %q, want pending", row.Status)
	}

	shutdownRestartExecutor(t, act)
	if calls := gh.cancelCalls.Load(); calls != 1 {
		t.Fatalf("CancelRun calls after restart = %d, want 1", calls)
	}
	row = shutdownLoadAction(t, env.db, env.repo, row.ID)
	if row.Status != string(actionDone) || row.Finished == nil {
		t.Fatalf("cancel_run after restart = %+v, want done", row)
	}
}

// TestStopRestartProcessesTxPendingActions checks that pending rows from all
// shutdown write paths stay pending while the executor is stopped, standalone
// enqueues are still rejected, and restart processes every row once in action
// executor order.
func TestStopRestartProcessesTxPendingActions(t *testing.T) {
	env := newTickTestEnv(t)
	observed := tickTestBase.Add(-time.Hour)
	env.seedTarget("main", "base-combined", "base-combined", "base-combined", tickTestTimePtr(observed), nil)
	pr := 501
	landSeg := env.seedSegment("main", "train/main/combined-land", "base-combined", "head-land", "passed", &pr)
	env.seedLandAction(landSeg, nil, "main")
	checkSeg := env.seedSegment("main", "train/main/combined-check", "base-combined", "head-check", "accepted", nil)

	rec := &shutdownActionRecorder{}
	act := shutdownAttachActionExecutor(t, env.svc, rec)
	shutdownStartStopExecutor(t, act)
	arb := &tickTestArbiter{}
	env.svc.arb = arb
	actor := env.ensureActor("main")

	_, err := actor.commit(context.Background(), func(tx *gorm.DB, b *eventBatch) error {
		return completeLandingTx(context.Background(), env.svc, env.svc.failureActionExecutor(), tx, env.repo, "main", landSeg.ID, tickTestBase, b)
	})
	if err != nil {
		t.Fatalf("completeLandingTx: %v", err)
	}
	adm := admission{Target: "main", SegmentID: int(checkSeg.ID), Granted: true}
	if startErr := startCheck(context.Background(), env.svc, arb, env.svc.failureActionExecutor(), actor, adm, tickTestBase); startErr != nil {
		t.Fatalf("startCheck: %v", startErr)
	}
	_, err = actor.commit(context.Background(), func(tx *gorm.DB, _ *eventBatch) error {
		_, enqueueErr := act.Enqueue(context.Background(), tx, env.repo, actionIntent{
			Kind:      actionKindCancelRun,
			Target:    "main",
			SegmentID: checkSeg.ID,
			RunID:     9001,
		})
		return enqueueErr
	})
	if err != nil {
		t.Fatalf("enqueue cancel_run in transaction while stopped: %v", err)
	}

	pending := shutdownPendingActions(t, env.db, env.repo)
	wantOrder := []string{
		actionKindCloseCheckRequest,
		actionKindDeleteBranch,
		actionKindCreateCheckRequest,
		actionKindCancelRun,
	}
	if len(pending) != len(wantOrder) {
		t.Fatalf("pending actions = %+v, want %d", pending, len(wantOrder))
	}
	for i, want := range wantOrder {
		if pending[i].Kind != want {
			t.Fatalf("pending[%d] kind = %q, want %q", i, pending[i].Kind, want)
		}
	}
	if calls := rec.snapshot(); len(calls) != 0 {
		t.Fatalf("handlers called while stopped = %+v, want none", calls)
	}

	for _, tx := range []*gorm.DB{nil, env.db, env.db.WithContext(context.Background())} {
		if _, err := act.Enqueue(context.Background(), tx, env.repo, actionIntent{
			Kind:   actionKindDeleteBranch,
			Target: "main",
			Branch: "segment/standalone",
			Head:   "head-standalone",
		}); !errors.Is(err, errServiceStopping) {
			t.Fatalf("standalone Enqueue while stopped error = %v, want errServiceStopping", err)
		}
	}
	if err := act.ReconcilePending(context.Background()); !errors.Is(err, errServiceStopping) {
		t.Fatalf("ReconcilePending while stopped error = %v, want errServiceStopping", err)
	}
	if after := shutdownPendingActions(t, env.db, env.repo); len(after) != len(wantOrder) {
		t.Fatalf("pending actions after rejected enqueues = %+v, want %d", after, len(wantOrder))
	}

	shutdownRestartExecutor(t, act)
	if got := rec.kinds(); len(got) != len(wantOrder) {
		t.Fatalf("handler order after restart = %v, want %v", got, wantOrder)
	} else {
		for i := range wantOrder {
			if got[i] != wantOrder[i] {
				t.Fatalf("handler order after restart = %v, want %v", got, wantOrder)
			}
		}
	}
	for _, row := range shutdownLoadActions(t, env.db, env.repo) {
		if row.Kind == actionKindLand {
			if row.Status != string(actionDone) {
				t.Fatalf("land action status = %q, want done", row.Status)
			}
			continue
		}
		if row.Status != string(actionDone) || row.Finished == nil {
			t.Fatalf("action %d (%s) after restart = %+v, want done", row.ID, row.Kind, row)
		}
	}
	act.Kick()
	shutdownWaitIdle(t, act)
	if got := rec.kinds(); len(got) != len(wantOrder) {
		t.Fatalf("handler calls after duplicate Kick = %v, want %v", got, wantOrder)
	}
}
