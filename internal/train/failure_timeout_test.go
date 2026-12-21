package train

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
)

func wi4SeedFailedSegment(t *testing.T, env *tickTestEnv, target, branch, base, head, state string, checkPR *int, failedAt *time.Time) segmentRow {
	t.Helper()
	seg := env.seedSegment(target, branch, base, head, state, checkPR)
	if failedAt != nil {
		row := env.loadSegment(seg.ID)
		row.FailedAt = failedAt
		if err := env.svc.store.updateSegment(env.db, row); err != nil {
			t.Fatalf("updating failed_at for segment %d: %v", seg.ID, err)
		}
		seg.FailedAt = failedAt
	}
	return seg
}

func wi4FailureTimeoutState(env *tickTestEnv, target string, now time.Time) *tickState {
	return &tickState{Target: env.loadTarget(target), At: now, ObservedAt: now}
}

func wi4ActionsByKind(rows []actionRow, kind string) []actionRow {
	var out []actionRow
	for _, row := range rows {
		if row.Kind == kind {
			out = append(out, row)
		}
	}
	return out
}

// TestFailureTimeoutVoidsFailedAndLaterSegments checks timeout voids the failed
// segment and later open segments, rolls next_base, records timeout events and
// runs void hooks after commit.
func TestFailureTimeoutVoidsFailedAndLaterSegments(t *testing.T) {
	env := newTickTestEnv(t)
	now := tickTestBase
	env.seedBaselineTarget("main", "target-head", now.Add(-time.Hour))
	failedAt := now.Add(-30 * time.Minute)
	pr1, pr2 := 21, 22
	seg1 := wi4SeedFailedSegment(t, env, "main", "train/main/t1", "base-0", "head-1", "failed", &pr1, &failedAt)
	seg2 := env.seedSegment("main", "train/main/t2", "head-1", "head-2", "accepted", &pr2)
	seg3 := env.seedSegment("main", "train/main/t3", "head-2", "head-3", "checking", nil)

	hooks := &tickTestVoidHooks{}
	var hookMu sync.Mutex
	var hookProblems []string
	hooks.onCall = func(kind, target string, segmentIDs, actionIDs []int64) {
		hookMu.Lock()
		defer hookMu.Unlock()
		if target != "main" {
			hookProblems = append(hookProblems, "hook target = "+target+", want main")
		}
		tgt, found, err := env.svc.store.targetByKey(env.db, env.repo, "main")
		if err != nil || !found || tgt.NextBase != "target-head" {
			hookProblems = append(hookProblems, "hook observed target next_base not committed")
		}
		open, err := env.svc.store.openSegments(env.db, env.repo, "main")
		if err != nil || len(open) != 0 {
			hookProblems = append(hookProblems, "hook observed open segments not committed")
		}
		for _, id := range []int64{seg1.ID, seg2.ID, seg3.ID} {
			seg, found, err := env.svc.store.segmentByID(env.db, env.repo, id)
			if err != nil || !found || seg.State != "voided" || seg.Ended == nil {
				hookProblems = append(hookProblems, "hook observed uncommitted void state")
			}
		}
	}
	env.svc.voidSegmentHook = hooks
	env.svc.pendingActionHook = hooks
	actor := env.ensureActor("main")
	st := wi4FailureTimeoutState(env, "main", now)

	voided, err := stageFailureTimeout(context.Background(), env.svc, nil, nil, actor, st, now, 30*time.Minute)
	if err != nil {
		t.Fatalf("stageFailureTimeout: %v", err)
	}
	wantVoided := []int64{seg1.ID, seg2.ID, seg3.ID}
	if !reflect.DeepEqual(voided, wantVoided) {
		t.Fatalf("voided = %v, want %v", voided, wantVoided)
	}
	hookMu.Lock()
	problems := append([]string(nil), hookProblems...)
	hookMu.Unlock()
	if len(problems) != 0 {
		t.Errorf("hook observations: %v", problems)
	}
	for _, id := range wantVoided {
		got := env.loadSegment(id)
		if got.State != "voided" || got.Ended == nil || !got.Ended.Equal(now) || got.Why != "" {
			t.Fatalf("segment %d after timeout = %+v, want voided at %v with empty why", id, got, now)
		}
	}
	if target := env.loadTarget("main"); target.NextBase != "target-head" {
		t.Fatalf("target next_base after timeout = %q, want target-head", target.NextBase)
	}
	events := env.events("main")
	if len(events) != 3 {
		t.Fatalf("events after timeout = %+v, want three segment_voided", events)
	}
	for i, ev := range events {
		if ev.Type != "segment_voided" || ev.Target != "main" || ev.SegmentID != wantVoided[i] ||
			ev.Reason != "timeout" || ev.ReasonDetail != "" || ev.By != "system" ||
			ev.NextBase != "target-head" || !ev.At.Equal(now) {
			t.Fatalf("timeout event %d = %+v, want timeout by system next_base target-head", i, ev)
		}
	}
	actions := env.actions("main")
	if len(actions) != 2 {
		t.Fatalf("actions = %+v, want two close_check_request actions", actions)
	}
	for i, row := range actions {
		if row.Kind != actionKindCloseCheckRequest || row.Status != string(actionPending) ||
			row.Repo != env.repo || row.Target != "main" || !row.Created.Equal(now) {
			t.Fatalf("void action %d = %+v, want pending close_check_request for main at %v", i, row, now)
		}
		var intent closeCheckRequestIntent
		if err := json.Unmarshal([]byte(row.Intent), &intent); err != nil {
			t.Fatalf("decode action %d intent: %v", i, err)
		}
		wantPR, wantHead := pr1, seg1.Head
		if i == 1 {
			wantPR, wantHead = pr2, seg2.Head
		}
		if intent.Number != wantPR || intent.Head != wantHead {
			t.Errorf("action %d intent = %+v, want pr %d head %s", i, intent, wantPR, wantHead)
		}
	}
	calls := hooks.snapshot()
	if len(calls) != 2 || calls[0].kind != "segments" || calls[1].kind != "actions" {
		t.Fatalf("void hook calls = %+v, want segments then actions", calls)
	}
	if calls[0].target != "main" || !reflect.DeepEqual(calls[0].segmentIDs, wantVoided) {
		t.Errorf("segment hook = %+v, want main %v", calls[0], wantVoided)
	}
	wantActionIDs := []int64{actions[0].ID, actions[1].ID}
	if calls[1].target != "main" || !reflect.DeepEqual(calls[1].actionIDs, wantActionIDs) {
		t.Errorf("pending hook = %+v, want main %v", calls[1], wantActionIDs)
	}
}

