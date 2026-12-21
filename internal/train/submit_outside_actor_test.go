package train

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
)

type submitOutsideOutcome struct {
	resp SubmitResponse
	err  error
}

func submitOutsideBlockActor(t *testing.T, actor *targetActor) func() {
	t.Helper()
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	go func() {
		_ = actor.run(context.Background(), func() error {
			close(started)
			<-release
			return nil
		})
	}()
	submitOutsideWaitSignal(t, started, "blocking actor task")
	return unblock
}

func submitOutsideBlockBranchHead(t *testing.T, gh *submitTestGitHub, branch, head string) (<-chan struct{}, func()) {
	t.Helper()
	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	gh.setBranchHook(func(_ context.Context, name string) (string, error, bool) {
		if name != branch {
			return "", nil, false
		}
		enterOnce.Do(func() {
			close(entered)
			<-release
		})
		return head, nil, true
	})
	return entered, unblock
}

func submitOutsideBlockValidation(t *testing.T, ext *submitTestExternal) (<-chan struct{}, func()) {
	t.Helper()
	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	ext.mu.Lock()
	ext.validateFn = func(_ context.Context, _ external.ProjectID, _, _ string) (external.LinearState, error) {
		enterOnce.Do(func() {
			close(entered)
			<-release
		})
		return external.LinearOK, nil
	}
	ext.mu.Unlock()
	return entered, unblock
}

func submitOutsideAwaited(t *testing.T, ch <-chan submitOutsideOutcome, what string) submitOutsideOutcome {
	t.Helper()
	select {
	case outcome := <-ch:
		return outcome
	case <-time.After(10 * time.Second):
		t.Fatalf("%s did not finish within 10s", what)
		return submitOutsideOutcome{}
	}
}

func submitOutsideWaitSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatalf("%s did not start within 2s", what)
	}
}

func submitOutsideWaitActorPending(t *testing.T, actor *targetActor, want int) {
	t.Helper()
	timeout := time.After(submitTestHang)
	for {
		actor.mu.Lock()
		pending := actor.pending
		change := actor.change
		actor.mu.Unlock()
		if pending >= want {
			return
		}
		select {
		case <-change:
		case <-timeout:
			t.Fatalf("timed out waiting for actor pending=%d, have %d", want, pending)
		}
	}
}

func submitOutsideWaitActorStopping(t *testing.T, actor *targetActor) {
	t.Helper()
	timeout := time.After(submitTestHang)
	for {
		actor.mu.Lock()
		stopping := actor.stopping || actor.stopped
		change := actor.change
		actor.mu.Unlock()
		if stopping {
			return
		}
		select {
		case <-change:
		case <-timeout:
			t.Fatal("timed out waiting for actor to stop")
		}
	}
}

func submitOutsideEventCount(t *testing.T, env *submitTestEnv, target, eventType string) int {
	t.Helper()
	count := 0
	for _, event := range submitStoredEvents(t, env.db, env.svc.repoKey(), target) {
		if event.Type == eventType {
			count++
		}
	}
	return count
}

func submitOutsideUseRealTick(t *testing.T) {
	t.Helper()
	saved := runtimeSeams
	runtimeSeams.runTick = (*targetActor).runActorTick
	runtimeSeams.tryTick = (*targetActor).tryActorTick
	t.Cleanup(func() { runtimeSeams = saved })
}

func submitOutsideRequirePausedSubmitRejected(t *testing.T, env *submitTestEnv, outcome submitOutsideOutcome) {
	t.Helper()
	perr := submitCheckProblem(t, outcome.err, http.StatusConflict, "invalid-state")
	if perr.Title != "target is paused" {
		t.Errorf("submit problem title = %q, want %q", perr.Title, "target is paused")
	}
	row, found, err := env.svc.store.targetByKey(env.db, env.svc.repoKey(), "main")
	if err != nil || !found {
		t.Fatalf("loading target after rejected submit: found=%v err=%v", found, err)
	}
	if !row.Paused || row.PausedReason != "maintenance" {
		t.Errorf("target after rejected submit = paused %v reason %q, want paused with maintenance", row.Paused, row.PausedReason)
	}
	if count := submitTestCount(t, env.db, "train_segments"); count != 0 {
		t.Errorf("segments = %d, want 0", count)
	}
	if count := submitOutsideEventCount(t, env, "main", "segment_accepted"); count != 0 {
		t.Errorf("segment_accepted events = %d, want 0", count)
	}
}

