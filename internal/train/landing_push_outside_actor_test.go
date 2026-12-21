package train

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/external"
	github "github.com/wangzw/devflow/internal/external/github/rest"
	"github.com/wangzw/devflow/internal/problem"
)

const landingPushOperationLimit = 2 * time.Second

func installLandingPushPipeline(env *tickTestEnv) *landingTestGitHub {
	gh := newLandingTestGitHub(env.gh)
	env.svc.githubClient = gh
	act := &landingTestActionRuntime{svc: env.svc}
	env.svc.act = act
	env.svc.tickExtension = newPipelineDeps(env.svc, nil, act)
	return gh
}

func newLandingPushEnv(t *testing.T) (*tickTestEnv, *landingTestGitHub) {
	t.Helper()
	env := newTickTestEnv(t)
	return env, installLandingPushPipeline(env)
}

func landingPushBlock(t *testing.T, gh *landingTestGitHub, enter func(), result func(context.Context) error) (func(), <-chan struct{}) {
	t.Helper()
	enteredCh := make(chan struct{})
	releaseCh := make(chan struct{})
	var enterOnce, releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseCh) }) }
	t.Cleanup(release)
	gh.setUpdateFn(func(ctx context.Context, branch, sha string) error {
		if enter != nil {
			enter()
		}
		enterOnce.Do(func() { close(enteredCh) })
		select {
		case <-releaseCh:
			if result != nil {
				return result(ctx)
			}
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	return release, enteredCh
}

func landingPushWaitSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(tickTestTimeout):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func landingPushStartTick(t *testing.T, svc *Service, target string) <-chan error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- svc.TickNow(context.Background(), target) }()
	return done
}

func landingPushWaitTick(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(tickTestTimeout):
		t.Fatal("timed out waiting for TickNow")
		return nil
	}
}

func landingPushRunWithin(t *testing.T, limit time.Duration, release func(), name string, fn func() error) time.Duration {
	t.Helper()
	started := time.Now()
	done := make(chan error, 1)
	go func() { done <- fn() }()
	select {
	case err := <-done:
		elapsed := time.Since(started)
		if elapsed > limit {
			t.Fatalf("%s returned after %s, want within %s (err=%v)", name, elapsed, limit, err)
		}
		return elapsed
	case <-time.After(limit):
		release()
		select {
		case err := <-done:
			t.Fatalf("%s did not return within %s (returned after %s, err=%v)", name, limit, time.Since(started), err)
		case <-time.After(tickTestTimeout):
			t.Fatalf("%s did not return even after releasing the push", name)
		}
	}
	return 0
}

func landingPushRequireProblem(t *testing.T, err error, wantStatus int, wantCode string) speedhttp.Problem {
	t.Helper()
	if err == nil {
		t.Fatalf("expected %d %s, got nil error", wantStatus, wantCode)
	}
	var carrier interface {
		Problem() speedhttp.Problem
	}
	if !errors.As(err, &carrier) {
		t.Fatalf("error = %v (%T), want problem error with code %s", err, err, wantCode)
	}
	doc := carrier.Problem()
	code := doc.Type
	if i := strings.LastIndex(code, ":"); i >= 0 {
		code = code[i+1:]
	}
	if doc.Status != wantStatus || code != wantCode {
		t.Fatalf("problem status=%d type=%q code=%q, want %d %s", doc.Status, doc.Type, code, wantStatus, wantCode)
	}
	return doc
}

func landingPushRequireUnknownLanding(t *testing.T, err error, segmentID int64) {
	t.Helper()
	doc := landingPushRequireProblem(t, err, http.StatusConflict, "invalid-state")
	if got := submitExtInt64(t, problem.ExtensionsOf(doc), "landing_segment_id"); got != segmentID {
		t.Errorf("landing_segment_id = %d, want %d", got, segmentID)
	}
}

func landingPushRequireEventCounts(t *testing.T, env *tickTestEnv, target string, landed, voided, external int) {
	t.Helper()
	events := env.events(target)
	counts := map[string]int{}
	for _, event := range events {
		counts[event.Type]++
	}
	if counts["segment_landed"] != landed || counts["segment_voided"] != voided || counts["target_changed_externally"] != external {
		t.Errorf("event counts = %v, want landed=%d voided=%d external=%d; events = %+v", counts, landed, voided, external, events)
	}
}

func landingPushLandActions(t *testing.T, env *tickTestEnv, target string) []actionRow {
	t.Helper()
	return landingActionsByKind(env.actions(target), actionKindLand)
}

func landingPushPendingLandActions(t *testing.T, env *tickTestEnv, target string) []actionRow {
	t.Helper()
	var out []actionRow
	for _, row := range landingPushLandActions(t, env, target) {
		if row.Status == string(actionPending) {
			out = append(out, row)
		}
	}
	return out
}

func landingPushBlockActorTask(t *testing.T, actor *targetActor) func() {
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
	select {
	case <-started:
	case <-time.After(tickTestTimeout):
		t.Fatal("blocking actor task did not start")
	}
	return unblock
}

type landingPushSubmitOutcome struct {
	resp SubmitResponse
	err  error
}

func landingPushAwaitSubmit(t *testing.T, ch <-chan landingPushSubmitOutcome, what string) landingPushSubmitOutcome {
	t.Helper()
	select {
	case outcome := <-ch:
		return outcome
	case <-time.After(tickTestTimeout):
		t.Fatalf("%s did not finish within %s", what, tickTestTimeout)
		return landingPushSubmitOutcome{}
	}
}