// TestFailureTimeoutCancelPreviousOpenHeadStage checks timeout rolls next_base
// back to the previous open/landed head and avoids voiding before deadline.
func TestFailureTimeoutCancelPreviousOpenHeadStage(t *testing.T) {
	t.Run("previous open head", func(t *testing.T) {
		env := newTickTestEnv(t)
		now := tickTestBase
		env.seedBaselineTarget("main", "target-head", now.Add(-time.Hour))
		prev := env.seedSegment("main", "train/main/prev", "target-head", "head-prev", "passed", nil)
		failedAt := now.Add(-31 * time.Minute)
		failed := wi4SeedFailedSegment(t, env, "main", "train/main/fail", "head-prev", "head-fail", "failed", nil, &failedAt)
		after := env.seedSegment("main", "train/main/after", "head-fail", "head-after", "accepted", nil)
		actor := env.ensureActor("main")
		voided, err := stageFailureTimeout(context.Background(), env.svc, nil, nil, actor,
			wi4FailureTimeoutState(env, "main", now), now, 30*time.Minute)
		if err != nil {
			t.Fatalf("stageFailureTimeout: %v", err)
		}
		if want := []int64{failed.ID, after.ID}; !reflect.DeepEqual(voided, want) {
			t.Fatalf("voided = %v, want %v", voided, want)
		}
		if target := env.loadTarget("main"); target.NextBase != "head-prev" {
			t.Fatalf("target next_base = %q, want head-prev", target.NextBase)
		}
		if got := env.loadSegment(prev.ID); got.State != "passed" || got.Ended != nil {
			t.Errorf("previous segment = %+v, want still open passed", got)
		}
		for _, ev := range env.events("main") {
			if ev.NextBase != "head-prev" {
				t.Errorf("event next_base = %q, want head-prev", ev.NextBase)
			}
		}
	})

	t.Run("falls back to last landed head", func(t *testing.T) {
		env := newTickTestEnv(t)
		now := tickTestBase
		old := now.Add(-time.Hour)
		env.seedTarget("main", "external-head", "initial-next", "landed-head", &old, nil)
		failedAt := now.Add(-31 * time.Minute)
		seg := wi4SeedFailedSegment(t, env, "main", "train/main/fail", "landed-head", "head-fail", "failed", nil, &failedAt)
		actor := env.ensureActor("main")
		voided, err := stageFailureTimeout(context.Background(), env.svc, nil, nil, actor,
			wi4FailureTimeoutState(env, "main", now), now, 30*time.Minute)
		if err != nil {
			t.Fatalf("stageFailureTimeout: %v", err)
		}
		if want := []int64{seg.ID}; !reflect.DeepEqual(voided, want) {
			t.Fatalf("voided = %v, want %v", voided, want)
		}
		if target := env.loadTarget("main"); target.NextBase != "landed-head" {
			t.Fatalf("target next_base = %q, want landed-head", target.NextBase)
		}
		events := env.events("main")
		if len(events) != 1 || events[0].NextBase != "landed-head" {
			t.Errorf("events = %+v, want one with next_base landed-head", events)
		}
	})

	t.Run("does not void before deadline", func(t *testing.T) {
		env := newTickTestEnv(t)
		now := tickTestBase
		env.seedBaselineTarget("main", "target-head", now.Add(-time.Hour))
		failedAt := now.Add(-30*time.Minute + time.Second)
		seg := wi4SeedFailedSegment(t, env, "main", "train/main/soon", "target-head", "head-soon", "failed", nil, &failedAt)
		hooks := &tickTestVoidHooks{}
		env.svc.voidSegmentHook = hooks
		env.svc.pendingActionHook = hooks
		actor := env.ensureActor("main")
		voided, err := stageFailureTimeout(context.Background(), env.svc, nil, nil, actor,
			wi4FailureTimeoutState(env, "main", now), now, 30*time.Minute)
		if err != nil {
			t.Fatalf("stageFailureTimeout: %v", err)
		}
		if len(voided) != 0 {
			t.Fatalf("voided before deadline = %v, want none", voided)
		}
		if got := env.loadSegment(seg.ID); got.State != "failed" {
			t.Fatalf("segment before deadline = %q, want failed", got.State)
		}
		if events := env.events("main"); len(events) != 0 {
			t.Fatalf("events before deadline = %v, want none", events)
		}
		if calls := hooks.snapshot(); len(calls) != 0 {
			t.Fatalf("void hooks before deadline = %+v, want none", calls)
		}
	})
}