// TestSubmitPauseDoesNotWaitForBlockedBranchHead checks Pause completes while Submit waits on the segment branch head read.
func TestSubmitPauseDoesNotWaitForBlockedBranchHead(t *testing.T) {
	base := submitTestSHA('1')
	branch := "train/main/seg"
	head := submitTestSHA('2')
	env := newSubmitTestService(t, submitTestServiceOptions{})
	env.gh.setBranch("main", base)
	env.gh.setBranch(branch, head)
	submitRegisterTarget(t, env, "main", base)
	entered, unblock := submitOutsideBlockBranchHead(t, env.gh, branch, head)

	results := make(chan submitOutsideOutcome, 1)
	go func() {
		resp, err := env.svc.Submit(context.Background(), SubmitRequest{
			Target: "main", Branch: branch, Head: head, Base: base, RequestedBy: "dev",
		})
		results <- submitOutsideOutcome{resp: resp, err: err}
	}()
	submitOutsideWaitSignal(t, entered, "submit blocked branch head read")

	pauseStart := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	pauseResp, pauseErr := env.svc.Pause(ctx, PauseRequest{Target: "main", RequestedBy: "ops", Reason: "maintenance"})
	cancel()
	elapsed := time.Since(pauseStart)
	if pauseErr != nil {
		unblock()
		t.Fatalf("Pause while submit branch head was blocked returned %v after %s, want success within 2s", pauseErr, elapsed)
	}
	if elapsed >= 2*time.Second {
		unblock()
		t.Fatalf("Pause while submit branch head was blocked took %s, want under 2s", elapsed)
	}
	if pauseResp.State != "paused" {
		unblock()
		t.Fatalf("Pause response state = %q, want paused", pauseResp.State)
	}
	unblock()
	outcome := submitOutsideAwaited(t, results, "submit after branch head release")
	submitOutsideRequirePausedSubmitRejected(t, env, outcome)
}

// TestSubmitPauseDoesNotWaitForBlockedValidation checks Pause completes while Submit waits on linear validation.
func TestSubmitPauseDoesNotWaitForBlockedValidation(t *testing.T) {
	base := submitTestSHA('1')
	branch := "train/main/seg"
	head := submitTestSHA('2')
	env := newSubmitTestService(t, submitTestServiceOptions{})
	env.gh.setBranch("main", base)
	env.gh.setBranch(branch, head)
	submitRegisterTarget(t, env, "main", base)
	entered, unblock := submitOutsideBlockValidation(t, env.ext)

	results := make(chan submitOutsideOutcome, 1)
	go func() {
		resp, err := env.svc.Submit(context.Background(), SubmitRequest{
			Target: "main", Branch: branch, Head: head, Base: base, RequestedBy: "dev",
		})
		results <- submitOutsideOutcome{resp: resp, err: err}
	}()
	submitOutsideWaitSignal(t, entered, "submit blocked linear validation")

	pauseStart := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	pauseResp, pauseErr := env.svc.Pause(ctx, PauseRequest{Target: "main", RequestedBy: "ops", Reason: "maintenance"})
	cancel()
	elapsed := time.Since(pauseStart)
	if pauseErr != nil {
		unblock()
		t.Fatalf("Pause while submit validation was blocked returned %v after %s, want success within 2s", pauseErr, elapsed)
	}
	if elapsed >= 2*time.Second {
		unblock()
		t.Fatalf("Pause while submit validation was blocked took %s, want under 2s", elapsed)
	}
	if pauseResp.State != "paused" {
		unblock()
		t.Fatalf("Pause response state = %q, want paused", pauseResp.State)
	}
	unblock()
	outcome := submitOutsideAwaited(t, results, "submit after validation release")
	submitOutsideRequirePausedSubmitRejected(t, env, outcome)
}

// TestSubmitUrgentCancelDoesNotWaitForValidation checks Cancel completes while an urgent Submit waits on validation.
func TestSubmitUrgentCancelDoesNotWaitForValidation(t *testing.T) {
	base := submitTestSHA('1')
	seg1 := submitTestSHA('2')
	seg2 := submitTestSHA('3')
	env := newSubmitTestService(t, submitTestServiceOptions{})
	env.gh.setBranch("main", base)
	env.gh.setBranch("train/main/1", seg1)
	env.gh.setBranch("train/main/urgent", seg2)
	submitRegisterTarget(t, env, "main", base)
	seed, err := env.svc.Submit(context.Background(), SubmitRequest{
		Target: "main", Branch: "train/main/1", Head: seg1, Base: base, RequestedBy: "dev",
	})
	if err != nil {
		t.Fatalf("seeding first segment: %v", err)
	}
	entered, unblock := submitOutsideBlockBranchHead(t, env.gh, "train/main/urgent", seg2)
	results := make(chan submitOutsideOutcome, 1)
	go func() {
		resp, err := env.svc.Submit(context.Background(), SubmitRequest{
			Target: "main", Branch: "train/main/urgent", Head: seg2,
			Base: seg1, Mode: "urgent", Reason: "hotfix", RequestedBy: "alice",
		})
		results <- submitOutsideOutcome{resp: resp, err: err}
	}()
	submitOutsideWaitSignal(t, entered, "urgent submit blocked branch head read")

	cancelStart := time.Now()
	cancelCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	_, cancelErr := env.svc.Cancel(cancelCtx, CancelRequest{ID: seed.SegmentID, Reason: "replaced", RequestedBy: "ops"})
	cancel()
	cancelElapsed := time.Since(cancelStart)
	if cancelErr != nil {
		unblock()
		t.Fatalf("Cancel while urgent submit validation was blocked returned %v after %s, want success within 2s", cancelErr, cancelElapsed)
	}
	if cancelElapsed >= 2*time.Second {
		unblock()
		t.Fatalf("Cancel while urgent submit validation was blocked took %s, want under 2s", cancelElapsed)
	}
	unblock()
	outcome := submitOutsideAwaited(t, results, "urgent submit after cancel")
	perr := submitCheckProblem(t, outcome.err, http.StatusConflict, "conflict")
	if perr.Title != "base is not an insert point" {
		t.Errorf("urgent submit problem title = %q, want base is not an insert point", perr.Title)
	}
	points := submitExtStrings(t, perr.Extensions, "insert_points")
	if !submitStringsEqual(points, []string{base}) {
		t.Errorf("insert_points = %v, want [%s]", points, base)
	}
	if got := submitExtString(t, perr.Extensions, "next_base"); got != base {
		t.Errorf("next_base = %q, want %q", got, base)
	}
	if count := submitTestCount(t, env.db, "train_segments"); count != 1 {
		t.Errorf("segments = %d, want 1 (only the canceled seed)", count)
	}
}