// TestLandingCancelDuringBlockedPush checks cancelling the landing segment
// during a blocked push returns a landing-unknown conflict and the segment
// still lands.
func TestLandingCancelDuringBlockedPush(t *testing.T) {
	env, gh := newLandingPushEnv(t)
	env.gh.setBranch("main", "base-0")
	env.seedTarget("main", "base-0", "head-1", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
	seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
	env.gh.setBranch(seg.Branch, seg.Head)
	release, entered := landingPushBlock(t, gh, func() { env.gh.setBranch("main", seg.Head) }, nil)
	tickDone := landingPushStartTick(t, env.svc, "main")
	landingPushWaitSignal(t, entered, "UpdateRef")

	var cancelErr error
	landingPushRunWithin(t, landingPushOperationLimit, release, "Cancel", func() error {
		_, cancelErr = env.svc.Cancel(context.Background(), CancelRequest{ID: seg.ID, Reason: "stop", RequestedBy: "ops"})
		return cancelErr
	})
	landingPushRequireUnknownLanding(t, cancelErr, seg.ID)
	if got := env.loadSegment(seg.ID); got.State != "passed" || got.Ended != nil {
		t.Fatalf("segment after refused cancel = state %q ended %v, want passed", got.State, got.Ended)
	}
	release()
	if err := landingPushWaitTick(t, tickDone); err != nil {
		t.Fatalf("TickNow: %v", err)
	}
	if got := env.loadSegment(seg.ID); got.State != "landed" || got.Ended == nil {
		t.Errorf("segment after release = state %q ended %v, want landed", got.State, got.Ended)
	}
	landingPushRequireEventCounts(t, env, "main", 1, 0, 0)
}

// TestLandingCancelLaterSegmentDuringBlockedPush checks cancelling a later
// segment during a blocked push succeeds without waiting and leaves the
// landing segment to land.
func TestLandingCancelLaterSegmentDuringBlockedPush(t *testing.T) {
	env, gh := newLandingPushEnv(t)
	env.gh.setBranch("main", "base-0")
	env.seedTarget("main", "base-0", "head-2", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
	seg1 := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
	seg2 := env.seedSegment("main", "train/main/2", "head-1", "head-2", "passed", nil)
	env.gh.setBranch(seg1.Branch, seg1.Head)
	env.gh.setBranch(seg2.Branch, seg2.Head)
	release, entered := landingPushBlock(t, gh, func() { env.gh.setBranch("main", seg1.Head) }, nil)
	tickDone := landingPushStartTick(t, env.svc, "main")
	landingPushWaitSignal(t, entered, "UpdateRef")

	var resp CancelResponse
	var cancelErr error
	landingPushRunWithin(t, landingPushOperationLimit, release, "Cancel later segment", func() error {
		resp, cancelErr = env.svc.Cancel(context.Background(), CancelRequest{ID: seg2.ID, Reason: "drop later", RequestedBy: "ops"})
		return cancelErr
	})
	if cancelErr != nil {
		t.Fatalf("Cancel later segment: %v", cancelErr)
	}
	if len(resp.VoidedSegments) != 1 || resp.VoidedSegments[0] != seg2.ID {
		t.Errorf("voided_segments = %v, want [%d]", resp.VoidedSegments, seg2.ID)
	}
	if resp.NextBase != seg1.Head {
		t.Errorf("next_base = %q, want %q", resp.NextBase, seg1.Head)
	}
	release()
	if err := landingPushWaitTick(t, tickDone); err != nil {
		t.Fatalf("TickNow: %v", err)
	}
	if got := env.loadSegment(seg1.ID); got.State != "landed" || got.Ended == nil {
		t.Errorf("first segment = state %q ended %v, want landed", got.State, got.Ended)
	}
	if got := env.loadSegment(seg2.ID); got.State != "voided" || got.Ended == nil {
		t.Errorf("second segment = state %q ended %v, want voided", got.State, got.Ended)
	}
	if target := env.loadTarget("main"); target.NextBase != seg1.Head {
		t.Errorf("next_base after release = %q, want %q", target.NextBase, seg1.Head)
	}
}

// TestLandingPauseDuringBlockedPush checks pausing during a blocked push
// returns landing_segment_id and the segment still lands.
func TestLandingPauseDuringBlockedPush(t *testing.T) {
	env, gh := newLandingPushEnv(t)
	env.gh.setBranch("main", "base-0")
	env.seedTarget("main", "base-0", "head-1", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
	seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
	env.gh.setBranch(seg.Branch, seg.Head)
	release, entered := landingPushBlock(t, gh, func() { env.gh.setBranch("main", seg.Head) }, nil)
	tickDone := landingPushStartTick(t, env.svc, "main")
	landingPushWaitSignal(t, entered, "UpdateRef")

	var resp PauseResponse
	var pauseErr error
	landingPushRunWithin(t, landingPushOperationLimit, release, "Pause", func() error {
		resp, pauseErr = env.svc.Pause(context.Background(), PauseRequest{Target: "main", Reason: "maintenance", RequestedBy: "ops"})
		return pauseErr
	})
	if pauseErr != nil {
		t.Fatalf("Pause: %v", pauseErr)
	}
	if resp.State != "paused" || resp.LandingSegmentID != seg.ID {
		t.Errorf("Pause response = %+v, want paused with landing_segment_id %d", resp, seg.ID)
	}
	release()
	if err := landingPushWaitTick(t, tickDone); err != nil {
		t.Fatalf("TickNow: %v", err)
	}
	if got := env.loadSegment(seg.ID); got.State != "landed" || got.Ended == nil {
		t.Errorf("segment after release = state %q ended %v, want landed", got.State, got.Ended)
	}
	if target := env.loadTarget("main"); !target.Paused {
		t.Error("target is not paused after landing completed")
	}
	events := env.events("main")
	if len(events) != 2 || events[0].Type != "target_paused" || events[1].Type != "segment_landed" {
		t.Errorf("events = %+v, want target_paused then segment_landed", events)
	}
}

// TestLandingActionsDuringBlockedPush checks pause, resume, accept, retry and
// submit all return within 2s during a blocked push.
func TestLandingActionsDuringBlockedPush(t *testing.T) {
	env, gh := newLandingPushEnv(t)
	env.svc.external = &submitTestExternal{}
	base := strings.Repeat("0", 40)
	seg1Head := strings.Repeat("1", 40)
	seg2Head := strings.Repeat("2", 40)
	seg3Head := strings.Repeat("3", 40)
	seg4Head := strings.Repeat("4", 40)
	env.gh.setBranch("main", base)
	env.gh.setBranch("train/main/4", seg4Head)
	env.seedTarget("main", base, seg3Head, base, tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
	seg1 := env.seedSegment("main", "train/main/1", base, seg1Head, "passed", nil)
	seg2 := env.seedSegment("main", "train/main/2", seg1Head, seg2Head, "failed", nil)
	seg3 := env.seedSegment("main", "train/main/3", seg2Head, seg3Head, "failed", nil)
	env.gh.setBranch(seg1.Branch, seg1Head)
	env.gh.setBranch(seg2.Branch, seg2Head)
	env.gh.setBranch(seg3.Branch, seg3Head)
	failedRun := env.seedRun(seg3.ID, 701)
	runID := failedRun.ID
	if err := env.svc.store.insertFailure(env.db, env.repo, seg3.ID, failureRow{
		RunID:      &runID,
		Source:     "check_run",
		CheckName:  "unit",
		AppID:      1,
		Test:       "TestAction",
		Job:        "unit",
		Conclusion: "failure",
		LogURL:     "https://example.test/jobs/1",
		Evidence:   `{"check":"unit","source":"check_run"}`,
	}, `[]`, 0); err != nil {
		t.Fatalf("seeding failure for segment %d: %v", seg3.ID, err)
	}

	release, entered := landingPushBlock(t, gh, func() { env.gh.setBranch("main", seg1.Head) }, nil)
	tickDone := landingPushStartTick(t, env.svc, "main")
	landingPushWaitSignal(t, entered, "UpdateRef")

	var pauseResp PauseResponse
	var pauseErr error
	landingPushRunWithin(t, landingPushOperationLimit, release, "Pause", func() error {
		pauseResp, pauseErr = env.svc.Pause(context.Background(), PauseRequest{Target: "main", Reason: "maintenance", RequestedBy: "ops"})
		return pauseErr
	})
	if pauseErr != nil || pauseResp.State != "paused" {
		t.Fatalf("Pause response = %+v err=%v, want paused", pauseResp, pauseErr)
	}

	var resumeResp ResumeResponse
	var resumeErr error
	landingPushRunWithin(t, landingPushOperationLimit, release, "Resume", func() error {
		resumeResp, resumeErr = env.svc.Resume(context.Background(), ResumeRequest{Target: "main", RequestedBy: "ops"})
		return resumeErr
	})
	if resumeErr != nil || resumeResp.State != "running" {
		t.Fatalf("Resume response = %+v err=%v, want running", resumeResp, resumeErr)
	}

	var acceptResp AcceptResponse
	var acceptErr error
	landingPushRunWithin(t, landingPushOperationLimit, release, "Accept", func() error {
		acceptResp, acceptErr = env.svc.Accept(context.Background(), AcceptRequest{ID: seg2.ID, Reason: "known failure", RequestedBy: "ops"})
		return acceptErr
	})
	if acceptErr != nil || acceptResp.State != "passed" {
		t.Fatalf("Accept response = %+v err=%v, want passed", acceptResp, acceptErr)
	}

	var retryResp RetryResponse
	var retryErr error
	landingPushRunWithin(t, landingPushOperationLimit, release, "Retry", func() error {
		retryResp, retryErr = env.svc.Retry(context.Background(), RetryRequest{ID: seg3.ID, RequestedBy: "ops"})
		return retryErr
	})
	if retryErr != nil || retryResp.State != "checking" {
		t.Fatalf("Retry response = %+v err=%v, want checking", retryResp, retryErr)
	}

	var submitResp SubmitResponse
	var submitErr error
	landingPushRunWithin(t, landingPushOperationLimit, release, "Submit", func() error {
		submitResp, submitErr = env.svc.Submit(context.Background(), SubmitRequest{
			Target: "main", Branch: "train/main/4", Head: seg4Head, Base: seg3Head,
			Tag: "last", RequestedBy: "ops",
		})
		return submitErr
	})
	if submitErr != nil {
		t.Fatalf("Submit: %v", submitErr)
	}
	if submitResp.SegmentID <= 0 || submitResp.State != "accepted" {
		t.Fatalf("Submit response = %+v, want accepted", submitResp)
	}

	if target := env.loadTarget("main"); target.Paused {
		t.Fatal("target is still paused before release")
	}
	if got := env.loadSegment(seg2.ID); got.State != "passed" {
		t.Fatalf("second segment state = %q, want passed", got.State)
	}
	if got := env.loadSegment(seg3.ID); got.State != "checking" {
		t.Fatalf("third segment state = %q, want checking", got.State)
	}
	release()
	if err := landingPushWaitTick(t, tickDone); err != nil {
		t.Fatalf("TickNow: %v", err)
	}

	if got := env.loadSegment(seg1.ID); got.State != "landed" || got.Ended == nil {
		t.Errorf("first segment = state %q ended %v, want landed", got.State, got.Ended)
	}
	for _, id := range []int64{seg2.ID, seg3.ID, submitResp.SegmentID} {
		got := env.loadSegment(id)
		if got.State == "voided" || got.Ended != nil {
			t.Errorf("segment %d = state %q ended %v, want open", id, got.State, got.Ended)
		}
	}
	target := env.loadTarget("main")
	if target.Paused {
		t.Error("target is paused after release")
	}
	if target.NextBase != seg4Head {
		t.Errorf("next_base = %q, want %q", target.NextBase, seg4Head)
	}
	if attempts := gh.updateAttempts(); len(attempts) != 1 || attempts[0].SHA != seg1Head {
		t.Errorf("UpdateRef attempts = %+v, want one %s", attempts, seg1Head)
	}
	for _, event := range env.events("main") {
		if event.Type == "segment_voided" || event.Type == "target_changed_externally" {
			t.Errorf("unexpected event after actions: %+v", event)
		}
	}
}

type landingPushUrgentEnv struct {
	env          *tickTestEnv
	gh           *landingTestGitHub
	actor        *targetActor
	seg          segmentRow
	base         string
	segHead      string
	urgentHead   string
	urgentBranch string
	entered      chan struct{}
	release      chan struct{}
	releaseOnce  sync.Once
}

func newLandingPushUrgentEnv(t *testing.T) *landingPushUrgentEnv {
	t.Helper()
	env, gh := newLandingPushEnv(t)
	env.svc.external = &submitTestExternal{}
	base := strings.Repeat("0", 40)
	segHead := strings.Repeat("1", 40)
	urgentHead := strings.Repeat("2", 40)
	urgentBranch := "train/main/urgent"
	env.gh.setBranch("main", base)
	env.gh.setBranch(urgentBranch, urgentHead)
	env.seedTarget("main", base, segHead, base, tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
	seg := env.seedSegment("main", "train/main/seg", base, segHead, "passed", nil)
	env.gh.setBranch(seg.Branch, seg.Head)
	actor := env.ensureActor("main")
	u := &landingPushUrgentEnv{
		env:          env,
		gh:           gh,
		actor:        actor,
		seg:          seg,
		base:         base,
		segHead:      segHead,
		urgentHead:   urgentHead,
		urgentBranch: urgentBranch,
		entered:      make(chan struct{}),
		release:      make(chan struct{}),
	}
	var enterOnce sync.Once
	gh.setUpdateFn(func(ctx context.Context, branch, sha string) error {
		env.gh.setBranch("main", segHead)
		enterOnce.Do(func() { close(u.entered) })
		select {
		case <-u.release:
			return &github.Error{Kind: github.GitHub, Status: 502, Message: "bad gateway", MayHaveSucceeded: true}
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	t.Cleanup(u.releasePush)
	return u
}

func (u *landingPushUrgentEnv) releasePush() {
	if u == nil {
		return
	}
	u.releaseOnce.Do(func() { close(u.release) })
}

func (u *landingPushUrgentEnv) startBlockedPush(t *testing.T) <-chan error {
	t.Helper()
	tickDone := landingPushStartTick(t, u.env.svc, "main")
	landingPushWaitSignal(t, u.entered, "UpdateRef")
	return tickDone
}

// TestLandingUrgentSubmitDuringBlockedPush checks an urgent insert that would
// void the landing segment returns 409 within 2s, one after its head is
// accepted, and one queued before a pending intent appears.
func TestLandingUrgentSubmitDuringBlockedPush(t *testing.T) {
	t.Run("insertion at target head returns 409", func(t *testing.T) {
		u := newLandingPushUrgentEnv(t)
		tickDone := u.startBlockedPush(t)
		var submitErr error
		landingPushRunWithin(t, landingPushOperationLimit, u.releasePush, "urgent Submit", func() error {
			_, submitErr = u.env.svc.Submit(context.Background(), SubmitRequest{
				Target: "main", Branch: u.urgentBranch, Head: u.urgentHead, Base: u.base,
				RequestedBy: "tester", Mode: "urgent", Reason: "hotfix",
			})
			return submitErr
		})
		landingPushRequireUnknownLanding(t, submitErr, u.seg.ID)
		if got := u.env.loadSegment(u.seg.ID); got.State != "passed" || got.Ended != nil {
			t.Fatalf("landing segment after refusal = state %q ended %v, want passed", got.State, got.Ended)
		}
		u.releasePush()
		if err := landingPushWaitTick(t, tickDone); err != nil {
			t.Fatalf("TickNow: %v", err)
		}
		if open := u.env.openSegmentIDs("main"); len(open) != 1 || open[0] != u.seg.ID {
			t.Errorf("open segments = %v, want [%d]", open, u.seg.ID)
		}
		if pending := landingPushPendingLandActions(t, u.env, "main"); len(pending) != 1 {
			t.Errorf("pending land actions = %+v, want one", pending)
		}
		if events := u.env.events("main"); len(events) != 0 {
			t.Errorf("events = %+v, want none", events)
		}
	})

	t.Run("pending intent after submit snapshot returns 409", func(t *testing.T) {
		u := newLandingPushUrgentEnv(t)
		release := landingPushBlockActorTask(t, u.actor)

		outcomes := make(chan landingPushSubmitOutcome, 1)
		go func() {
			resp, err := u.env.svc.Submit(context.Background(), SubmitRequest{
				Target: "main", Branch: u.urgentBranch, Head: u.urgentHead, Base: u.base,
				RequestedBy: "tester", Mode: "urgent", Reason: "hotfix",
			})
			outcomes <- landingPushSubmitOutcome{resp: resp, err: err}
		}()
		actorTestWaitPending(t, u.actor, 2)
		landingSeedPendingLandAction(t, u.env, u.seg, "main", tickTestBase, nil)
		release()

		outcome := landingPushAwaitSubmit(t, outcomes, "queued urgent Submit")
		landingPushRequireUnknownLanding(t, outcome.err, u.seg.ID)
		if outcome.resp.SegmentID != 0 {
			t.Errorf("urgent Submit response = %+v, want zero response", outcome.resp)
		}
		if got := u.env.loadSegment(u.seg.ID); got.State != "passed" || got.Ended != nil {
			t.Errorf("landing segment after refusal = state %q ended %v, want passed", got.State, got.Ended)
		}
		if open := u.env.openSegmentIDs("main"); len(open) != 1 || open[0] != u.seg.ID {
			t.Errorf("open segments = %v, want only landing segment %d", open, u.seg.ID)
		}
		if lands := landingPushPendingLandActions(t, u.env, "main"); len(lands) != 1 {
			t.Errorf("pending land actions = %+v, want one", lands)
		}
		for _, event := range u.env.events("main") {
			if event.Type == "segment_voided" || event.Type == "segment_accepted" {
				t.Errorf("unexpected event after refused urgent Submit: %+v", event)
			}
		}
	})

	t.Run("insertion at segment head is accepted", func(t *testing.T) {
		u := newLandingPushUrgentEnv(t)
		tickDone := u.startBlockedPush(t)
		var resp SubmitResponse
		var submitErr error
		landingPushRunWithin(t, landingPushOperationLimit, u.releasePush, "urgent Submit", func() error {
			resp, submitErr = u.env.svc.Submit(context.Background(), SubmitRequest{
				Target: "main", Branch: u.urgentBranch, Head: u.urgentHead, Base: u.segHead,
				RequestedBy: "tester", Mode: "urgent", Reason: "hotfix",
			})
			return submitErr
		})
		if submitErr != nil {
			t.Fatalf("urgent Submit: %v", submitErr)
		}
		if resp.SegmentID <= 0 || resp.State != "accepted" {
			t.Fatalf("urgent Submit response = %+v, want accepted", resp)
		}
		u.releasePush()
		if err := landingPushWaitTick(t, tickDone); err != nil {
			t.Fatalf("TickNow: %v", err)
		}
		got := u.env.loadSegment(resp.SegmentID)
		if got.Ended != nil || (got.State != "accepted" && got.State != "checking") {
			t.Errorf("urgent segment state = %q ended %v, want open accepted or checking", got.State, got.Ended)
		}
	})
}

// TestLandingExternalPushDuringBlockedPush checks cancel returns a conflict,
// the conflict is recorded, and the next tick voids the segment.
func TestLandingExternalPushDuringBlockedPush(t *testing.T) {
	env, gh := newLandingPushEnv(t)
	env.gh.setBranch("main", "base-0")
	env.seedTarget("main", "base-0", "head-1", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
	seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
	env.gh.setBranch(seg.Branch, seg.Head)
	release, entered := landingPushBlock(t, gh, func() {
		env.gh.setBranch("main", "external-head")
	}, func(ctx context.Context) error {
		return &github.Error{Kind: github.Conflict, Status: 422, Message: "Update is not a fast forward", CurrentHead: "external-head"}
	})
	tickDone := landingPushStartTick(t, env.svc, "main")
	landingPushWaitSignal(t, entered, "UpdateRef")

	var cancelErr error
	landingPushRunWithin(t, landingPushOperationLimit, release, "Cancel", func() error {
		_, cancelErr = env.svc.Cancel(context.Background(), CancelRequest{ID: seg.ID, Reason: "stop", RequestedBy: "ops"})
		return cancelErr
	})
	landingPushRequireUnknownLanding(t, cancelErr, seg.ID)
	release()
	if err := landingPushWaitTick(t, tickDone); err != nil {
		t.Fatalf("first TickNow: %v", err)
	}
	lands := landingPushLandActions(t, env, "main")
	if len(lands) != 1 || lands[0].Status != string(actionFailed) {
		t.Fatalf("land actions = %+v, want one failed", lands)
	}
	if res := decodeActionResult(lands[0].Result); res.ErrorKind != "conflict" || res.ConflictHead != "external-head" {
		t.Errorf("land result = %+v, want conflict external-head", res)
	}
	if err := env.svc.TickNow(context.Background(), "main"); err != nil {
		t.Fatalf("second TickNow: %v", err)
	}
	landingPushRequireEventCounts(t, env, "main", 0, 1, 1)
	if got := env.loadSegment(seg.ID); got.State != "voided" {
		t.Errorf("segment after second tick = %q, want voided", got.State)
	}
	var voided *Event
	for _, event := range env.events("main") {
		if event.Type == "segment_voided" {
			ev := event
			voided = &ev
		}
	}
	if voided == nil || voided.Reason != "target_changed" {
		t.Errorf("segment_voided = %+v, want reason target_changed", voided)
	}
}

// TestLandingBranchReadBlockedCancelBeforeClaim checks cancel succeeds while a
// tick is blocked reading the second branch head and no push happens.
func TestLandingBranchReadBlockedCancelBeforeClaim(t *testing.T) {
	env, gh := newLandingPushEnv(t)
	env.gh.setBranch("main", "base-0")
	env.seedTarget("main", "base-0", "head-2", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
	seg1 := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
	seg2 := env.seedSegment("main", "train/main/2", "head-1", "head-2", "passed", nil)
	env.gh.setBranch(seg1.Branch, seg1.Head)

	entered := make(chan struct{})
	releaseCh := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseCh) }) }
	t.Cleanup(release)
	var mu sync.Mutex
	calls := 0
	env.gh.setBranchHook(func(ctx context.Context, branch string) (string, error, bool) {
		if branch != seg2.Branch {
			return "", nil, false
		}
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n == 1 {
			close(entered)
			select {
			case <-releaseCh:
				return seg2.Head, nil, true
			case <-ctx.Done():
				return "", ctx.Err(), true
			}
		}
		return seg2.Head, nil, true
	})
	tickDone := landingPushStartTick(t, env.svc, "main")
	landingPushWaitSignal(t, entered, "second branch BranchHead")

	var resp CancelResponse
	var cancelErr error
	landingPushRunWithin(t, landingPushOperationLimit, release, "Cancel", func() error {
		resp, cancelErr = env.svc.Cancel(context.Background(), CancelRequest{ID: seg1.ID, Reason: "stop", RequestedBy: "ops"})
		return cancelErr
	})
	if cancelErr != nil {
		t.Fatalf("Cancel: %v", cancelErr)
	}
	if len(resp.VoidedSegments) != 2 || resp.VoidedSegments[0] != seg1.ID || resp.VoidedSegments[1] != seg2.ID {
		t.Errorf("voided_segments = %v, want [%d %d]", resp.VoidedSegments, seg1.ID, seg2.ID)
	}
	release()
	if err := landingPushWaitTick(t, tickDone); err != nil {
		t.Fatalf("TickNow: %v", err)
	}
	if attempts := gh.updateAttempts(); len(attempts) != 0 {
		t.Errorf("UpdateRef attempts = %+v, want none", attempts)
	}
	if got := env.loadSegment(seg1.ID); got.State != "voided" {
		t.Errorf("first segment = %q, want voided", got.State)
	}
	var reasons []string
	for _, event := range env.events("main") {
		if event.Type == "segment_voided" {
			reasons = append(reasons, event.Reason)
		}
	}
	if len(reasons) != 2 || reasons[0] != "cancelled" || reasons[1] != "superseded" {
		t.Errorf("segment_voided reasons = %v, want cancelled then superseded", reasons)
	}
}

// TestLandingSecondTickDuringBlockedPush checks a second TickNow waits for
// the work lock and the segment lands with one UpdateRef.
func TestLandingSecondTickDuringBlockedPush(t *testing.T) {
	env, gh := newLandingPushEnv(t)
	env.gh.setBranch("main", "base-0")
	env.seedTarget("main", "base-0", "head-1", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
	seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
	env.gh.setBranch(seg.Branch, seg.Head)
	release, entered := landingPushBlock(t, gh, func() { env.gh.setBranch("main", seg.Head) }, nil)
	firstDone := landingPushStartTick(t, env.svc, "main")
	landingPushWaitSignal(t, entered, "UpdateRef")

	secondDone := landingPushStartTick(t, env.svc, "main")
	tickTestWaitWaiter(t, env.svc, "main")
	release()
	if err := landingPushWaitTick(t, firstDone); err != nil {
		t.Fatalf("first TickNow: %v", err)
	}
	if err := landingPushWaitTick(t, secondDone); err != nil {
		t.Fatalf("second TickNow: %v", err)
	}
	attempts := gh.updateAttempts()
	if len(attempts) != 1 || attempts[0].SHA != seg.Head {
		t.Errorf("UpdateRef attempts = %+v, want one %s", attempts, seg.Head)
	}
	landingPushRequireEventCounts(t, env, "main", 1, 0, 0)
	if got := env.loadSegment(seg.ID); got.State != "landed" {
		t.Errorf("segment state = %q, want landed", got.State)
	}
}

// TestLandingWaitIdleDuringBlockedPush checks WaitIdle times out with the
// context error while a push is blocked.
func TestLandingWaitIdleDuringBlockedPush(t *testing.T) {
	env, gh := newLandingPushEnv(t)
	env.gh.setBranch("main", "base-0")
	env.seedTarget("main", "base-0", "head-1", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
	seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
	env.gh.setBranch(seg.Branch, seg.Head)
	release, entered := landingPushBlock(t, gh, func() { env.gh.setBranch("main", seg.Head) }, nil)
	tickDone := landingPushStartTick(t, env.svc, "main")
	landingPushWaitSignal(t, entered, "UpdateRef")

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := env.svc.WaitIdle(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("WaitIdle error = %v, want context.DeadlineExceeded", err)
	}
	release()
	if err := landingPushWaitTick(t, tickDone); err != nil {
		t.Fatalf("TickNow: %v", err)
	}
}

// TestLandingStopDuringBlockedPushRestarts checks Stop returns within 2s
// during a blocked push and a restarted service verifies or pushes once.
func TestLandingStopDuringBlockedPushRestarts(t *testing.T) {
	for _, tc := range []struct {
		name          string
		remoteAdvance bool
		wantUpdates   int
	}{
		{name: "remote already at segment head", remoteAdvance: true, wantUpdates: 1},
		{name: "remote still at old head", remoteAdvance: false, wantUpdates: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, gh := newLandingPushEnv(t)
			env.svc.cfg.PollInterval = time.Hour
			env.gh.setBranch("main", "base-0")
			env.seedTarget("main", "base-0", "head-1", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
			if err := env.svc.Start(context.Background()); err != nil {
				t.Fatalf("Start first service: %v", err)
			}
			waitIdleCtx, cancelIdle := context.WithTimeout(context.Background(), tickTestTimeout)
			if err := env.svc.WaitIdle(waitIdleCtx); err != nil {
				cancelIdle()
				t.Fatalf("WaitIdle after Start: %v", err)
			}
			cancelIdle()

			seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
			env.gh.setBranch(seg.Branch, seg.Head)
			entered := make(chan struct{})
			releaseCh := make(chan struct{})
			var enterOnce, releaseOnce sync.Once
			release := func() { releaseOnce.Do(func() { close(releaseCh) }) }
			t.Cleanup(release)
			gh.setUpdateFn(func(ctx context.Context, branch, sha string) error {
				if tc.remoteAdvance {
					env.gh.setBranch("main", seg.Head)
				}
				enterOnce.Do(func() { close(entered) })
				select {
				case <-releaseCh:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			})
			tickDone := landingPushStartTick(t, env.svc, "main")
			landingPushWaitSignal(t, entered, "first service UpdateRef")

			started := time.Now()
			stopCtx, cancelStop := context.WithTimeout(context.Background(), tickTestTimeout)
			stopErr := env.svc.Stop(stopCtx)
			cancelStop()
			elapsed := time.Since(started)
			if stopErr != nil {
				t.Fatalf("Stop first service: %v", stopErr)
			}
			if elapsed > landingPushOperationLimit {
				t.Fatalf("Stop took %s, want within %s", elapsed, landingPushOperationLimit)
			}
			release()
			select {
			case err := <-tickDone:
				if err == nil {
					t.Error("first TickNow returned nil after Stop interrupted its push")
				}
			case <-time.After(tickTestTimeout):
				t.Fatal("first TickNow did not finish after Stop")
			}
			gh.setUpdateFn(nil)
			if pending := landingPushPendingLandActions(t, env, "main"); len(pending) != 1 {
				t.Fatalf("pending land intents after Stop = %+v, want one", pending)
			}

			svc2, err := New(Options{
				Project:  env.project,
				Config:   env.svc.cfg,
				DB:       env.db,
				Logger:   env.svc.logger,
				Clock:    env.clk,
				Recorder: env.rec,
				GitHub:   gh,
			})
			if err != nil {
				t.Fatalf("creating replacement service: %v", err)
			}
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), tickTestTimeout)
				defer cancel()
				_ = svc2.Stop(ctx)
			})
			svc2.tickExtension = newPipelineDeps(svc2, nil, nil)
			if startErr := svc2.Start(context.Background()); startErr != nil {
				t.Fatalf("Start second service: %v", startErr)
			}
			deadline := time.Now().Add(tickTestTimeout)
			for {
				row, found, loadErr := svc2.store.segmentByID(env.db, env.repo, seg.ID)
				if loadErr != nil {
					t.Fatalf("loading segment: %v", loadErr)
				}
				if found && row.State == "landed" {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("segment after restart = state %q, want landed", row.State)
				}
				time.Sleep(2 * time.Millisecond)
			}
			if attempts := gh.updateAttempts(); len(attempts) != tc.wantUpdates {
				t.Errorf("UpdateRef attempts = %+v, want %d", attempts, tc.wantUpdates)
			}
			events, err := svc2.store.eventsAfter(env.db, env.repo, "main", 0, 0, 0)
			if err != nil {
				t.Fatalf("loading events: %v", err)
			}
			landed := 0
			for _, event := range events {
				if event.Type == "segment_landed" {
					landed++
				}
			}
			if landed != 1 {
				t.Errorf("segment_landed events = %d, want 1; events = %+v", landed, events)
			}
		})
	}
}

// TestLandingRecordCommitFailureRetries checks a failed record commit leaves
// the intent pending and the next tick records landed without another push.
func TestLandingRecordCommitFailureRetries(t *testing.T) {
	env, gh := newLandingPushEnv(t)
	env.gh.setBranch("main", "base-0")
	env.seedTarget("main", "base-0", "head-1", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
	seg := env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", nil)
	env.gh.setBranch(seg.Branch, seg.Head)
	gh.setUpdateFn(func(_ context.Context, branch, sha string) error {
		env.gh.setBranch(branch, sha)
		return nil
	})

	var fired atomic.Bool
	const callback = "test:fail_landing_record_once"
	if err := env.db.Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "train_segments" && !fired.Swap(true) {
			tx.AddError(errors.New("injected record commit failure"))
		}
	}); err != nil {
		t.Fatalf("registering callback: %v", err)
	}
	t.Cleanup(func() { env.db.Callback().Update().Remove(callback) })

	if err := env.svc.TickNow(context.Background(), "main"); err == nil {
		t.Fatal("first TickNow = nil, want record commit error")
	}
	pending := landingPushPendingLandActions(t, env, "main")
	if len(pending) != 1 {
		t.Fatalf("pending land actions after record failure = %+v, want one", pending)
	}
	if res := decodeActionResult(pending[0].Result); res.UnknownAt == nil || !res.UnknownAt.Equal(tickTestBase) {
		t.Errorf("pending unknown_at = %v, want %v", res.UnknownAt, tickTestBase)
	}
	if got := env.loadSegment(seg.ID); got.State != "passed" || got.Ended != nil {
		t.Fatalf("segment after record failure = state %q ended %v, want passed", got.State, got.Ended)
	}

	if err := env.svc.TickNow(context.Background(), "main"); err != nil {
		t.Fatalf("second TickNow: %v", err)
	}
	if attempts := gh.updateAttempts(); len(attempts) != 1 || attempts[0].SHA != seg.Head {
		t.Errorf("UpdateRef attempts = %+v, want one %s", attempts, seg.Head)
	}
	if got := env.loadSegment(seg.ID); got.State != "landed" || got.Ended == nil {
		t.Errorf("segment after second tick = state %q ended %v, want landed", got.State, got.Ended)
	}
	if lands := landingPushLandActions(t, env, "main"); len(lands) != 1 || lands[0].Status != string(actionDone) {
		t.Errorf("land actions = %+v, want one done", lands)
	}
	landingPushRequireEventCounts(t, env, "main", 1, 0, 0)
}

// TestLandingCancelTickRace checks concurrent cancel and TickNow produce
// either a voided segment without a push or a conflict and landed segment.
func TestLandingCancelTickRace(t *testing.T) {
	env := newTickTestEnvWithProject(t, newWALStoreTestDB(t), external.Project{ID: 7, Name: "acme/app", Target: "main"})
	gh := installLandingPushPipeline(env)
	gh.setUpdateFn(func(_ context.Context, branch, sha string) error {
		env.gh.setBranch(branch, sha)
		return nil
	})
	env.gh.setBranch("main", "base-0")
	env.seedTarget("main", "base-0", "base-0", "base-0", tickTestTimePtr(tickTestBase.Add(-time.Hour)), nil)
	base := "base-0"
	landedRounds := 0
	voidedRounds := 0
	for round := 0; round < 50; round++ {
		head := fmt.Sprintf("head-%02d", round)
		branch := fmt.Sprintf("train/main/race-%02d", round)
		seg := env.seedSegment("main", branch, base, head, "passed", nil)
		env.gh.setBranch(branch, head)

		start := make(chan struct{})
		type cancelResult struct {
			resp CancelResponse
			err  error
		}
		cancelDone := make(chan cancelResult, 1)
		tickDone := make(chan error, 1)
		go func() {
			<-start
			resp, err := env.svc.Cancel(context.Background(), CancelRequest{ID: seg.ID, Reason: "race", RequestedBy: "ops"})
			cancelDone <- cancelResult{resp: resp, err: err}
		}()
		go func() {
			<-start
			tickDone <- env.svc.TickNow(context.Background(), "main")
		}()
		close(start)

		var cancel cancelResult
		select {
		case cancel = <-cancelDone:
		case <-time.After(tickTestTimeout):
			t.Fatalf("round %d: timed out waiting for Cancel", round)
		}
		select {
		case err := <-tickDone:
			if err != nil {
				t.Fatalf("round %d: TickNow: %v", round, err)
			}
		case <-time.After(tickTestTimeout):
			t.Fatalf("round %d: timed out waiting for TickNow", round)
		}
		attemptsWithHead := 0
		for _, attempt := range gh.updateAttempts() {
			if attempt.SHA == head {
				attemptsWithHead++
			}
		}
		if cancel.err == nil {
			voidedRounds++
			if len(cancel.resp.VoidedSegments) != 1 || cancel.resp.VoidedSegments[0] != seg.ID {
				t.Fatalf("round %d: cancel voided = %v, want [%d]", round, cancel.resp.VoidedSegments, seg.ID)
			}
			if got := env.loadSegment(seg.ID); got.State != "voided" {
				t.Fatalf("round %d: segment state = %q, want voided", round, got.State)
			}
			if attemptsWithHead != 0 {
				t.Fatalf("round %d: UpdateRef called %d times with voided segment head %s", round, attemptsWithHead, head)
			}
		} else {
			landedRounds++
			doc := landingPushRequireProblem(t, cancel.err, http.StatusConflict, "invalid-state")
			if ext := problem.ExtensionsOf(doc); ext != nil {
				if _, ok := ext["landing_segment_id"]; ok {
					if got := submitExtInt64(t, ext, "landing_segment_id"); got != seg.ID {
						t.Fatalf("round %d: landing_segment_id = %d, want %d", round, got, seg.ID)
					}
				}
			}
			if got := env.loadSegment(seg.ID); got.State != "landed" || got.Ended == nil {
				t.Fatalf("round %d: segment state = %q ended %v, want landed", round, got.State, got.Ended)
			}
			if attemptsWithHead != 1 {
				t.Fatalf("round %d: UpdateRef called %d times with landed segment head %s, want 1", round, attemptsWithHead, head)
			}
			base = head
		}
	}
	landingPushRequireEventCounts(t, env, "main", landedRounds, voidedRounds, 0)
}