// TestFailureTimeoutCountsDuringPause checks paused targets still void timed-out
// failed segments.
func TestFailureTimeoutCountsDuringPause(t *testing.T) {
	env := newTickTestEnv(t)
	now := tickTestBase
	env.seedBaselineTarget("main", "target-head", now.Add(-time.Hour))
	target := env.loadTarget("main")
	target.Paused = true
	if err := env.svc.store.updateTarget(env.db, target); err != nil {
		t.Fatalf("pausing target: %v", err)
	}
	failedAt := now.Add(-31 * time.Minute)
	seg := wi4SeedFailedSegment(t, env, "main", "train/main/paused-timeout", "target-head", "head-pt", "failed", nil, &failedAt)
	actor := env.ensureActor("main")
	voided, err := stageFailureTimeout(context.Background(), env.svc, nil, nil, actor,
		wi4FailureTimeoutState(env, "main", now), now, 30*time.Minute)
	if err != nil {
		t.Fatalf("stageFailureTimeout paused: %v", err)
	}
	if want := []int64{seg.ID}; !reflect.DeepEqual(voided, want) {
		t.Fatalf("voided during pause = %v, want %v", voided, want)
	}
	if got := env.loadSegment(seg.ID); got.State != "voided" {
		t.Fatalf("segment during pause = %q, want voided", got.State)
	}
	events := env.events("main")
	if len(events) != 1 || events[0].Type != "segment_voided" || events[0].Reason != "timeout" || events[0].By != "system" {
		t.Fatalf("events during pause = %+v, want timeout segment_voided", events)
	}
}