type submitOutsideTargetMissingEnv struct {
	env      *submitTestEnv
	base     string
	branch   string
	head     string
	oldActor *targetActor
	release  func()
	results  chan submitOutsideOutcome
}

func submitOutsideStartTargetMissingEnv(t *testing.T) *submitOutsideTargetMissingEnv {
	t.Helper()
	base := submitTestSHA('1')
	branch := "train/main/seg"
	head := submitTestSHA('2')
	env := newSubmitTestService(t, submitTestServiceOptions{})
	submitOutsideUseRealTick(t)
	env.gh.setBranch("main", base)
	env.gh.setBranch(branch, head)
	oldActor := submitRegisterTarget(t, env, "main", base)
	entered, release := submitOutsideBlockBranchHead(t, env.gh, branch, head)
	results := make(chan submitOutsideOutcome, 1)
	go func() {
		resp, err := env.svc.Submit(context.Background(), SubmitRequest{
			Target: "main", Branch: branch, Head: head, Base: base, RequestedBy: "dev",
		})
		results <- submitOutsideOutcome{resp: resp, err: err}
	}()
	submitOutsideWaitSignal(t, entered, "submit blocked branch head read")
	return &submitOutsideTargetMissingEnv{
		env: env, base: base, branch: branch, head: head,
		oldActor: oldActor, release: release, results: results,
	}
}

// TestSubmitTargetDeletedDuringValidation checks a target deleted during validation rejects the pending submit.
func TestSubmitTargetDeletedDuringValidation(t *testing.T) {
	env := submitOutsideStartTargetMissingEnv(t)
	env.env.gh.removeBranch("main")
	tickCtx, tickCancel := context.WithTimeout(context.Background(), 2*time.Second)
	tickErr := env.env.svc.TickNow(tickCtx, "main")
	tickCancel()
	if tickErr != nil {
		env.release()
		t.Fatalf("TickNow while submit validation was blocked returned %v, want completion within 2s", tickErr)
	}
	env.release()
	outcome := submitOutsideAwaited(t, env.results, "submit after target branch deletion")
	submitCheckProblem(t, outcome.err, http.StatusNotFound, "not-found")
	if count := submitTestCount(t, env.env.db, "train_segments"); count != 0 {
		t.Errorf("segments = %d, want 0", count)
	}
	if count := submitOutsideEventCount(t, env.env, "main", "segment_accepted"); count != 0 {
		t.Errorf("segment_accepted events = %d, want 0", count)
	}
}

// TestSubmitTargetRestoredDuringValidation checks a target restored during validation accepts the pending submit.
func TestSubmitTargetRestoredDuringValidation(t *testing.T) {
	env := submitOutsideStartTargetMissingEnv(t)
	env.env.gh.removeBranch("main")
	tickCtx, tickCancel := context.WithTimeout(context.Background(), 2*time.Second)
	tickErr := env.env.svc.TickNow(tickCtx, "main")
	tickCancel()
	if tickErr != nil {
		env.release()
		t.Fatalf("TickNow while submit validation was blocked returned %v, want completion within 2s", tickErr)
	}
	env.env.gh.setBranch("main", env.base)
	newActor, perr := env.env.svc.actorFor(context.Background(), "main", targetAutoRegister)
	if perr != nil {
		env.release()
		t.Fatalf("re-registering target main: %v", perr)
	}
	if newActor == env.oldActor {
		env.release()
		t.Fatal("target re-registration reused the retired actor")
	}
	watcher := &submitTestWatcher{}
	if _, ok := newActor.subscribeWatch(context.Background(), watcher); !ok {
		env.release()
		t.Fatal("subscribing watcher to re-registered target actor failed")
	}
	env.release()
	outcome := submitOutsideAwaited(t, env.results, "submit after target restore")
	if outcome.err != nil {
		t.Fatalf("submit after target restore: %v", outcome.err)
	}
	if outcome.resp.State != "accepted" || outcome.resp.SegmentID == 0 {
		t.Errorf("restored submit response = %+v, want accepted with segment id", outcome.resp)
	}
	events := watcher.snapshot()
	accepted := 0
	for _, event := range events {
		if event.Type == "segment_accepted" && event.SegmentID == outcome.resp.SegmentID {
			accepted++
		}
	}
	if accepted != 1 {
		t.Errorf("new watcher segment_accepted events = %d (events %+v), want 1 for segment %d", accepted, events, outcome.resp.SegmentID)
	}
}

