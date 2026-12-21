package train

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"gorm.io/gorm"
)

// TestActionExecutorAllowsTxEnqueueWhileStopped checks that a stopped executor
// accepts a pending action in a caller transaction, defers visibility and
// processing until commit and restart, and then processes it exactly once.
func TestActionExecutorAllowsTxEnqueueWhileStopped(t *testing.T) {
	gh := newActionTestGitHub()
	env := newActionTestEnvWith(t, gh)
	var calls atomic.Int64
	env.act.Register(actionKindCreateCheckRequest, func(context.Context, *gorm.DB, actionRow) (actionResult, actionOutcome, error) {
		calls.Add(1)
		return actionResult{Number: 12}, actionDone, nil
	})
	if err := env.act.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := env.act.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	intent := actionIntent{
		Kind:   actionKindCreateCheckRequest,
		Target: "main",
		Branch: "segment/a",
		Head:   "head-commit",
		Title:  "check",
	}
	tx := env.db.Begin()
	if tx.Error != nil {
		t.Fatalf("beginning transaction: %v", tx.Error)
	}
	id, err := env.act.Enqueue(context.Background(), tx, env.repo, intent)
	if err != nil {
		_ = tx.Rollback()
		t.Fatalf("Enqueue in transaction while stopped: %v", err)
	}

	var visible int64
	if err := env.db.Table("train_actions").Where("id = ?", id).Count(&visible).Error; err != nil {
		_ = tx.Rollback()
		t.Fatalf("counting uncommitted action: %v", err)
	}
	if visible != 0 {
		_ = tx.Rollback()
		t.Fatalf("uncommitted action visible count = %d, want 0", visible)
	}
	env.act.Kick()
	env.act.mu.Lock()
	started := env.act.workerStarted
	env.act.mu.Unlock()
	if started {
		_ = tx.Rollback()
		t.Fatal("Kick while stopped started worker")
	}
	if err := env.act.WaitIdle(context.Background()); err != nil {
		_ = tx.Rollback()
		t.Fatalf("WaitIdle while stopped: %v", err)
	}
	if err := env.act.ReconcilePending(context.Background()); !errors.Is(err, errServiceStopping) {
		_ = tx.Rollback()
		t.Fatalf("ReconcilePending while stopped error = %v, want errServiceStopping", err)
	}
	if err := tx.Commit().Error; err != nil {
		t.Fatalf("committing transaction: %v", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("handler calls while stopped before commit = %d, want 0", calls.Load())
	}

	row := env.loadAction(t, id)
	if row.Status != string(actionPending) || row.Finished != nil {
		t.Fatalf("row after commit status=%q finished=%v, want pending with nil finished", row.Status, row.Finished)
	}
	env.act.Kick()
	env.act.mu.Lock()
	started = env.act.workerStarted
	env.act.mu.Unlock()
	if started {
		t.Fatal("Kick while stopped after commit started worker")
	}
	if err := env.act.WaitIdle(context.Background()); err != nil {
		t.Fatalf("WaitIdle while stopped after commit: %v", err)
	}
	if err := env.act.ReconcilePending(context.Background()); !errors.Is(err, errServiceStopping) {
		t.Fatalf("ReconcilePending while stopped after commit error = %v, want errServiceStopping", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("handler calls while stopped after commit = %d, want 0", calls.Load())
	}
	if row = env.loadAction(t, id); row.Status != string(actionPending) {
		t.Fatalf("status while stopped after commit = %q, want pending", row.Status)
	}
	branches, deleted, reruns, cancelled := gh.snapshot()
	if len(branches) != 0 || len(deleted) != 0 || len(reruns) != 0 || len(cancelled) != 0 {
		t.Fatalf("GitHub calls while stopped = branches:%v deleted:%v reruns:%v cancelled:%v, want none", branches, deleted, reruns, cancelled)
	}

	if err := env.act.Start(context.Background()); err != nil {
		t.Fatalf("restart Start: %v", err)
	}
	env.act.Kick()
	env.waitIdle(t)
	if calls.Load() != 1 {
		t.Fatalf("handler calls after restart = %d, want 1", calls.Load())
	}
	row = env.loadAction(t, id)
	if row.Status != string(actionDone) || row.Finished == nil {
		t.Fatalf("final row status=%q finished=%v, want done with finished time", row.Status, row.Finished)
	}
	env.act.Kick()
	env.waitIdle(t)
	if calls.Load() != 1 {
		t.Fatalf("handler calls after duplicate Kick = %d, want 1", calls.Load())
	}
}

// TestActionExecutorRejectsStandaloneEnqueueWhileStopped checks that a stopped
// executor rejects nil and root or session DB handles without adding rows.
func TestActionExecutorRejectsStandaloneEnqueueWhileStopped(t *testing.T) {
	env := newActionTestEnv(t)
	if err := env.act.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := env.act.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	intent := actionIntent{Kind: actionKindCreateCheckRequest, Target: "main", Head: "h"}
	cases := []struct {
		name string
		tx   *gorm.DB
	}{
		{name: "nil handle", tx: nil},
		{name: "root handle", tx: env.db},
		{name: "session handle", tx: env.db.WithContext(context.Background())},
	}
	for _, tc := range cases {
		if _, err := env.act.Enqueue(context.Background(), tc.tx, env.repo, intent); !errors.Is(err, errServiceStopping) {
			t.Errorf("%s Enqueue error = %v, want errServiceStopping", tc.name, err)
		}
	}
	var count int64
	if err := env.db.Table("train_actions").Where("repo = ?", env.repo).Count(&count).Error; err != nil {
		t.Fatalf("counting actions: %v", err)
	}
	if count != 0 {
		t.Fatalf("actions written while stopped = %d, want 0", count)
	}

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := env.act.Enqueue(canceledCtx, env.db, env.repo, intent); !errors.Is(err, context.Canceled) {
		t.Fatalf("Enqueue with canceled context while stopped error = %v, want context.Canceled", err)
	}
}

// TestActionExecutorStoppedTxRollback checks that rolling back a transaction
// owned by a stopped executor leaves no action row and triggers no work.
func TestActionExecutorStoppedTxRollback(t *testing.T) {
	env := newActionTestEnv(t)
	var calls atomic.Int64
	env.act.Register(actionKindCreateCheckRequest, func(context.Context, *gorm.DB, actionRow) (actionResult, actionOutcome, error) {
		calls.Add(1)
		return actionResult{Number: 13}, actionDone, nil
	})
	if err := env.act.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := env.act.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	tx := env.db.Begin()
	if tx.Error != nil {
		t.Fatalf("beginning transaction: %v", tx.Error)
	}
	id, err := env.act.Enqueue(context.Background(), tx, env.repo, actionIntent{
		Kind:   actionKindCreateCheckRequest,
		Target: "main",
		Head:   "h",
	})
	if err != nil {
		_ = tx.Rollback()
		t.Fatalf("Enqueue in transaction while stopped: %v", err)
	}
	if err := tx.Rollback().Error; err != nil {
		t.Fatalf("rollback: %v", err)
	}

	var count int64
	if err := env.db.Table("train_actions").Where("id = ?", id).Count(&count).Error; err != nil {
		t.Fatalf("counting rolled back action: %v", err)
	}
	if count != 0 {
		t.Fatalf("rolled back action count = %d, want 0", count)
	}
	env.act.Kick()
	if err := env.act.WaitIdle(context.Background()); err != nil {
		t.Fatalf("WaitIdle while stopped: %v", err)
	}
	if err := env.act.ReconcilePending(context.Background()); !errors.Is(err, errServiceStopping) {
		t.Fatalf("ReconcilePending while stopped error = %v, want errServiceStopping", err)
	}
	if err := env.act.Start(context.Background()); err != nil {
		t.Fatalf("restart Start: %v", err)
	}
	env.act.Kick()
	env.waitIdle(t)
	if calls.Load() != 0 {
		t.Fatalf("handler calls after rollback and restart = %d, want 0", calls.Load())
	}
	if err := env.db.Table("train_actions").Where("id = ?", id).Count(&count).Error; err != nil {
		t.Fatalf("counting rolled back action after restart: %v", err)
	}
	if count != 0 {
		t.Fatalf("rolled back action count after restart = %d, want 0", count)
	}
}