// TestFailureTimeoutUsesCommitTime checks deadline comparison uses the passed
// tick time while void state, events and actions use commit clock time.
func TestFailureTimeoutUsesCommitTime(t *testing.T) {
	t.Run("void uses commit clock", func(t *testing.T) {
		env := newTickTestEnv(t)
		now := tickTestBase
		env.seedBaselineTarget("main", "target-head", now.Add(-time.Hour))
		pr := 77
		failedAt := now.Add(-30 * time.Minute)
		seg := wi4SeedFailedSegment(t, env, "main", "train/main/timeout-commit", "target-head", "head-to", "failed", &pr, &failedAt)
		const advance = 5 * time.Minute
		env.clk.Advance(advance)
		commitAt := now.Add(advance)
		actor := env.ensureActor("main")
		voided, err := stageFailureTimeout(context.Background(), env.svc, nil, nil, actor,
			wi4FailureTimeoutState(env, "main", now), now, 30*time.Minute)
		if err != nil {
			t.Fatalf("stageFailureTimeout: %v", err)
		}
		if want := []int64{seg.ID}; !reflect.DeepEqual(voided, want) {
			t.Fatalf("voided = %v, want %v", voided, want)
		}
		got := env.loadSegment(seg.ID)
		if got.State != "voided" || got.Ended == nil || !got.Ended.Equal(commitAt) {
			t.Fatalf("voided segment = %+v, want ended %v", got, commitAt)
		}
		events := env.events("main")
		if len(events) != 1 || events[0].Type != "segment_voided" || !events[0].At.Equal(commitAt) {
			t.Fatalf("events = %+v, want segment_voided at %v", events, commitAt)
		}
		actions := env.actions("main")
		if len(actions) != 1 || actions[0].Kind != actionKindCloseCheckRequest || !actions[0].Created.Equal(commitAt) {
			t.Fatalf("actions = %+v, want close_check_request created at %v", actions, commitAt)
		}
	})

	t.Run("deadline comparison keeps passed now", func(t *testing.T) {
		env := newTickTestEnv(t)
		now := tickTestBase
		env.seedBaselineTarget("main", "target-head", now.Add(-time.Hour))
		failedAt := now.Add(-30*time.Minute + time.Second)
		seg := wi4SeedFailedSegment(t, env, "main", "train/main/timeout-compare", "target-head", "head-tc", "failed", nil, &failedAt)
		env.clk.Advance(5 * time.Minute)
		actor := env.ensureActor("main")
		voided, err := stageFailureTimeout(context.Background(), env.svc, nil, nil, actor,
			wi4FailureTimeoutState(env, "main", now), now, 30*time.Minute)
		if err != nil {
			t.Fatalf("stageFailureTimeout: %v", err)
		}
		if len(voided) != 0 {
			t.Fatalf("voided = %v, want none before tick-time deadline", voided)
		}
		if got := env.loadSegment(seg.ID); got.State != "failed" {
			t.Errorf("segment = %q, want failed", got.State)
		}
	})
}

// TestFailureTimeoutActionsMap checks void actions include close_check_request
// for PR-backed segments and cancel_run only for open runs.
func TestFailureTimeoutActionsMap(t *testing.T) {
	env := newTickTestEnv(t)
	now := tickTestBase
	env.seedBaselineTarget("main", "target-head", now.Add(-time.Hour))
	pr := 55
	failedAt := now.Add(-31 * time.Minute)
	seg := wi4SeedFailedSegment(t, env, "main", "train/main/cancel-runs", "target-head", "head-run", "failed", &pr, &failedAt)
	openRun := env.seedRun(seg.ID, 801)
	endedRun := env.seedRun(seg.ID, 802)
	endedRow := endedRun
	endedAt := now.Add(-time.Minute)
	endedRow.Ended = &endedAt
	if err := env.svc.store.updateRun(env.db, endedRow); err != nil {
		t.Fatalf("ending run: %v", err)
	}
	actor := env.ensureActor("main")
	voided, err := stageFailureTimeout(context.Background(), env.svc, nil, nil, actor,
		wi4FailureTimeoutState(env, "main", now), now, 30*time.Minute)
	if err != nil {
		t.Fatalf("stageFailureTimeout: %v", err)
	}
	if want := []int64{seg.ID}; !reflect.DeepEqual(voided, want) {
		t.Fatalf("voided = %v, want %v", voided, want)
	}
	rows := env.actions("main")
	if len(rows) != 2 {
		t.Fatalf("actions = %+v, want close_check_request and cancel_run", rows)
	}
	closeRows := wi4ActionsByKind(rows, actionKindCloseCheckRequest)
	cancelRows := wi4ActionsByKind(rows, actionKindCancelRun)
	if len(closeRows) != 1 || len(cancelRows) != 1 {
		t.Fatalf("action kinds = close %d cancel %d, want 1/1", len(closeRows), len(cancelRows))
	}
	var closeIntent closeCheckRequestIntent
	if err := json.Unmarshal([]byte(closeRows[0].Intent), &closeIntent); err != nil {
		t.Fatalf("decode close intent: %v", err)
	}
	if closeIntent.Number != pr || closeIntent.Branch != seg.Branch || closeIntent.Head != seg.Head {
		t.Errorf("close intent = %+v, want pr %d branch %s head %s", closeIntent, pr, seg.Branch, seg.Head)
	}
	var cancelIntent cancelRunIntent
	if err := json.Unmarshal([]byte(cancelRows[0].Intent), &cancelIntent); err != nil {
		t.Fatalf("decode cancel intent: %v", err)
	}
	if cancelIntent.RunID != openRun.GitHubRunID || cancelIntent.SegmentID != seg.ID {
		t.Errorf("cancel intent = %+v, want open run %d segment %d (not ended run %d)",
			cancelIntent, openRun.GitHubRunID, seg.ID, endedRun.GitHubRunID)
	}
	for _, row := range rows {
		if row.Status != string(actionPending) || row.Repo != env.repo || row.Target != "main" || !row.Created.Equal(now) {
			t.Errorf("action row = %+v, want pending project-scoped at %v", row, now)
		}
	}
}