// TestSubmitConcurrentDifferentBranchesRecheckNextBase checks queued submits from the same base recheck next_base and only one wins.
func TestSubmitConcurrentDifferentBranchesRecheckNextBase(t *testing.T) {
	base := submitTestSHA('1')
	branchA := submitTestSHA('2')
	branchB := submitTestSHA('3')
	env := newSubmitTestService(t, submitTestServiceOptions{})
	env.gh.setBranch("main", base)
	env.gh.setBranch("train/main/a", branchA)
	env.gh.setBranch("train/main/b", branchB)
	actor := submitRegisterTarget(t, env, "main", base)
	unblock := submitOutsideBlockActor(t, actor)

	results := make(chan submitOutsideOutcome, 2)
	for _, req := range []SubmitRequest{
		{Target: "main", Branch: "train/main/a", Head: branchA, Base: base, RequestedBy: "alice"},
		{Target: "main", Branch: "train/main/b", Head: branchB, Base: base, RequestedBy: "bob"},
	} {
		req := req
		go func() {
			resp, err := env.svc.Submit(context.Background(), req)
			results <- submitOutsideOutcome{resp: resp, err: err}
		}()
	}
	submitOutsideWaitActorPending(t, actor, 3)
	unblock()

	accepted := 0
	conflicts := 0
	var winnerHead string
	var conflictErr error
	for i := 0; i < 2; i++ {
		outcome := submitOutsideAwaited(t, results, "concurrent submit")
		if outcome.err == nil {
			accepted++
			seg, found, err := env.svc.store.segmentByID(env.db, env.svc.repoKey(), outcome.resp.SegmentID)
			if err != nil || !found {
				t.Fatalf("loading winning segment: found=%v err=%v", found, err)
			}
			winnerHead = seg.Head
			continue
		}
		conflicts++
		conflictErr = outcome.err
	}
	if accepted != 1 || conflicts != 1 {
		t.Fatalf("concurrent results = %d accepted, %d conflicts; want 1 and 1", accepted, conflicts)
	}
	perr := submitCheckProblem(t, conflictErr, http.StatusConflict, "conflict")
	if perr.Title != "base is stale" {
		t.Errorf("conflict title = %q, want base is stale", perr.Title)
	}
	if got := submitExtString(t, perr.Extensions, "next_base"); got != winnerHead {
		t.Errorf("conflict next_base = %q, want winner head %q", got, winnerHead)
	}
	if got := submitExtString(t, perr.Extensions, "current_target_head"); got != base {
		t.Errorf("conflict current_target_head = %q, want %q", got, base)
	}
	if count := submitTestCount(t, env.db, "train_segments"); count != 1 {
		t.Errorf("segments = %d, want 1", count)
	}
	if count := submitOutsideEventCount(t, env, "main", "segment_accepted"); count != 1 {
		t.Errorf("segment_accepted events = %d, want 1", count)
	}
}

// TestSubmitCapacityLastSlotConcurrent checks two queued submits racing for the last capacity slot accept exactly one.
func TestSubmitCapacityLastSlotConcurrent(t *testing.T) {
	base := submitTestSHA('1')
	seg0 := submitTestSHA('2')
	branchA := submitTestSHA('3')
	branchB := submitTestSHA('4')
	cfg := submitTestConfig()
	cfg.TrainCapacity = 2
	env := newSubmitTestService(t, submitTestServiceOptions{cfg: cfg})
	env.gh.setBranch("main", base)
	env.gh.setBranch("train/main/0", seg0)
	env.gh.setBranch("train/main/a", branchA)
	env.gh.setBranch("train/main/b", branchB)
	actor := submitRegisterTarget(t, env, "main", base)
	if _, err := env.svc.Submit(context.Background(), SubmitRequest{
		Target: "main", Branch: "train/main/0", Head: seg0, Base: base, RequestedBy: "seed",
	}); err != nil {
		t.Fatalf("seeding first open segment: %v", err)
	}
	unblock := submitOutsideBlockActor(t, actor)
	results := make(chan submitOutsideOutcome, 2)
	for _, req := range []SubmitRequest{
		{Target: "main", Branch: "train/main/a", Head: branchA, Base: seg0, RequestedBy: "alice"},
		{Target: "main", Branch: "train/main/b", Head: branchB, Base: seg0, RequestedBy: "bob"},
	} {
		req := req
		go func() {
			resp, err := env.svc.Submit(context.Background(), req)
			results <- submitOutsideOutcome{resp: resp, err: err}
		}()
	}
	submitOutsideWaitActorPending(t, actor, 3)
	unblock()

	accepted := 0
	conflicts := 0
	var winnerHead string
	var conflictErr error
	for i := 0; i < 2; i++ {
		outcome := submitOutsideAwaited(t, results, "capacity submit")
		if outcome.err == nil {
			accepted++
			seg, found, err := env.svc.store.segmentByID(env.db, env.svc.repoKey(), outcome.resp.SegmentID)
			if err != nil || !found {
				t.Fatalf("loading winning segment: found=%v err=%v", found, err)
			}
			winnerHead = seg.Head
			continue
		}
		conflicts++
		conflictErr = outcome.err
	}
	if accepted != 1 || conflicts != 1 {
		t.Fatalf("capacity results = %d accepted, %d conflicts; want 1 and 1", accepted, conflicts)
	}
	perr := submitCheckProblem(t, conflictErr, http.StatusConflict, "conflict")
	if perr.Title != "base is stale" {
		t.Errorf("capacity loser title = %q, want base is stale", perr.Title)
	}
	if got := submitExtString(t, perr.Extensions, "next_base"); got != winnerHead {
		t.Errorf("capacity loser next_base = %q, want winner head %q", got, winnerHead)
	}
	open, err := env.svc.store.openSegments(env.db, env.svc.repoKey(), "main")
	if err != nil {
		t.Fatalf("listing open segments: %v", err)
	}
	if len(open) != cfg.TrainCapacity {
		t.Errorf("open segments = %d, want capacity %d", len(open), cfg.TrainCapacity)
	}
}

// TestSubmitDuplicateConcurrentReplay checks concurrent duplicate submits share one accepted segment and event.
func TestSubmitDuplicateConcurrentReplay(t *testing.T) {
	base := submitTestSHA('1')
	branch := "train/main/dup"
	head := submitTestSHA('2')
	env := newSubmitTestService(t, submitTestServiceOptions{})
	env.gh.setBranch("main", base)
	env.gh.setBranch(branch, head)
	actor := submitRegisterTarget(t, env, "main", base)
	unblock := submitOutsideBlockActor(t, actor)

	results := make(chan submitOutsideOutcome, 2)
	for i := 0; i < 2; i++ {
		go func() {
			resp, err := env.svc.Submit(context.Background(), SubmitRequest{
				Target: "main", Branch: branch, Head: head, Base: base, RequestedBy: "dev",
			})
			results <- submitOutsideOutcome{resp: resp, err: err}
		}()
	}
	submitOutsideWaitActorPending(t, actor, 3)
	unblock()

	first := submitOutsideAwaited(t, results, "first duplicate submit")
	second := submitOutsideAwaited(t, results, "second duplicate submit")
	if first.err != nil || second.err != nil {
		t.Fatalf("duplicate submits returned errors: first=%v second=%v", first.err, second.err)
	}
	if first.resp.SegmentID == 0 || first.resp.SegmentID != second.resp.SegmentID {
		t.Errorf("duplicate submit segment ids = %d and %d, want equal non-zero", first.resp.SegmentID, second.resp.SegmentID)
	}
	if first.resp.State != "accepted" || second.resp.State != first.resp.State {
		t.Errorf("duplicate submit states = %q and %q, want accepted", first.resp.State, second.resp.State)
	}
	if first.resp.Position != 1 || second.resp.Position != 1 {
		t.Errorf("duplicate submit positions = %d and %d, want 1", first.resp.Position, second.resp.Position)
	}
	if count := submitTestCount(t, env.db, "train_segments"); count != 1 {
		t.Errorf("segments = %d, want 1", count)
	}
	if count := submitOutsideEventCount(t, env, "main", "segment_accepted"); count != 1 {
		t.Errorf("segment_accepted events = %d, want 1", count)
	}
}