// TestFailureTimeoutHookErrors checks hook failures are returned alongside
// committed voided segments without rolling the transaction back.
func TestFailureTimeoutHookErrors(t *testing.T) {
	env := newTickTestEnv(t)
	now := tickTestBase
	env.seedBaselineTarget("main", "target-head", now.Add(-time.Hour))
	pr := 44
	failedAt := now.Add(-31 * time.Minute)
	seg := wi4SeedFailedSegment(t, env, "main", "train/main/hook-err", "target-head", "head-he", "failed", &pr, &failedAt)
	hooks := &tickTestVoidHooks{
		segmentErr: errors.New("segment hook failed"),
		pendingErr: errors.New("pending hook failed"),
	}
	env.svc.voidSegmentHook = hooks
	env.svc.pendingActionHook = hooks
	actor := env.ensureActor("main")
	voided, err := stageFailureTimeout(context.Background(), env.svc, nil, nil, actor,
		wi4FailureTimeoutState(env, "main", now), now, 30*time.Minute)
	if want := []int64{seg.ID}; !reflect.DeepEqual(voided, want) {
		t.Fatalf("voided with hook errors = %v, want %v", voided, want)
	}
	if err == nil {
		t.Fatal("stageFailureTimeout hook error = nil, want joined hook error")
	}
	if !errors.Is(err, hooks.segmentErr) || !errors.Is(err, hooks.pendingErr) {
		t.Errorf("error = %v, want both hook errors", err)
	}
	if !strings.Contains(err.Error(), "segments voided hook") || !strings.Contains(err.Error(), "pending actions hook") {
		t.Errorf("error = %v, want wrapped hook labels", err)
	}
	if got := env.loadSegment(seg.ID); got.State != "voided" {
		t.Errorf("segment state = %q, want voided despite hook error", got.State)
	}
	if events := env.events("main"); len(events) != 1 || events[0].Type != "segment_voided" {
		t.Errorf("events = %+v, want committed segment_voided event", events)
	}
	if calls := hooks.snapshot(); len(calls) != 2 || calls[0].kind != "segments" || calls[1].kind != "actions" {
		t.Errorf("hook calls = %+v, want segments then actions", calls)
	}
}

// TestFailureTimeoutContextCancel checks cancellation stops before voiding.
func TestFailureTimeoutContextCancel(t *testing.T) {
	env := newTickTestEnv(t)
	now := tickTestBase
	env.seedBaselineTarget("main", "target-head", now.Add(-time.Hour))
	failedAt := now.Add(-31 * time.Minute)
	seg := wi4SeedFailedSegment(t, env, "main", "train/main/canceled", "target-head", "head-cancel", "failed", nil, &failedAt)
	hooks := &tickTestVoidHooks{}
	env.svc.voidSegmentHook = hooks
	env.svc.pendingActionHook = hooks
	actor := env.ensureActor("main")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	voided, err := stageFailureTimeout(ctx, env.svc, nil, nil, actor,
		wi4FailureTimeoutState(env, "main", now), now, 30*time.Minute)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("stageFailureTimeout canceled = %v, want context.Canceled", err)
	}
	if len(voided) != 0 {
		t.Fatalf("voided canceled = %v, want none", voided)
	}
	if got := env.loadSegment(seg.ID); got.State != "failed" || got.Ended != nil {
		t.Errorf("segment after cancel = %+v, want still failed", got)
	}
	if events := env.events("main"); len(events) != 0 {
		t.Errorf("events after cancel = %+v, want none", events)
	}
	if calls := hooks.snapshot(); len(calls) != 0 {
		t.Errorf("hooks after cancel = %+v, want none", calls)
	}
}

// TestFailureTimeoutNilGuardsAndStateFallback checks disabled and missing
// targets return empty outcomes and a nil actor falls back to tickState.
func TestFailureTimeoutNilGuardsAndStateFallback(t *testing.T) {
	now := tickTestBase
	if voided, err := stageFailureTimeout(context.Background(), nil, nil, nil, nil, nil, now, 30*time.Minute); err != nil || len(voided) != 0 {
		t.Errorf("nil service = %v/%v, want empty/nil", voided, err)
	}
	env := newTickTestEnv(t)
	if voided, err := stageFailureTimeout(context.Background(), env.svc, nil, nil, nil, nil, now, 30*time.Minute); err != nil || len(voided) != 0 {
		t.Errorf("missing target name = %v/%v, want empty/nil", voided, err)
	}
	if voided, err := stageFailureTimeout(context.Background(), env.svc, nil, nil, env.ensureActor("main"), nil, now, 0); err != nil || len(voided) != 0 {
		t.Errorf("zero timeout = %v/%v, want empty/nil", voided, err)
	}
	env.seedBaselineTarget("main", "target-head", now.Add(-time.Hour))
	failedAt := now.Add(-31 * time.Minute)
	seg := wi4SeedFailedSegment(t, env, "main", "train/main/state-fallback", "target-head", "head-sf", "failed", nil, &failedAt)

	voided, err := stageFailureTimeout(context.Background(), env.svc, nil, nil, &targetActor{},
		&tickState{At: now, ObservedAt: now}, now, 30*time.Minute)
	if err != nil || len(voided) != 0 {
		t.Fatalf("missing state target = %v/%v, want empty/nil", voided, err)
	}

	voided, err = stageFailureTimeout(context.Background(), env.svc, nil, nil, nil,
		&tickState{Target: targetRow{Target: "main"}, At: now, ObservedAt: now}, now, 30*time.Minute)
	if err != nil {
		t.Fatalf("state fallback: %v", err)
	}
	if want := []int64{seg.ID}; !reflect.DeepEqual(voided, want) {
		t.Fatalf("state fallback voided = %v, want %v", voided, want)
	}
	if got := env.loadSegment(seg.ID); got.State != "voided" {
		t.Errorf("segment state = %q, want voided", got.State)
	}

	env2 := newTickTestEnv(t)
	invalidAt := now.Add(-time.Minute)
	env2.seedTarget("main", "target-head", "target-head", "target-head", &invalidAt, &invalidAt)
	failedAt2 := now.Add(-31 * time.Minute)
	seg2 := wi4SeedFailedSegment(t, env2, "main", "train/main/invalid", "target-head", "head-inv", "failed", nil, &failedAt2)
	actor2 := env2.ensureActor("main")
	voided, err = stageFailureTimeout(context.Background(), env2.svc, nil, nil, actor2,
		wi4FailureTimeoutState(env2, "main", now), now, 30*time.Minute)
	if err != nil || len(voided) != 0 {
		t.Errorf("invalid target = %v/%v, want empty/nil", voided, err)
	}
	if got := env2.loadSegment(seg2.ID); got.State != "failed" {
		t.Errorf("invalid target segment = %q, want failed", got.State)
	}
	env3 := newTickTestEnv(t)
	actor3 := env3.ensureActor("main")
	voided, err = stageFailureTimeout(context.Background(), env3.svc, nil, nil, actor3,
		&tickState{Target: targetRow{Target: "main"}}, now, 30*time.Minute)
	if err != nil || len(voided) != 0 {
		t.Errorf("missing target row = %v/%v, want empty/nil", voided, err)
	}
}