// TestSubmitQueuedWriteUsesTransactionTime checks a queued submit stamps acceptance and events at commit time.
func TestSubmitQueuedWriteUsesTransactionTime(t *testing.T) {
	base := submitTestSHA('1')
	branch := "train/main/seg"
	head := submitTestSHA('2')
	env := newSubmitTestService(t, submitTestServiceOptions{})
	env.gh.setBranch("main", base)
	env.gh.setBranch(branch, head)
	actor := submitRegisterTarget(t, env, "main", base)

	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	blockerDone := make(chan error, 1)
	earlierAt := submitTestTime
	advancedAt := submitTestTime.Add(5 * time.Minute)
	go func() {
		blockerDone <- actor.run(context.Background(), func() error {
			close(started)
			<-release
			if _, err := actor.commit(context.Background(), func(_ *gorm.DB, b *eventBatch) error {
				b.Add(EventDraft{
					Type: "target_paused",
					At:   earlierAt,
					Payload: TargetPausedPayload{
						Target: "main", SchemaVersion: storeEventSchemaVersion, Since: earlierAt, Reason: "earlier", RequestedBy: "ops",
					},
				})
				return nil
			}); err != nil {
				return err
			}
			env.clk.Advance(5 * time.Minute)
			return nil
		})
	}()
	submitOutsideWaitSignal(t, started, "blocking actor task")

	results := make(chan submitOutsideOutcome, 1)
	go func() {
		resp, err := env.svc.Submit(context.Background(), SubmitRequest{
			Target: "main", Branch: branch, Head: head, Base: base, RequestedBy: "dev",
		})
		results <- submitOutsideOutcome{resp: resp, err: err}
	}()
	submitOutsideWaitActorPending(t, actor, 2)
	unblock()
	select {
	case err := <-blockerDone:
		if err != nil {
			t.Fatalf("blocking actor task: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("blocking actor task did not finish")
	}
	outcome := submitOutsideAwaited(t, results, "queued submit")
	if outcome.err != nil {
		t.Fatalf("queued submit: %v", outcome.err)
	}
	if !outcome.resp.AcceptedAt.Equal(advancedAt) {
		t.Errorf("accepted_at = %v, want advanced time %v", outcome.resp.AcceptedAt, advancedAt)
	}
	events := submitStoredEvents(t, env.db, env.svc.repoKey(), "main")
	var earlier, accepted *eventRow
	for i := range events {
		switch events[i].Type {
		case "target_paused":
			earlier = &events[i]
		case "segment_accepted":
			accepted = &events[i]
		}
	}
	if earlier == nil || accepted == nil {
		t.Fatalf("stored events = %+v, want target_paused and segment_accepted", events)
	}
	if !accepted.At.Equal(advancedAt) {
		t.Errorf("segment_accepted at = %v, want %v", accepted.At, advancedAt)
	}
	if accepted.At.Before(earlier.At) {
		t.Errorf("segment_accepted at %v is earlier than preceding event at %v", accepted.At, earlier.At)
	}
}

// TestSubmitReplayDoesNotEnterActor checks an idempotent replay returns immediately while the actor is blocked.
func TestSubmitReplayDoesNotEnterActor(t *testing.T) {
	base := submitTestSHA('1')
	branch := "train/main/replay"
	head := submitTestSHA('2')
	env := newSubmitTestService(t, submitTestServiceOptions{})
	env.gh.setBranch("main", base)
	env.gh.setBranch(branch, head)
	actor := submitRegisterTarget(t, env, "main", base)
	first, err := env.svc.Submit(context.Background(), SubmitRequest{
		Target: "main", Branch: branch, Head: head, Base: base, RequestedBy: "dev",
	})
	if err != nil {
		t.Fatalf("initial submit: %v", err)
	}
	unblock := submitOutsideBlockActor(t, actor)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	replay, err := env.svc.Submit(ctx, SubmitRequest{
		Target: "main", Branch: branch, Head: head, Base: base, RequestedBy: "dev",
	})
	unblock()
	if err != nil {
		t.Fatalf("replay while actor is blocked returned %v, want immediate replay", err)
	}
	if replay.SegmentID != first.SegmentID || replay.Position != first.Position || replay.Cursor != first.Cursor {
		t.Errorf("replay response = %+v, want matching original %+v", replay, first)
	}
	if count := submitTestCount(t, env.db, "train_segments"); count != 1 {
		t.Errorf("segments = %d, want 1", count)
	}
}

// TestSubmitStateChangedBeforeWriteTransaction checks queued submits recheck target, base and insert point inside the write transaction.
func TestSubmitStateChangedBeforeWriteTransaction(t *testing.T) {
	t.Run("next_base changed", func(t *testing.T) {
		base := submitTestSHA('1')
		branchA := submitTestSHA('2')
		branchB := submitTestSHA('3')
		env := newSubmitTestService(t, submitTestServiceOptions{})
		env.gh.setBranch("main", base)
		env.gh.setBranch("train/main/a", branchA)
		env.gh.setBranch("train/main/b", branchB)
		actor := submitRegisterTarget(t, env, "main", base)
		unblock := submitOutsideBlockActor(t, actor)
		results := make(chan submitOutsideOutcome, 1)
		go func() {
			resp, err := env.svc.Submit(context.Background(), SubmitRequest{
				Target: "main", Branch: "train/main/a", Head: branchA, Base: base, RequestedBy: "alice",
			})
			results <- submitOutsideOutcome{resp: resp, err: err}
		}()
		submitOutsideWaitActorPending(t, actor, 2)
		competitor := segmentRow{
			Repo: env.svc.repoKey(), Target: "main", Branch: "train/main/b", Kind: "segment",
			Base: base, Head: branchB, RequestedBy: "bob", State: "accepted", AcceptedAt: submitTestTime,
		}
		if err := env.svc.store.insertSegment(env.db, &competitor); err != nil {
			unblock()
			t.Fatalf("inserting competing segment: %v", err)
		}
		unblock()
		outcome := submitOutsideAwaited(t, results, "submit after next_base change")
		perr := submitCheckProblem(t, outcome.err, http.StatusConflict, "conflict")
		if perr.Title != "base is stale" {
			t.Errorf("problem title = %q, want base is stale", perr.Title)
		}
		if got := submitExtString(t, perr.Extensions, "next_base"); got != branchB {
			t.Errorf("next_base = %q, want %q", got, branchB)
		}
		if got := submitExtString(t, perr.Extensions, "current_target_head"); got != base {
			t.Errorf("current_target_head = %q, want %q", got, base)
		}
		if count := submitTestCount(t, env.db, "train_segments"); count != 1 {
			t.Errorf("segments = %d, want 1", count)
		}
	})

	t.Run("urgent insert point gone", func(t *testing.T) {
		base := submitTestSHA('1')
		seg1 := submitTestSHA('2')
		seg2 := submitTestSHA('3')
		env := newSubmitTestService(t, submitTestServiceOptions{})
		env.gh.setBranch("main", base)
		env.gh.setBranch("train/main/1", seg1)
		env.gh.setBranch("train/main/urgent", seg2)
		actor := submitRegisterTarget(t, env, "main", base)
		seed, err := env.svc.Submit(context.Background(), SubmitRequest{
			Target: "main", Branch: "train/main/1", Head: seg1, Base: base, RequestedBy: "dev",
		})
		if err != nil {
			t.Fatalf("seeding first segment: %v", err)
		}
		unblock := submitOutsideBlockActor(t, actor)
		results := make(chan submitOutsideOutcome, 1)
		go func() {
			resp, submitErr := env.svc.Submit(context.Background(), SubmitRequest{
				Target: "main", Branch: "train/main/urgent", Head: seg2,
				Base: seg1, Mode: "urgent", Reason: "hotfix", RequestedBy: "alice",
			})
			results <- submitOutsideOutcome{resp: resp, err: submitErr}
		}()
		submitOutsideWaitActorPending(t, actor, 2)
		ended := submitTestTime
		seg, found, err := env.svc.store.segmentByID(env.db, env.svc.repoKey(), seed.SegmentID)
		if err != nil || !found {
			unblock()
			t.Fatalf("loading seeded segment: found=%v err=%v", found, err)
		}
		seg.Ended = &ended
		seg.State = "voided"
		if err := env.svc.store.updateSegment(env.db, seg); err != nil {
			unblock()
			t.Fatalf("ending insertion point segment: %v", err)
		}
		unblock()
		outcome := submitOutsideAwaited(t, results, "urgent submit after insertion point ended")
		perr := submitCheckProblem(t, outcome.err, http.StatusConflict, "conflict")
		if perr.Title != "base is not an insert point" {
			t.Errorf("problem title = %q, want base is not an insert point", perr.Title)
		}
		points := submitExtStrings(t, perr.Extensions, "insert_points")
		if !submitStringsEqual(points, []string{base}) {
			t.Errorf("insert_points = %v, want [%s]", points, base)
		}
	})

	t.Run("target paused", func(t *testing.T) {
		base := submitTestSHA('1')
		branch := "train/main/paused"
		head := submitTestSHA('2')
		env := newSubmitTestService(t, submitTestServiceOptions{})
		env.gh.setBranch("main", base)
		env.gh.setBranch(branch, head)
		actor := submitRegisterTarget(t, env, "main", base)
		unblock := submitOutsideBlockActor(t, actor)
		results := make(chan submitOutsideOutcome, 1)
		go func() {
			resp, err := env.svc.Submit(context.Background(), SubmitRequest{
				Target: "main", Branch: branch, Head: head, Base: base, RequestedBy: "dev",
			})
			results <- submitOutsideOutcome{resp: resp, err: err}
		}()
		submitOutsideWaitActorPending(t, actor, 2)
		if err := env.svc.store.updateTargetColumns(env.db, env.svc.repoKey(), "main", map[string]any{"paused": true, "paused_reason": "maintenance"}); err != nil {
			unblock()
			t.Fatalf("pausing target in database: %v", err)
		}
		unblock()
		outcome := submitOutsideAwaited(t, results, "submit after target paused")
		perr := submitCheckProblem(t, outcome.err, http.StatusConflict, "invalid-state")
		if perr.Title != "target is paused" {
			t.Errorf("problem title = %q, want target is paused", perr.Title)
		}
		row, found, err := env.svc.store.targetByKey(env.db, env.svc.repoKey(), "main")
		if err != nil || !found {
			t.Fatalf("loading target after rejection: found=%v err=%v", found, err)
		}
		if !row.Paused {
			t.Error("target paused flag was cleared by rejected submit")
		}
		if count := submitTestCount(t, env.db, "train_segments"); count != 0 {
			t.Errorf("segments = %d, want 0", count)
		}
	})

	t.Run("target broke", func(t *testing.T) {
		base := submitTestSHA('1')
		branch := "train/main/broken"
		head := submitTestSHA('2')
		env := newSubmitTestService(t, submitTestServiceOptions{})
		env.gh.setBranch("main", base)
		env.gh.setBranch(branch, head)
		actor := submitRegisterTarget(t, env, "main", base)
		unblock := submitOutsideBlockActor(t, actor)
		results := make(chan submitOutsideOutcome, 1)
		go func() {
			resp, err := env.svc.Submit(context.Background(), SubmitRequest{
				Target: "main", Branch: branch, Head: head, Base: base, RequestedBy: "dev",
			})
			results <- submitOutsideOutcome{resp: resp, err: err}
		}()
		submitOutsideWaitActorPending(t, actor, 2)
		if err := env.svc.store.updateTargetColumns(env.db, env.svc.repoKey(), "main", map[string]any{
			"broken_at": submitTestTime, "broken_head": base,
		}); err != nil {
			unblock()
			t.Fatalf("marking target broken in database: %v", err)
		}
		unblock()
		outcome := submitOutsideAwaited(t, results, "submit after target broke")
		perr := submitCheckProblem(t, outcome.err, http.StatusConflict, "invalid-state")
		if perr.Title != "target is broken" {
			t.Errorf("problem title = %q, want target is broken", perr.Title)
		}
		row, found, err := env.svc.store.targetByKey(env.db, env.svc.repoKey(), "main")
		if err != nil || !found {
			t.Fatalf("loading target after rejection: found=%v err=%v", found, err)
		}
		if !submitTargetBroken(row) {
			t.Error("target breakage fields were cleared by rejected submit")
		}
		if count := submitTestCount(t, env.db, "train_segments"); count != 0 {
			t.Errorf("segments = %d, want 0", count)
		}
	})
}

// TestSubmitBranchPushedAgainDuringValidation checks a head pushed during validation does not reject submit and the next tick voids the segment.
func TestSubmitBranchPushedAgainDuringValidation(t *testing.T) {
	base := submitTestSHA('1')
	branch := "train/main/seg"
	head := submitTestSHA('2')
	env := newSubmitTestService(t, submitTestServiceOptions{})
	submitOutsideUseRealTick(t)
	env.gh.setBranch("main", base)
	env.gh.setBranch(branch, head)
	submitRegisterTarget(t, env, "main", base)
	entered, unblock := submitOutsideBlockValidation(t, env.ext)
	results := make(chan submitOutsideOutcome, 1)
	go func() {
		resp, err := env.svc.Submit(context.Background(), SubmitRequest{
			Target: "main", Branch: branch, Head: head, Base: base, RequestedBy: "dev",
		})
		results <- submitOutsideOutcome{resp: resp, err: err}
	}()
	submitOutsideWaitSignal(t, entered, "submit blocked linear validation")
	pushedHead := submitTestSHA('f')
	env.gh.setBranch(branch, pushedHead)
	unblock()
	outcome := submitOutsideAwaited(t, results, "submit after branch push")
	if outcome.err != nil {
		t.Fatalf("submit after branch push during validation: %v", outcome.err)
	}
	if outcome.resp.State != "accepted" {
		t.Errorf("submit response state = %q, want accepted", outcome.resp.State)
	}
	if err := env.svc.TickNow(context.Background(), "main"); err != nil {
		t.Fatalf("tick after branch push: %v", err)
	}
	open, err := env.svc.store.openSegments(env.db, env.svc.repoKey(), "main")
	if err != nil {
		t.Fatalf("listing open segments after tick: %v", err)
	}
	if len(open) != 0 {
		t.Errorf("open segments after branch_changed tick = %+v, want none", open)
	}
	if count := submitOutsideEventCount(t, env, "main", "segment_voided"); count == 0 {
		t.Error("no segment_voided event after branch_changed tick")
	}
}

// TestSubmitRetriesOnceWhenActorStops checks a submit queued to a retiring actor retries on its successor once.
func TestSubmitRetriesOnceWhenActorStops(t *testing.T) {
	base := submitTestSHA('1')
	branch := "train/main/stopped"
	head := submitTestSHA('2')
	env := newSubmitTestService(t, submitTestServiceOptions{})
	env.gh.setBranch("main", base)
	env.gh.setBranch(branch, head)
	oldActor := submitRegisterTarget(t, env, "main", base)
	oldWatcher := &submitTestWatcher{}
	if _, ok := oldActor.subscribeWatch(context.Background(), oldWatcher); !ok {
		t.Fatal("subscribing watcher to old actor failed")
	}
	unblock := submitOutsideBlockActor(t, oldActor)
	results := make(chan submitOutsideOutcome, 1)
	go func() {
		resp, err := env.svc.Submit(context.Background(), SubmitRequest{
			Target: "main", Branch: branch, Head: head, Base: base, RequestedBy: "dev",
		})
		results <- submitOutsideOutcome{resp: resp, err: err}
	}()
	submitOutsideWaitActorPending(t, oldActor, 2)
	env.svc.retireActor(oldActor)
	submitOutsideWaitActorStopping(t, oldActor)
	unblock()
	outcome := submitOutsideAwaited(t, results, "submit retried on successor actor")
	if outcome.err != nil {
		t.Fatalf("submit after actor retired: %v", outcome.err)
	}
	if outcome.resp.State != "accepted" {
		t.Errorf("response state = %q, want accepted", outcome.resp.State)
	}
	if count := submitTestCount(t, env.db, "train_segments"); count != 1 {
		t.Errorf("segments = %d, want 1", count)
	}
	if count := submitOutsideEventCount(t, env, "main", "segment_accepted"); count != 1 {
		t.Errorf("segment_accepted events = %d, want 1", count)
	}
	for _, event := range oldWatcher.snapshot() {
		if event.Type == "segment_accepted" {
			t.Errorf("retired actor watcher received segment_accepted: %+v", event)
		}
	}
	current, ok := env.svc.actorByTarget("main")
	if !ok || current == oldActor {
		t.Errorf("actor after retry = %v (present=%v), want a new actor distinct from retired %p", current, ok, oldActor)
	}
}

// TestSubmitRetrySeesInvalidTarget checks the retry after actor retirement rejects an invalidated target.
func TestSubmitRetrySeesInvalidTarget(t *testing.T) {
	base := submitTestSHA('1')
	branch := "train/main/invalid"
	head := submitTestSHA('2')
	env := newSubmitTestService(t, submitTestServiceOptions{})
	env.gh.setBranch("main", base)
	env.gh.setBranch(branch, head)
	oldActor := submitRegisterTarget(t, env, "main", base)
	unblock := submitOutsideBlockActor(t, oldActor)
	results := make(chan submitOutsideOutcome, 1)
	go func() {
		resp, err := env.svc.Submit(context.Background(), SubmitRequest{
			Target: "main", Branch: branch, Head: head, Base: base, RequestedBy: "dev",
		})
		results <- submitOutsideOutcome{resp: resp, err: err}
	}()
	submitOutsideWaitActorPending(t, oldActor, 2)
	if err := env.svc.store.updateTargetColumns(env.db, env.svc.repoKey(), "main", map[string]any{"invalid_at": submitTestTime}); err != nil {
		unblock()
		t.Fatalf("invalidating target: %v", err)
	}
	env.svc.retireActor(oldActor)
	submitOutsideWaitActorStopping(t, oldActor)
	unblock()
	outcome := submitOutsideAwaited(t, results, "submit after actor retired and target invalidated")
	submitCheckProblem(t, outcome.err, http.StatusNotFound, "not-found")
	if count := submitTestCount(t, env.db, "train_segments"); count != 0 {
		t.Errorf("segments = %d, want 0", count)
	}
}