// TestFailureTimeoutProjectIsolation checks two projects sharing one database
// only void their own target rows, events and actions.
func TestFailureTimeoutProjectIsolation(t *testing.T) {
	db := newStoreTestDB(t)
	now := tickTestBase
	envA := newTickTestEnvWithProject(t, db, external.Project{ID: 7, Name: "acme/a", Target: "main"})
	envB := newTickTestEnvWithProject(t, db, external.Project{ID: 8, Name: "acme/b", Target: "main"})
	envA.seedBaselineTarget("main", "target-head", now.Add(-time.Hour))
	envB.seedBaselineTarget("main", "target-head", now.Add(-time.Hour))
	failedAt := now.Add(-31 * time.Minute)
	prA, prB := 71, 72
	segA := wi4SeedFailedSegment(t, envA, "main", "train/main/a", "target-head", "head-a", "failed", &prA, &failedAt)
	segB := wi4SeedFailedSegment(t, envB, "main", "train/main/b", "target-head", "head-b", "failed", &prB, &failedAt)
	actorA := envA.ensureActor("main")
	voided, err := stageFailureTimeout(context.Background(), envA.svc, nil, nil, actorA,
		wi4FailureTimeoutState(envA, "main", now), now, 30*time.Minute)
	if err != nil {
		t.Fatalf("stageFailureTimeout project A: %v", err)
	}
	if want := []int64{segA.ID}; !reflect.DeepEqual(voided, want) {
		t.Fatalf("project A voided = %v, want %v", voided, want)
	}
	if got := envA.loadSegment(segA.ID); got.State != "voided" {
		t.Errorf("project A segment = %q, want voided", got.State)
	}
	if got := envB.loadSegment(segB.ID); got.State != "failed" || got.Ended != nil {
		t.Errorf("project B segment = %+v, want still failed", got)
	}
	if events := envA.events("main"); len(events) != 1 || events[0].SegmentID != segA.ID {
		t.Errorf("project A events = %+v, want one for segment A", events)
	}
	if events := envB.events("main"); len(events) != 0 {
		t.Errorf("project B events = %+v, want none", events)
	}
	actionsA := envA.actions("main")
	if len(actionsA) != 1 || !strings.Contains(actionsA[0].Intent, segA.Branch) {
		t.Errorf("project A actions = %+v, want one close_check_request for segment A", actionsA)
	}
	if actionsB := envB.actions("main"); len(actionsB) != 0 {
		t.Errorf("project B actions = %+v, want none", actionsB)
	}
}

// TestFailureTimeoutProblemMapping checks error mapping for void commit failures.
func TestFailureTimeoutProblemMapping(t *testing.T) {
	perr := newInvalidStateProblem("invalid", "detail", nil)
	if got := failureTimeoutProblem(nil, perr); got != perr {
		t.Errorf("problem error = %v, want identity", got)
	}
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "context canceled", err: context.Canceled},
		{name: "deadline", err: context.DeadlineExceeded},
		{name: "actor stopped", err: errActorStopped},
		{name: "store", err: errors.New("store failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := failureTimeoutProblem(nil, tc.err)
			if got == nil {
				t.Fatal("problem = nil, want internal server problem")
			}
			p := apperr.Problem(got)
			if got.Code != apperr.Internal || p.Status != 500 || p.Type != apperr.ProblemType(apperr.Internal) || p.Title != "Internal Server Error" {
				t.Errorf("problem = %d %q %q, want 500 Internal Server Error", p.Status, p.Title, p.Type)
			}
		})
	}
}

// TestFailureTimeoutStopsActorOnServiceStop checks actors retire cleanly after
// timeout voiding so no goroutines leak.
func TestFailureTimeoutStopsActorOnServiceStop(t *testing.T) {
	env := newTickTestEnv(t)
	now := tickTestBase
	env.seedBaselineTarget("main", "target-head", now.Add(-time.Hour))
	failedAt := now.Add(-31 * time.Minute)
	wi4SeedFailedSegment(t, env, "main", "train/main/stop", "target-head", "head-stop", "failed", nil, &failedAt)
	actor := env.ensureActor("main")
	if _, err := stageFailureTimeout(context.Background(), env.svc, nil, nil, actor,
		wi4FailureTimeoutState(env, "main", now), now, 30*time.Minute); err != nil {
		t.Fatalf("stageFailureTimeout: %v", err)
	}
	stopCtx, cancel := context.WithTimeout(context.Background(), tickTestTimeout)
	defer cancel()
	if err := env.svc.Stop(stopCtx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	select {
	case <-actor.done:
	case <-time.After(tickTestTimeout):
		t.Fatal("actor goroutine did not stop after timeout voiding")
	}
}
