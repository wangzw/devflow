package train

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	speedhttp "github.com/vislake/speed/pkg/http"

	github "github.com/wangzw/devflow/internal/external/github/rest"
	"github.com/wangzw/devflow/internal/problem"
)

type unknownLandingEnv struct {
	*tickTestEnv
	gh  *landingTestGitHub
	arb *tickTestArbiter
	act *landingTestActionRuntime
}

// newUnknownLandingEnv wires the landing pipeline with package-local fakes.
// Local commit ancestry reports unavailable so tick calls the fake GitHub
// CompareCommits, matching the reference tests' missing-local-commit path.
func newUnknownLandingEnv(t *testing.T) *unknownLandingEnv {
	t.Helper()
	env := newTickTestEnv(t)
	env.ext.err = errLocalAncestryUnavailable
	gh := newLandingTestGitHub(env.gh)
	env.svc.githubClient = gh
	arb := &tickTestArbiter{}
	act := &landingTestActionRuntime{svc: env.svc}
	env.svc.arb = arb
	env.svc.act = act
	env.svc.tickExtension = newPipelineDeps(env.svc, arb, act)
	return &unknownLandingEnv{tickTestEnv: env, gh: gh, arb: arb, act: act}
}

type unknownLandingGitHub struct {
	*landingTestGitHub

	mu              sync.Mutex
	requiredErr     error
	closedChecks    []int
	deletedBranches []string
}

func newUnknownLandingGitHub(base *landingTestGitHub) *unknownLandingGitHub {
	return &unknownLandingGitHub{landingTestGitHub: base}
}

func (g *unknownLandingGitHub) setRequiredErr(err error) {
	g.mu.Lock()
	g.requiredErr = err
	g.mu.Unlock()
}

func (g *unknownLandingGitHub) RequiredChecks(ctx context.Context, branch string) (github.RequiredChecks, error) {
	g.mu.Lock()
	err := g.requiredErr
	g.mu.Unlock()
	if err != nil {
		return github.RequiredChecks{}, err
	}
	return g.landingTestGitHub.RequiredChecks(ctx, branch)
}

func (g *unknownLandingGitHub) CloseCheckRequest(_ context.Context, number int) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closedChecks = append(g.closedChecks, number)
	return nil
}

func (g *unknownLandingGitHub) DeleteBranch(_ context.Context, branch string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.deletedBranches = append(g.deletedBranches, branch)
	return nil
}

func (g *unknownLandingGitHub) closedCheckRequests() []int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]int(nil), g.closedChecks...)
}

func (g *unknownLandingGitHub) deletedBranchCalls() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.deletedBranches...)
}

func (env *unknownLandingEnv) seedLandingTarget(t *testing.T, target, head string, mutate func(*targetRow)) targetRow {
	t.Helper()
	row, found, err := env.svc.store.targetByKey(env.db, env.repo, target)
	if err != nil {
		t.Fatalf("loading target %s: %v", target, err)
	}
	if !found {
		row = targetRow{Repo: env.repo, Target: target}
	}
	now := env.clk.Now().UTC()
	row.TargetHead = head
	row.NextBase = head
	row.LastLandedHead = head
	row.ObservedAt = &now
	row.Updated = now
	row.InvalidAt = nil
	if mutate != nil {
		mutate(&row)
	}
	if found {
		if err := env.svc.store.updateTarget(env.db, row); err != nil {
			t.Fatalf("updating target %s: %v", target, err)
		}
	} else if err := env.svc.store.createTarget(env.db, row); err != nil {
		t.Fatalf("creating target %s: %v", target, err)
	}
	return row
}

func (env *unknownLandingEnv) seedLandingSegment(t *testing.T, target, branch, base, head, state string, checkPR *int, acceptedAt time.Time) segmentRow {
	t.Helper()
	if acceptedAt.IsZero() {
		acceptedAt = env.clk.Now().UTC()
	}
	row := segmentRow{
		Repo:        env.repo,
		Target:      target,
		Branch:      branch,
		Kind:        "segment",
		Base:        base,
		Head:        head,
		RequestedBy: "tester",
		State:       state,
		CheckPR:     checkPR,
		AcceptedAt:  acceptedAt,
	}
	if err := env.svc.store.insertSegment(env.db, &row); err != nil {
		t.Fatalf("inserting segment %s: %v", branch, err)
	}
	if branch != "" {
		env.gh.setBranch(branch, head)
	}
	return row
}

func unknownLandingSeedIntent(t *testing.T, env *unknownLandingEnv, seg segmentRow, unknownAt time.Time) int64 {
	t.Helper()
	at := unknownAt.UTC()
	return landingSeedPendingLandAction(t, env.tickTestEnv, seg, seg.Target, at, &actionResult{UnknownAt: &at})
}

func unknownLandingLandRows(t *testing.T, env *unknownLandingEnv, target string) []actionRow {
	t.Helper()
	return landingActionsByKind(env.actions(target), actionKindLand)
}

func unknownLandingPendingLandRows(t *testing.T, env *unknownLandingEnv, target string) []actionRow {
	t.Helper()
	var out []actionRow
	for _, row := range unknownLandingLandRows(t, env, target) {
		if row.Status == string(actionPending) {
			out = append(out, row)
		}
	}
	return out
}

func unknownLandingTickOK(t *testing.T, env *unknownLandingEnv, target string) {
	t.Helper()
	if err := env.svc.TickNow(context.Background(), target); err != nil {
		t.Fatalf("TickNow(%s): %v", target, err)
	}
}

func unknownLandingWaitIdle(t *testing.T, env *unknownLandingEnv) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), tickTestTimeout)
	defer cancel()
	if err := env.svc.WaitIdle(ctx); err != nil {
		t.Fatalf("WaitIdle: %v", err)
	}
}

func unknownLandingWaitWorkIdle(t *testing.T, actor *targetActor) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), tickTestTimeout)
	defer cancel()
	unlock, err := actor.lockWork(ctx)
	if err != nil {
		t.Fatalf("waiting for landing work lock: %v", err)
	}
	unlock()
}

func unknownLandingProblem(t *testing.T, err error) speedhttp.Problem {
	t.Helper()
	if err == nil {
		t.Fatal("error = nil, want a problem error")
	}
	var carrier interface {
		Problem() speedhttp.Problem
	}
	if !errors.As(err, &carrier) {
		t.Fatalf("error = %v (%T), want problem error", err, err)
	}
	return carrier.Problem()
}

func unknownLandingProblemCode(doc speedhttp.Problem) string {
	code := doc.Type
	if i := strings.LastIndex(code, ":"); i >= 0 {
		code = code[i+1:]
	}
	return code
}

func unknownLandingRequireProblem(t *testing.T, err error, wantStatus int, wantCode string) speedhttp.Problem {
	t.Helper()
	doc := unknownLandingProblem(t, err)
	if doc.Status != wantStatus {
		t.Errorf("problem status = %d, want %d", doc.Status, wantStatus)
	}
	if got := unknownLandingProblemCode(doc); got != wantCode {
		t.Errorf("problem code = %q (type %q), want %q", got, doc.Type, wantCode)
	}
	return doc
}

func unknownLandingExtensionInt64(t *testing.T, ext problem.Extensions, key string) int64 {
	t.Helper()
	value, ok := ext[key]
	if !ok {
		t.Fatalf("problem extensions = %v, want %s", ext, key)
	}
	switch typed := value.(type) {
	case int64:
		return typed
	case int:
		return int64(typed)
	case float64:
		return int64(typed)
	case json.Number:
		parsed, err := typed.Int64()
		if err != nil {
			t.Fatalf("%s = %v: %v", key, typed, err)
		}
		return parsed
	default:
		t.Fatalf("%s = %#v, want integer", key, value)
		return 0
	}
}

func unknownLandingRequireUnknownProblem(t *testing.T, err error, segID int64) {
	t.Helper()
	doc := unknownLandingRequireProblem(t, err, http.StatusConflict, "invalid-state")
	if doc.Title != "landing result is unknown" {
		t.Errorf("title = %q, want landing result is unknown", doc.Title)
	}
	wantDetail := fmt.Sprintf(
		"the landing of segment %d may already have been pushed and its result is not known; the segment was not cancelled. Call train.sync to have the landing checked, then repeat the request. Or call train.pause first, so that it is not pushed again; its result is then known after about 45 seconds.",
		segID,
	)
	if doc.Detail != wantDetail {
		t.Errorf("detail = %q, want %q", doc.Detail, wantDetail)
	}
	if got := unknownLandingExtensionInt64(t, problem.ExtensionsOf(doc), "landing_segment_id"); got != segID {
		t.Errorf("landing_segment_id = %d, want %d", got, segID)
	}
}

func unknownLandingRequireCancelRefusedUnknown(t *testing.T, env *unknownLandingEnv, segID int64) {
	t.Helper()
	_, err := env.svc.Cancel(context.Background(), CancelRequest{ID: segID, Reason: "stop", RequestedBy: "tester"})
	unknownLandingRequireUnknownProblem(t, err, segID)
	if got := env.loadSegment(segID); got.State != "passed" || got.Ended != nil {
		t.Errorf("segment after refused cancel = state %q ended %v, want passed", got.State, got.Ended)
	}
}

func unknownLandingRequireCancelSucceeds(t *testing.T, env *unknownLandingEnv, segID int64) {
	t.Helper()
	resp, err := env.svc.Cancel(context.Background(), CancelRequest{ID: segID, Reason: "stop", RequestedBy: "tester"})
	if err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	found := false
	for _, id := range resp.VoidedSegments {
		if id == segID {
			found = true
		}
	}
	if !found {
		t.Errorf("voided segments = %v, want %d included", resp.VoidedSegments, segID)
	}
	if got := env.loadSegment(segID); got.State != "voided" || got.Ended == nil {
		t.Errorf("segment after cancel = state %q ended %v, want voided", got.State, got.Ended)
	}
}

func TestRecordPushResultUnknownThen403StaysPendingAndEndsAfterWait(t *testing.T) {
	env := newUnknownLandingEnv(t)
	baseTime := env.clk.Now().UTC()
	env.gh.setBranch("main", "base-0")
	env.seedLandingTarget(t, "main", "base-0", nil)
	seg := env.seedLandingSegment(t, "main", "train/main/1", "base-0", "head-1", "passed", nil, baseTime)

	var (
		mu       sync.Mutex
		attempts int
	)
	env.gh.setUpdateFn(func(ctx context.Context, branch, sha string) error {
		mu.Lock()
		attempts++
		n := attempts
		mu.Unlock()
		if branch != "main" {
			return nil
		}
		if n == 1 {
			return &github.Error{Kind: github.GitHub, Status: 502, Message: "bad gateway", MayHaveSucceeded: true}
		}
		return &github.Error{Kind: github.Auth, Status: 403, Message: "Forbidden"}
	})

	unknownLandingTickOK(t, env, "main")
	pending := unknownLandingPendingLandRows(t, env, "main")
	if len(pending) != 1 {
		t.Fatalf("land actions after unknown = %+v, want one pending", unknownLandingLandRows(t, env, "main"))
	}
	res := decodeActionResult(pending[0].Result)
	if res.UnknownAt == nil || !res.UnknownAt.Equal(baseTime) {
		t.Fatalf("pending result unknown_at = %v, want %v", res.UnknownAt, baseTime)
	}
	if res.ErrorKind != "" {
		t.Errorf("pending result error_kind = %q, want empty", res.ErrorKind)
	}
	unknownLandingRequireCancelRefusedUnknown(t, env, seg.ID)

	for round := 0; round < 2; round++ {
		env.clk.Advance(20 * time.Second)
		unknownLandingTickOK(t, env, "main")
		pending = unknownLandingPendingLandRows(t, env, "main")
		if len(pending) != 1 {
			t.Fatalf("land actions after 403 round %d = %+v, want same pending intent", round+1, unknownLandingLandRows(t, env, "main"))
		}
		if pending[0].Finished != nil {
			t.Errorf("pending intent finished = %v, want nil", pending[0].Finished)
		}
		res = decodeActionResult(pending[0].Result)
		if res.ErrorKind != "" {
			t.Errorf("pending result after 403 round %d error_kind = %q, want empty", round+1, res.ErrorKind)
		}
		if res.UnknownAt == nil || !res.UnknownAt.Equal(baseTime) {
			t.Errorf("pending result after 403 round %d unknown_at = %v, want original %v", round+1, res.UnknownAt, baseTime)
		}
		unknownLandingRequireCancelRefusedUnknown(t, env, seg.ID)
	}
	if got := env.loadTarget("main"); got.TargetHead != "base-0" {
		t.Errorf("remote head = %q, want base-0", got.TargetHead)
	}
	if segRow := env.loadSegment(seg.ID); segRow.State != "passed" || segRow.Ended != nil {
		t.Errorf("segment = state %q ended %v, want passed", segRow.State, segRow.Ended)
	}

	env.clk.Advance(6 * time.Second)
	err := env.svc.TickNow(context.Background(), "main")
	unknownLandingRequireProblem(t, err, 502, "auth-error")
	lands := unknownLandingLandRows(t, env, "main")
	if len(lands) != 2 {
		t.Fatalf("land actions after wait = %+v, want the ended intent and a new failed attempt", lands)
	}
	if lands[0].Status != string(actionFailed) {
		t.Errorf("first intent status = %q, want failed", lands[0].Status)
	}
	if res := decodeActionResult(lands[0].Result); res.ErrorKind != "unconfirmed" {
		t.Errorf("first intent result = %+v, want unconfirmed", res)
	}
	if lands[1].Status != string(actionFailed) {
		t.Errorf("second intent status = %q, want failed", lands[1].Status)
	}
	if res := decodeActionResult(lands[1].Result); res.ErrorKind != "auth-error" {
		t.Errorf("second intent result = %+v, want auth-error", res)
	}
	if pending := unknownLandingPendingLandRows(t, env, "main"); len(pending) != 0 {
		t.Errorf("pending intents after wait = %+v, want none", pending)
	}
	unknownLandingRequireCancelSucceeds(t, env, seg.ID)
}

func TestUnknownLandingIntentEndedAllowsCancel(t *testing.T) {
	t.Run("422 without fast forward ends intent and cancel succeeds", func(t *testing.T) {
		env := newUnknownLandingEnv(t)
		env.gh.setBranch("main", "base-0")
		env.seedLandingTarget(t, "main", "base-0", nil)
		seg := env.seedLandingSegment(t, "main", "train/main/1", "base-0", "head-1", "passed", nil, env.clk.Now())
		env.gh.setUpdateFn(func(ctx context.Context, branch, sha string) error {
			return &github.Error{Kind: github.GitHub, Status: 422, Message: "Validation Failed"}
		})
		unknownLandingTickOK(t, env, "main")
		lands := unknownLandingLandRows(t, env, "main")
		if len(lands) != 1 || lands[0].Status != string(actionFailed) {
			t.Fatalf("land actions = %+v, want one failed", lands)
		}
		if res := decodeActionResult(lands[0].Result); res.ErrorKind != "github-error" {
			t.Errorf("result = %+v, want github-error", res)
		}
		unknownLandingRequireCancelSucceeds(t, env, seg.ID)
	})

	t.Run("paused unknown landing after wait allows cancel", func(t *testing.T) {
		env := newUnknownLandingEnv(t)
		env.gh.setBranch("main", "base-0")
		env.seedLandingTarget(t, "main", "base-0", nil)
		seg := env.seedLandingSegment(t, "main", "train/main/1", "base-0", "head-1", "passed", nil, env.clk.Now())
		env.gh.setUpdateFn(func(ctx context.Context, branch, sha string) error {
			return &github.Error{Kind: github.GitHub, Status: 502, Message: "bad gateway", MayHaveSucceeded: true}
		})
		unknownLandingTickOK(t, env, "main")
		if pending := unknownLandingPendingLandRows(t, env, "main"); len(pending) != 1 {
			t.Fatalf("pending land actions = %+v, want one", pending)
		}
		pause, err := env.svc.Pause(context.Background(), PauseRequest{Target: "main", Reason: "maintenance", RequestedBy: "ops"})
		if err != nil {
			t.Fatalf("Pause: %v", err)
		}
		if pause.LandingSegmentID != seg.ID {
			t.Errorf("pause landing_segment_id = %d, want %d", pause.LandingSegmentID, seg.ID)
		}
		unknownLandingRequireCancelRefusedUnknown(t, env, seg.ID)

		env.clk.Advance(45 * time.Second)
		unknownLandingTickOK(t, env, "main")
		if attempts := env.gh.updateAttempts(); len(attempts) != 1 {
			t.Errorf("UpdateRef attempts = %d, want 1 while paused", len(attempts))
		}
		lands := unknownLandingLandRows(t, env, "main")
		if len(lands) != 1 || lands[0].Status != string(actionFailed) {
			t.Fatalf("land actions after wait = %+v, want one failed unconfirmed", lands)
		}
		if res := decodeActionResult(lands[0].Result); res.ErrorKind != "unconfirmed" {
			t.Errorf("result = %+v, want unconfirmed", res)
		}
		if got := env.loadSegment(seg.ID); got.State != "passed" || got.Ended != nil {
			t.Errorf("segment after wait = state %q ended %v, want passed", got.State, got.Ended)
		}
		unknownLandingRequireCancelSucceeds(t, env, seg.ID)
	})
}

func TestTickUnknownWaitCountsFromMostRecentAttempt(t *testing.T) {
	env := newUnknownLandingEnv(t)
	env.gh.setBranch("main", "base-0")
	env.seedLandingTarget(t, "main", "base-0", nil)
	seg := env.seedLandingSegment(t, "main", "train/main/1", "base-0", "head-1", "passed", nil, env.clk.Now())
	env.gh.setUpdateFn(func(ctx context.Context, branch, sha string) error {
		return &github.Error{Kind: github.GitHub, Status: 502, Message: "bad gateway", MayHaveSucceeded: true}
	})
	requireUnknownAt := func(want time.Time) {
		t.Helper()
		pending := unknownLandingPendingLandRows(t, env, "main")
		if len(pending) != 1 {
			t.Fatalf("pending land actions = %+v, want one", pending)
		}
		res := decodeActionResult(pending[0].Result)
		if res.UnknownAt == nil || !res.UnknownAt.Equal(want) {
			t.Fatalf("unknown_at = %v, want %v", res.UnknownAt, want)
		}
	}

	start := env.clk.Now().UTC()
	unknownLandingTickOK(t, env, "main")
	requireUnknownAt(start)
	for i := 1; i <= 2; i++ {
		env.clk.Advance(20 * time.Second)
		unknownLandingTickOK(t, env, "main")
		requireUnknownAt(start.Add(time.Duration(i*20) * time.Second))
	}
	lastAttempt := start.Add(40 * time.Second)
	pause, err := env.svc.Pause(context.Background(), PauseRequest{Target: "main", Reason: "maintenance", RequestedBy: "ops"})
	if err != nil {
		t.Fatalf("Pause: %v", err)
	}
	if pause.LandingSegmentID != seg.ID {
		t.Errorf("pause landing_segment_id = %d, want %d", pause.LandingSegmentID, seg.ID)
	}

	env.clk.Advance(6 * time.Second)
	unknownLandingTickOK(t, env, "main")
	if pending := unknownLandingPendingLandRows(t, env, "main"); len(pending) != 1 {
		t.Fatalf("pending land actions before 45s from last attempt = %+v, want one", pending)
	}
	unknownLandingRequireCancelRefusedUnknown(t, env, seg.ID)

	env.clk.Advance(39 * time.Second)
	unknownLandingTickOK(t, env, "main")
	lands := unknownLandingLandRows(t, env, "main")
	if len(lands) != 1 || lands[0].Status != string(actionFailed) {
		t.Fatalf("land actions after wait = %+v, want one failed unconfirmed", lands)
	}
	if res := decodeActionResult(lands[0].Result); res.ErrorKind != "unconfirmed" {
		t.Errorf("result = %+v, want unconfirmed", res)
	}
	if got := env.loadSegment(seg.ID); got.State != "passed" || got.Ended != nil {
		t.Errorf("segment after wait = state %q ended %v, want passed", got.State, got.Ended)
	}
	if got := env.clk.Now(); !got.Equal(lastAttempt.Add(45 * time.Second)) {
		t.Errorf("wait ended at %v, want %v", got, lastAttempt.Add(45*time.Second))
	}
	unknownLandingRequireCancelSucceeds(t, env, seg.ID)
}

func TestRecordPushResultDeterminateFailuresAndRetries(t *testing.T) {
	cases := []struct {
		name          string
		pushErr       error
		wantErrorKind string
	}{
		{
			name:          "conflict head equals base is github error",
			pushErr:       &github.Error{Kind: github.Conflict, Status: 422, Message: "Update is not a fast forward", CurrentHead: "base-0"},
			wantErrorKind: "github-error",
		},
		{
			name:          "422 without fast forward marker is github error",
			pushErr:       &github.Error{Kind: github.GitHub, Status: 422, Message: "Validation Failed"},
			wantErrorKind: "github-error",
		},
		{
			name:          "rate limited response is rate limited",
			pushErr:       &github.Error{Kind: github.RateLimited, Status: 429, Message: "API rate limit exceeded"},
			wantErrorKind: "rate-limited",
		},
		{
			name:          "rate limit wait timeout without response is not sent",
			pushErr:       &github.Error{Kind: github.RateLimited, Status: 0, Message: "GitHub rate limit exceeded", RetryAfter: time.Hour},
			wantErrorKind: "not-sent",
		},
		{
			name:          "no response received is not sent",
			pushErr:       &github.Error{Kind: github.GitHub, Status: 0, Message: "GitHub request timed out"},
			wantErrorKind: "not-sent",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newUnknownLandingEnv(t)
			env.gh.setBranch("main", "base-0")
			env.seedLandingTarget(t, "main", "base-0", nil)
			seg := env.seedLandingSegment(t, "main", "train/main/1", "base-0", "head-1", "passed", nil, env.clk.Now())
			var (
				mu       sync.Mutex
				attempts int
			)
			env.gh.setUpdateFn(func(ctx context.Context, branch, sha string) error {
				mu.Lock()
				attempts++
				n := attempts
				mu.Unlock()
				if n == 1 {
					return tc.pushErr
				}
				return nil
			})
			unknownLandingTickOK(t, env, "main")
			lands := unknownLandingLandRows(t, env, "main")
			if len(lands) != 1 || lands[0].Status != string(actionFailed) {
				t.Fatalf("land actions after failure = %+v, want one failed", lands)
			}
			res := decodeActionResult(lands[0].Result)
			if res.ErrorKind != tc.wantErrorKind {
				t.Errorf("error_kind = %q, want %q", res.ErrorKind, tc.wantErrorKind)
			}
			if env.loadSegment(seg.ID).State != "passed" {
				t.Errorf("segment landed after determinate failure")
			}
			unknownLandingTickOK(t, env, "main")
			lands = unknownLandingLandRows(t, env, "main")
			if len(lands) != 2 || lands[1].Status != string(actionDone) {
				t.Fatalf("land actions after retry = %+v, want failed then done", lands)
			}
			if env.loadSegment(seg.ID).State != "landed" {
				t.Errorf("segment did not land on retry")
			}
			mu.Lock()
			got := attempts
			mu.Unlock()
			if got != 2 {
				t.Errorf("UpdateRef attempts = %d, want 2", got)
			}
			unknownLandingWaitIdle(t, env)
		})
	}

	t.Run("conflict with external head retries on later landing", func(t *testing.T) {
		env := newUnknownLandingEnv(t)
		env.gh.setBranch("main", "base-0")
		env.seedLandingTarget(t, "main", "base-0", nil)
		env.seedLandingSegment(t, "main", "train/main/1", "base-0", "head-1", "passed", nil, env.clk.Now())
		env.gh.setUpdateFn(func(ctx context.Context, branch, sha string) error {
			return &github.Error{Kind: github.Conflict, Status: 422, Message: "Update is not a fast forward", CurrentHead: "remote-head"}
		})
		unknownLandingTickOK(t, env, "main")
		lands := unknownLandingLandRows(t, env, "main")
		if len(lands) != 1 || lands[0].Status != string(actionFailed) {
			t.Fatalf("land actions = %+v, want one failed", lands)
		}
		if res := decodeActionResult(lands[0].Result); res.ErrorKind != "conflict" || res.ConflictHead != "remote-head" {
			t.Errorf("result = %+v, want conflict remote-head", res)
		}
		unknownLandingTickOK(t, env, "main")
		if attempts := env.gh.updateAttempts(); len(attempts) != 2 {
			t.Errorf("UpdateRef attempts = %d, want 2", len(attempts))
		}
		lands = unknownLandingLandRows(t, env, "main")
		if len(lands) != 2 || lands[1].Status != string(actionFailed) {
			t.Errorf("land actions = %+v, want two failed", lands)
		}
		if res := decodeActionResult(lands[1].Result); res.ErrorKind != "conflict" || res.ConflictHead != "remote-head" {
			t.Errorf("second result = %+v, want conflict remote-head", res)
		}
	})
}

func TestRecordPushResultTimeoutAndCanceledContextWriteResult(t *testing.T) {
	t.Run("push timeout keeps intent pending", func(t *testing.T) {
		env := newUnknownLandingEnv(t)
		env.svc.pushTimeout = 20 * time.Millisecond
		env.gh.setBranch("main", "base-0")
		env.seedLandingTarget(t, "main", "base-0", nil)
		env.seedLandingSegment(t, "main", "train/main/1", "base-0", "head-1", "passed", nil, env.clk.Now())
		var (
			mu            sync.Mutex
			deadlineFound bool
		)
		env.gh.setUpdateFn(func(ctx context.Context, branch, sha string) error {
			mu.Lock()
			_, deadlineFound = ctx.Deadline()
			mu.Unlock()
			<-ctx.Done()
			return ctx.Err()
		})
		started := time.Now()
		unknownLandingTickOK(t, env, "main")
		if elapsed := time.Since(started); elapsed > 2*time.Second {
			t.Errorf("push timeout took %v, want short timeout", elapsed)
		}
		mu.Lock()
		hasDeadline := deadlineFound
		mu.Unlock()
		if !hasDeadline {
			t.Error("UpdateRef context has no deadline")
		}
		pending := unknownLandingPendingLandRows(t, env, "main")
		if len(pending) != 1 {
			t.Fatalf("land actions = %+v, want one pending", unknownLandingLandRows(t, env, "main"))
		}
		if res := decodeActionResult(pending[0].Result); res.UnknownAt == nil {
			t.Errorf("pending result = %+v, want unknown_at", res)
		}
	})

	t.Run("determinate failure is written after caller cancellation", func(t *testing.T) {
		env := newUnknownLandingEnv(t)
		env.gh.setBranch("main", "base-0")
		env.seedLandingTarget(t, "main", "base-0", nil)
		env.seedLandingSegment(t, "main", "train/main/1", "base-0", "head-1", "passed", nil, env.clk.Now())
		actor := env.ensureActor("main")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var (
			callCtxMu  sync.Mutex
			callCtxErr error
		)
		env.gh.setUpdateFn(func(callCtx context.Context, branch, sha string) error {
			cancel()
			callCtxMu.Lock()
			callCtxErr = callCtx.Err()
			callCtxMu.Unlock()
			env.svc.workCancel()
			time.Sleep(50 * time.Millisecond)
			return &github.Error{Kind: github.Auth, Status: 403, Message: "Forbidden"}
		})
		err := env.svc.TickNow(ctx, "main")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("TickNow error = %v, want context.Canceled", err)
		}
		unknownLandingWaitWorkIdle(t, actor)
		callCtxMu.Lock()
		gotCallCtxErr := callCtxErr
		callCtxMu.Unlock()
		if gotCallCtxErr != nil {
			t.Errorf("UpdateRef context error after caller cancel = %v, want nil", gotCallCtxErr)
		}
		lands := unknownLandingLandRows(t, env, "main")
		if len(lands) != 1 || lands[0].Status != string(actionFailed) {
			t.Fatalf("land actions after canceled failure = %+v, want one failed", lands)
		}
		if res := decodeActionResult(lands[0].Result); res.ErrorKind != "auth-error" {
			t.Errorf("result = %+v, want auth-error", res)
		}
	})

	t.Run("success after caller cancellation records landing", func(t *testing.T) {
		env := newUnknownLandingEnv(t)
		env.gh.setBranch("main", "base-0")
		env.seedLandingTarget(t, "main", "base-0", nil)
		seg := env.seedLandingSegment(t, "main", "train/main/1", "base-0", "head-1", "passed", nil, env.clk.Now())
		actor := env.ensureActor("main")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var (
			callCtxMu  sync.Mutex
			callCtxErr error
		)
		env.gh.setUpdateFn(func(callCtx context.Context, branch, sha string) error {
			cancel()
			callCtxMu.Lock()
			callCtxErr = callCtx.Err()
			callCtxMu.Unlock()
			env.svc.workCancel()
			time.Sleep(50 * time.Millisecond)
			return nil
		})
		err := env.svc.TickNow(ctx, "main")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("TickNow error = %v, want context.Canceled", err)
		}
		unknownLandingWaitWorkIdle(t, actor)
		callCtxMu.Lock()
		gotCallCtxErr := callCtxErr
		callCtxMu.Unlock()
		if gotCallCtxErr != nil {
			t.Errorf("UpdateRef context error after caller cancel = %v, want nil", gotCallCtxErr)
		}
		if got := env.loadSegment(seg.ID); got.State != "landed" || got.Ended == nil {
			t.Errorf("segment after canceled success = state %q ended %v, want landed", got.State, got.Ended)
		}
		events := env.events("main")
		if len(events) != 1 || events[0].Type != "segment_landed" {
			t.Errorf("events = %+v, want one segment_landed", events)
		}
		lands := unknownLandingLandRows(t, env, "main")
		if len(lands) != 1 || lands[0].Status != string(actionDone) {
			t.Errorf("land actions = %+v, want one done", lands)
		}
		unknownLandingWaitIdle(t, env)
	})

	t.Run("bare canceled context keeps intent pending", func(t *testing.T) {
		env := newUnknownLandingEnv(t)
		setupAt := env.clk.Now().UTC()
		env.gh.setBranch("main", "base-0")
		env.seedLandingTarget(t, "main", "base-0", nil)
		seg := env.seedLandingSegment(t, "main", "train/main/1", "base-0", "head-1", "passed", nil, setupAt)
		actor := env.ensureActor("main")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var (
			callCtxMu  sync.Mutex
			callCtxErr error
		)
		env.gh.setUpdateFn(func(callCtx context.Context, branch, sha string) error {
			cancel()
			callCtxMu.Lock()
			callCtxErr = callCtx.Err()
			callCtxMu.Unlock()
			env.svc.workCancel()
			time.Sleep(50 * time.Millisecond)
			return context.Canceled
		})
		err := env.svc.TickNow(ctx, "main")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("TickNow error = %v, want context.Canceled", err)
		}
		unknownLandingWaitWorkIdle(t, actor)
		callCtxMu.Lock()
		gotCallCtxErr := callCtxErr
		callCtxMu.Unlock()
		if gotCallCtxErr != nil {
			t.Errorf("UpdateRef context error after caller cancel = %v, want nil", gotCallCtxErr)
		}
		pending := unknownLandingPendingLandRows(t, env, "main")
		if len(pending) != 1 {
			t.Fatalf("land actions after bare canceled context = %+v, want one pending", unknownLandingLandRows(t, env, "main"))
		}
		if res := decodeActionResult(pending[0].Result); res.UnknownAt == nil || !res.UnknownAt.Equal(setupAt) {
			t.Errorf("pending result = %+v, want unknown_at %v", res, setupAt)
		}
		if got := env.loadSegment(seg.ID); got.State != "passed" || got.Ended != nil {
			t.Errorf("segment = state %q ended %v, want passed", got.State, got.Ended)
		}
		if events := env.events("main"); len(events) != 0 {
			t.Errorf("events = %+v, want none", events)
		}
	})

	t.Run("prior unknown restored after caller cancellation", func(t *testing.T) {
		env := newUnknownLandingEnv(t)
		setupAt := env.clk.Now().UTC()
		env.gh.setBranch("main", "base-0")
		env.seedLandingTarget(t, "main", "base-0", nil)
		seg := env.seedLandingSegment(t, "main", "train/main/1", "base-0", "head-1", "passed", nil, setupAt)
		originalUnknownAt := setupAt.Add(-10 * time.Second)
		intentID := unknownLandingSeedIntent(t, env, seg, originalUnknownAt)
		actor := env.ensureActor("main")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var (
			callCtxMu  sync.Mutex
			callCtxErr error
		)
		env.gh.setUpdateFn(func(callCtx context.Context, branch, sha string) error {
			cancel()
			callCtxMu.Lock()
			callCtxErr = callCtx.Err()
			callCtxMu.Unlock()
			env.svc.workCancel()
			time.Sleep(50 * time.Millisecond)
			return &github.Error{Kind: github.Auth, Status: 403, Message: "Forbidden"}
		})
		err := env.svc.TickNow(ctx, "main")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("TickNow error = %v, want context.Canceled", err)
		}
		unknownLandingWaitWorkIdle(t, actor)
		callCtxMu.Lock()
		gotCallCtxErr := callCtxErr
		callCtxMu.Unlock()
		if gotCallCtxErr != nil {
			t.Errorf("UpdateRef context error after caller cancel = %v, want nil", gotCallCtxErr)
		}
		row := env.loadAction(intentID)
		if row.Status != string(actionPending) {
			t.Fatalf("land action status = %q, want pending", row.Status)
		}
		if res := decodeActionResult(row.Result); res.UnknownAt == nil || !res.UnknownAt.Equal(originalUnknownAt) {
			t.Errorf("result = %+v, want restored unknown_at %v", res, originalUnknownAt)
		}
		if got := env.loadSegment(seg.ID); got.State != "passed" || got.Ended != nil {
			t.Errorf("segment = state %q ended %v, want passed", got.State, got.Ended)
		}
	})
}

func TestTickHeadEqualsSegmentHeadRecordsLandedDespiteLaterBranchErrorOrPause(t *testing.T) {
	t.Run("later check credential error keeps landed segment", func(t *testing.T) {
		env := newUnknownLandingEnv(t)
		gh := newUnknownLandingGitHub(env.gh)
		env.svc.githubClient = gh
		env.svc.stagesHook = checkLifecycleStages{}
		baseTime := env.clk.Now().UTC()
		env.gh.setBranch("main", "head-1")
		env.seedLandingTarget(t, "main", "base-0", func(row *targetRow) { row.NextBase = "head-2" })
		seg1 := env.seedLandingSegment(t, "main", "train/main/1", "base-0", "head-1", "passed", nil, baseTime.Add(-10*time.Second))
		seg2 := env.seedLandingSegment(t, "main", "train/main/2", "head-1", "head-2", "checking", nil, baseTime)
		gh.setRequiredErr(&github.Error{Kind: github.Auth, Status: 401, Message: "bad credentials"})

		err := env.svc.TickNow(context.Background(), "main")
		if err == nil {
			t.Fatal("TickNow = nil, want auth problem from check polling")
		}
		doc := unknownLandingRequireProblem(t, err, http.StatusBadGateway, "auth-error")
		if doc.Type != "urn:merge-train:auth-error" {
			t.Errorf("problem type = %q, want urn:merge-train:auth-error", doc.Type)
		}
		if got := env.loadSegment(seg1.ID); got.State != "landed" || got.Ended == nil {
			t.Errorf("first segment = state %q ended %v, want landed", got.State, got.Ended)
		}
		if got := env.loadSegment(seg2.ID); got.State != "checking" {
			t.Errorf("second segment = state %q, want checking", got.State)
		}
		target := env.loadTarget("main")
		if target.TargetHead != "head-1" || target.LastLandedHead != "head-1" {
			t.Errorf("target = %+v, want head-1 baseline", target)
		}
		events := env.events("main")
		if len(events) != 1 || events[0].Type != "segment_landed" || events[0].SegmentID != seg1.ID {
			t.Errorf("events = %+v, want one segment_landed", events)
		}
		unknownLandingWaitIdle(t, env)
	})

	t.Run("paused target still records landed segment", func(t *testing.T) {
		env := newUnknownLandingEnv(t)
		baseTime := env.clk.Now().UTC()
		pausedAt := baseTime.Add(-time.Minute)
		env.gh.setBranch("main", "head-1")
		env.seedLandingTarget(t, "main", "base-0", func(row *targetRow) {
			row.NextBase = "head-1"
			row.Paused = true
			row.PausedSince = &pausedAt
			row.PausedReason = "maintenance"
		})
		seg := env.seedLandingSegment(t, "main", "train/main/1", "base-0", "head-1", "passed", nil, baseTime)
		unknownLandingSeedIntent(t, env, seg, baseTime.Add(-time.Second))
		unknownLandingTickOK(t, env, "main")
		if got := env.loadSegment(seg.ID); got.State != "landed" || got.Ended == nil {
			t.Errorf("segment = state %q ended %v, want landed", got.State, got.Ended)
		}
		target := env.loadTarget("main")
		if target.TargetHead != "head-1" || target.LastLandedHead != "head-1" {
			t.Errorf("target = %+v, want landed head-1", target)
		}
		events := env.events("main")
		if len(events) != 1 || events[0].Type != "segment_landed" {
			t.Errorf("events = %+v, want one segment_landed", events)
		}
		lands := unknownLandingLandRows(t, env, "main")
		if len(lands) != 1 || lands[0].Status != string(actionDone) {
			t.Errorf("land actions = %+v, want pending intent done", lands)
		}
		unknownLandingWaitIdle(t, env)
	})

	t.Run("judged landing releases reservation and wakes cleanup", func(t *testing.T) {
		env := newUnknownLandingEnv(t)
		gh := newUnknownLandingGitHub(env.gh)
		env.svc.githubClient = gh
		baseTime := env.clk.Now().UTC()
		max := 5
		arb := newArbiter(nil, &max)
		act := newActionExecutor(env.svc)
		env.svc.arb = arb
		env.svc.act = act
		env.svc.tickExtension = newPipelineDeps(env.svc, arb, act)
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), tickTestTimeout)
			defer cancel()
			_ = act.Stop(ctx)
		})
		pr := 712
		env.gh.setBranch("main", "head-1")
		env.seedLandingTarget(t, "main", "base-0", func(row *targetRow) { row.NextBase = "head-1" })
		seg := env.seedLandingSegment(t, "main", "train/main/1", "base-0", "head-1", "passed", &pr, baseTime)
		arb.Submit(segmentCandidate{
			Target: "main", SegmentID: int(seg.ID), Kind: "segment", AcceptedAt: baseTime,
			Pools: map[string]int{"hosted": 1},
		})
		if grants := arb.Admit(baseTime); len(grants) != 1 {
			t.Fatalf("grants = %+v, want one reservation", grants)
		}
		unknownLandingTickOK(t, env, "main")
		arb.mu.Lock()
		_, reserved := arb.reservations[arbiterReservationKey{Target: "main", SegmentID: int(seg.ID), Pool: "hosted"}]
		arb.mu.Unlock()
		if reserved {
			t.Error("reservation still held after judged landing")
		}
		ctx, cancel := context.WithTimeout(context.Background(), tickTestTimeout)
		defer cancel()
		if err := act.WaitIdle(ctx); err != nil {
			t.Fatalf("WaitIdle: %v", err)
		}
		if closed := gh.closedCheckRequests(); len(closed) != 1 || closed[0] != pr {
			t.Errorf("closed check requests = %v, want [%d]", closed, pr)
		}
		if deleted := gh.deletedBranchCalls(); len(deleted) != 1 || deleted[0] != seg.Branch {
			t.Errorf("deleted branches = %v, want [%s]", deleted, seg.Branch)
		}
	})
}

func TestTickUnknownLandingLostResponseThenExternal(t *testing.T) {
	t.Run("diverged conflict keeps intent then fails unconfirmed and voids", func(t *testing.T) {
		env := newUnknownLandingEnv(t)
		env.gh.setBranch("main", "base-0")
		env.seedLandingTarget(t, "main", "base-0", nil)
		seg := env.seedLandingSegment(t, "main", "train/main/1", "base-0", "head-1", "passed", nil, env.clk.Now())
		env.gh.setUpdateFn(func(ctx context.Context, branch, sha string) error {
			return &github.Error{Kind: github.Conflict, Status: 422, Message: "Update is not a fast forward", CurrentHead: "external", MayHaveSucceeded: true}
		})
		unknownLandingTickOK(t, env, "main")
		if pending := unknownLandingPendingLandRows(t, env, "main"); len(pending) != 1 {
			t.Fatalf("land actions after unknown conflict = %+v, want one pending", unknownLandingLandRows(t, env, "main"))
		}
		if got := env.loadSegment(seg.ID); got.State != "passed" {
			t.Fatalf("segment after unknown conflict = %q, want passed", got.State)
		}
		if events := env.events("main"); len(events) != 0 {
			t.Fatalf("events after unknown conflict = %+v, want none", events)
		}

		env.gh.setBranch("main", "external")
		env.gh.setCompareFn(func(_ context.Context, base, head string) (github.CommitRelation, error) {
			return github.CommitDiverged, nil
		})
		unknownLandingTickOK(t, env, "main")
		if attempts := env.gh.updateAttempts(); len(attempts) != 1 {
			t.Errorf("UpdateRef attempts = %d, want 1", len(attempts))
		}
		if got := env.loadSegment(seg.ID); got.State != "voided" || got.Ended == nil {
			t.Errorf("segment = state %q ended %v, want voided", got.State, got.Ended)
		}
		lands := unknownLandingLandRows(t, env, "main")
		if len(lands) != 1 || lands[0].Status != string(actionFailed) {
			t.Fatalf("land actions = %+v, want one failed", lands)
		}
		if res := decodeActionResult(lands[0].Result); res.ErrorKind != "unconfirmed" {
			t.Errorf("result = %+v, want unconfirmed", res)
		}
		events := env.events("main")
		if len(events) != 2 || events[0].Type != "segment_voided" || events[1].Type != "target_changed_externally" {
			t.Fatalf("events = %+v, want segment_voided then target_changed_externally", events)
		}
		if events[0].Reason != "target_changed" {
			t.Errorf("void reason = %q, want target_changed", events[0].Reason)
		}
		changed := events[1]
		if changed.PreviousHead != "base-0" || changed.NewHead != "external" {
			t.Errorf("external event = %+v, want previous base-0 new external", changed)
		}
		if len(changed.VoidedSegments) != 1 || changed.VoidedSegments[0] != seg.ID {
			t.Errorf("voided_segments = %v, want [%d]", changed.VoidedSegments, seg.ID)
		}
		target := env.loadTarget("main")
		if target.TargetHead != "external" || target.LastLandedHead != "external" || target.NextBase != "external" {
			t.Errorf("target = %+v, want external", target)
		}
	})

	t.Run("head containing segment head records landed then external in order", func(t *testing.T) {
		env := newUnknownLandingEnv(t)
		baseTime := env.clk.Now().UTC()
		env.gh.setBranch("main", "base-0")
		env.seedLandingTarget(t, "main", "base-0", func(row *targetRow) { row.NextBase = "head-2" })
		seg1 := env.seedLandingSegment(t, "main", "train/main/1", "base-0", "head-1", "passed", nil, baseTime.Add(-30*time.Second))
		seg2 := env.seedLandingSegment(t, "main", "train/main/2", "head-1", "head-2", "passed", nil, baseTime)
		unknownLandingSeedIntent(t, env, seg1, baseTime.Add(-10*time.Second))

		env.gh.setBranch("main", "external")
		env.gh.setCompareFn(func(_ context.Context, base, head string) (github.CommitRelation, error) {
			if base == "head-1" && head == "external" {
				return github.CommitAhead, nil
			}
			return github.CommitDiverged, nil
		})
		unknownLandingTickOK(t, env, "main")
		if attempts := env.gh.updateAttempts(); len(attempts) != 0 {
			t.Errorf("UpdateRef attempts = %v, want none", attempts)
		}
		if got := env.loadSegment(seg1.ID); got.State != "landed" || got.Ended == nil {
			t.Errorf("seg1 = state %q ended %v, want landed", got.State, got.Ended)
		}
		if got := env.loadSegment(seg2.ID); got.State != "voided" || got.Ended == nil {
			t.Errorf("seg2 = state %q ended %v, want voided", got.State, got.Ended)
		}
		events := env.events("main")
		wantTypes := []string{"segment_landed", "segment_voided", "target_changed_externally"}
		if len(events) != len(wantTypes) {
			t.Fatalf("events = %+v, want %v", events, wantTypes)
		}
		for i, want := range wantTypes {
			if events[i].Type != want || !events[i].At.Equal(baseTime) {
				t.Errorf("event %d = %+v, want %s at %v", i, events[i], want, baseTime)
			}
		}
		changed := events[2]
		if changed.PreviousHead != "head-1" || changed.NewHead != "external" {
			t.Errorf("external event = %+v, want previous head-1 new external", changed)
		}
		if len(changed.VoidedSegments) != 1 || changed.VoidedSegments[0] != seg2.ID {
			t.Errorf("voided_segments = %v, want [%d] excluding landed segment", changed.VoidedSegments, seg2.ID)
		}
		lands := unknownLandingLandRows(t, env, "main")
		if len(lands) != 1 || lands[0].Status != string(actionDone) {
			t.Fatalf("land actions = %+v, want one done", lands)
		}
		unknownLandingWaitIdle(t, env)
	})

	t.Run("unknown conflict then compare ahead records landed then external", func(t *testing.T) {
		env := newUnknownLandingEnv(t)
		baseTime := env.clk.Now().UTC()
		env.gh.setBranch("main", "base-0")
		env.seedLandingTarget(t, "main", "base-0", func(row *targetRow) { row.NextBase = "head-2" })
		seg1 := env.seedLandingSegment(t, "main", "train/main/1", "base-0", "head-1", "passed", nil, baseTime.Add(-30*time.Second))
		seg2 := env.seedLandingSegment(t, "main", "train/main/2", "head-1", "head-2", "passed", nil, baseTime)
		env.gh.setUpdateFn(func(ctx context.Context, branch, sha string) error {
			return &github.Error{Kind: github.Conflict, Status: 422, Message: "Update is not a fast forward", CurrentHead: "external", MayHaveSucceeded: true}
		})
		unknownLandingTickOK(t, env, "main")
		if pending := unknownLandingPendingLandRows(t, env, "main"); len(pending) != 1 {
			t.Fatalf("land actions after unknown conflict = %+v, want one pending", unknownLandingLandRows(t, env, "main"))
		}
		if events := env.events("main"); len(events) != 0 {
			t.Fatalf("events after unknown conflict = %+v, want none", events)
		}

		env.gh.setBranch("main", "external")
		env.gh.setCompareFn(func(_ context.Context, base, head string) (github.CommitRelation, error) {
			if base == "head-1" && head == "external" {
				return github.CommitAhead, nil
			}
			return github.CommitDiverged, nil
		})
		unknownLandingTickOK(t, env, "main")
		if got := env.loadSegment(seg1.ID); got.State != "landed" || got.Ended == nil {
			t.Errorf("seg1 = state %q ended %v, want landed", got.State, got.Ended)
		}
		if got := env.loadSegment(seg2.ID); got.State != "voided" || got.Ended == nil {
			t.Errorf("seg2 = state %q ended %v, want voided", got.State, got.Ended)
		}
		events := env.events("main")
		wantTypes := []string{"segment_landed", "segment_voided", "target_changed_externally"}
		if len(events) != len(wantTypes) {
			t.Fatalf("events = %+v, want %v", events, wantTypes)
		}
		for i, want := range wantTypes {
			if events[i].Type != want {
				t.Errorf("event %d = %+v, want %s", i, events[i], want)
			}
		}
		changed := events[2]
		if changed.PreviousHead != "head-1" || changed.NewHead != "external" {
			t.Errorf("external event = %+v, want previous head-1 new external", changed)
		}
		if len(changed.VoidedSegments) != 1 || changed.VoidedSegments[0] != seg2.ID {
			t.Errorf("voided_segments = %v, want [%d]", changed.VoidedSegments, seg2.ID)
		}
		lands := unknownLandingLandRows(t, env, "main")
		if len(lands) != 1 || lands[0].Status != string(actionDone) {
			t.Fatalf("land actions = %+v, want one done", lands)
		}
		unknownLandingWaitIdle(t, env)
	})
}

func TestTickUnknownLandingAncestryUndeterminedWait(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*unknownLandingEnv)
	}{
		{
			name: "ancestor",
			setup: func(env *unknownLandingEnv) {
				env.gh.setCompareFn(func(_ context.Context, base, head string) (github.CommitRelation, error) {
					return github.CommitBehind, nil
				})
			},
		},
		{
			name: "undeterminable",
			setup: func(env *unknownLandingEnv) {
				env.gh.setCompareFn(func(_ context.Context, base, head string) (github.CommitRelation, error) {
					return "", errors.New("compare unavailable")
				})
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newUnknownLandingEnv(t)
			logs := &tickTestLogWriter{}
			env.svc.logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
			baseTime := env.clk.Now().UTC()
			env.gh.setBranch("main", "base-0")
			env.seedLandingTarget(t, "main", "base-0", nil)
			seg := env.seedLandingSegment(t, "main", "train/main/1", "base-0", "head-1", "passed", nil, baseTime)
			unknownLandingSeedIntent(t, env, seg, baseTime.Add(-10*time.Second))
			env.gh.setBranch("main", "other-head")
			tc.setup(env)

			unknownLandingTickOK(t, env, "main")
			if got := env.loadSegment(seg.ID); got.State != "passed" || got.Ended != nil {
				t.Errorf("segment before wait = state %q ended %v, want passed", got.State, got.Ended)
			}
			if events := env.events("main"); len(events) != 0 {
				t.Errorf("events before wait = %+v, want none", events)
			}
			if pending := unknownLandingPendingLandRows(t, env, "main"); len(pending) != 1 {
				t.Errorf("pending before wait = %+v, want one", pending)
			}
			if target := env.loadTarget("main"); target.TargetHead != "base-0" || target.LastLandedHead != "base-0" {
				t.Errorf("target before wait = %+v, want unchanged base-0", target)
			}
			if !strings.Contains(logs.String(), "could not be confirmed") {
				t.Errorf("warn log = %q, want confirmation warning", logs.String())
			}

			env.clk.Advance(40 * time.Second)
			unknownLandingTickOK(t, env, "main")
			if got := env.loadSegment(seg.ID); got.State != "voided" || got.Ended == nil {
				t.Errorf("segment after wait = state %q ended %v, want voided", got.State, got.Ended)
			}
			lands := unknownLandingLandRows(t, env, "main")
			if len(lands) != 1 || lands[0].Status != string(actionFailed) {
				t.Fatalf("land actions = %+v, want one failed", lands)
			}
			if res := decodeActionResult(lands[0].Result); res.ErrorKind != "unconfirmed" {
				t.Errorf("result = %+v, want unconfirmed", res)
			}
			events := env.events("main")
			if len(events) != 2 || events[0].Type != "segment_voided" || events[1].Type != "target_changed_externally" {
				t.Fatalf("events = %+v, want voided then external", events)
			}
			target := env.loadTarget("main")
			if target.TargetHead != "other-head" || target.LastLandedHead != "other-head" || target.NextBase != "other-head" {
				t.Errorf("target after wait = %+v, want other-head", target)
			}
		})
	}
}

func TestTickUnknownLandingBranchChangedDeferred(t *testing.T) {
	cases := []struct {
		name  string
		setup func(env *unknownLandingEnv, seg1, seg2 segmentRow)
	}{
		{
			name: "changed",
			setup: func(env *unknownLandingEnv, seg1, seg2 segmentRow) {
				env.gh.setBranch(seg1.Branch, "changed-1")
				env.gh.setBranch(seg2.Branch, "changed-2")
			},
		},
		{
			name: "deleted",
			setup: func(env *unknownLandingEnv, seg1, seg2 segmentRow) {
				env.gh.removeBranch(seg1.Branch)
				env.gh.removeBranch(seg2.Branch)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newUnknownLandingEnv(t)
			baseTime := env.clk.Now().UTC()
			env.gh.setBranch("main", "base-0")
			env.seedLandingTarget(t, "main", "base-0", func(row *targetRow) { row.NextBase = "head-2" })
			seg1 := env.seedLandingSegment(t, "main", "train/main/1", "base-0", "head-1", "passed", nil, baseTime.Add(-30*time.Second))
			seg2 := env.seedLandingSegment(t, "main", "train/main/2", "head-1", "head-2", "passed", nil, baseTime.Add(-20*time.Second))
			originalUnknownAt := baseTime.Add(-10 * time.Second)
			intentID := unknownLandingSeedIntent(t, env, seg1, originalUnknownAt)
			tc.setup(env, seg1, seg2)

			unknownLandingTickOK(t, env, "main")
			if attempts := env.gh.updateAttempts(); len(attempts) != 0 {
				t.Errorf("UpdateRef attempts before wait = %+v, want none", attempts)
			}
			if got := env.loadSegment(seg1.ID); got.State != "passed" || got.Ended != nil {
				t.Errorf("seg1 before wait = state %q ended %v, want passed", got.State, got.Ended)
			}
			if got := env.loadSegment(seg2.ID); got.State != "voided" || got.Ended == nil {
				t.Errorf("seg2 before wait = state %q ended %v, want voided", got.State, got.Ended)
			}
			events := env.events("main")
			if len(events) != 1 || events[0].Type != "segment_voided" || events[0].SegmentID != seg2.ID || events[0].Reason != "branch_changed" {
				t.Errorf("events before wait = %+v, want only seg2 branch_changed", events)
			}
			row := env.loadAction(intentID)
			if row.Status != string(actionPending) {
				t.Errorf("intent status before wait = %q, want pending", row.Status)
			}
			if res := decodeActionResult(row.Result); res.UnknownAt == nil || !res.UnknownAt.Equal(originalUnknownAt) {
				t.Errorf("unknown_at before wait = %v, want unchanged %v", res.UnknownAt, originalUnknownAt)
			}

			env.clk.Advance(40 * time.Second)
			unknownLandingTickOK(t, env, "main")
			if got := env.loadSegment(seg1.ID); got.State != "voided" || got.Ended == nil {
				t.Errorf("seg1 after wait = state %q ended %v, want voided", got.State, got.Ended)
			}
			events = env.events("main")
			if len(events) != 2 || events[1].Type != "segment_voided" || events[1].SegmentID != seg1.ID || events[1].Reason != "branch_changed" {
				t.Errorf("events after wait = %+v, want seg1 branch_changed", events)
			}
			if attempts := env.gh.updateAttempts(); len(attempts) != 0 {
				t.Errorf("UpdateRef attempts after wait = %+v, want none", attempts)
			}
			row = env.loadAction(intentID)
			if row.Status != string(actionFailed) {
				t.Errorf("intent status after wait = %q, want failed", row.Status)
			}
			if res := decodeActionResult(row.Result); res.ErrorKind != "unconfirmed" {
				t.Errorf("result after wait = %+v, want unconfirmed", res)
			}
		})
	}
}

func TestTickReadStartTimeUsedForWaitPeriod(t *testing.T) {
	env := newUnknownLandingEnv(t)
	baseTime := env.clk.Now().UTC()
	env.gh.setBranch("main", "base-0")
	env.seedLandingTarget(t, "main", "base-0", nil)
	seg := env.seedLandingSegment(t, "main", "train/main/1", "base-0", "head-1", "passed", nil, baseTime)
	unknownLandingSeedIntent(t, env, seg, baseTime.Add(-30*time.Second))
	var once sync.Once
	env.gh.setBranchHook(func(ctx context.Context, branch string) (string, error, bool) {
		if branch == "main" {
			once.Do(func() { env.clk.Advance(20 * time.Second) })
		}
		return "", nil, false
	})
	env.gh.setUpdateFn(func(ctx context.Context, branch, sha string) error {
		return &github.Error{Kind: github.GitHub, Status: 502, Message: "lost response", MayHaveSucceeded: true}
	})
	unknownLandingTickOK(t, env, "main")
	lands := unknownLandingLandRows(t, env, "main")
	if len(lands) != 1 || lands[0].Status != string(actionPending) {
		t.Fatalf("land actions = %+v, want one pending intent", lands)
	}
	res := decodeActionResult(lands[0].Result)
	if res.ErrorKind == "unconfirmed" {
		t.Errorf("result = %+v, want not unconfirmed", res)
	}
	if res.UnknownAt == nil || !res.UnknownAt.Equal(baseTime.Add(20*time.Second)) {
		t.Errorf("unknown_at = %v, want latest attempt start %v", res.UnknownAt, baseTime.Add(20*time.Second))
	}
}

func TestLandingReusedIntentWritesUnknownAtBeforeRemote(t *testing.T) {
	env := newUnknownLandingEnv(t)
	baseTime := env.clk.Now().UTC()
	env.gh.setBranch("main", "base-0")
	env.seedLandingTarget(t, "main", "base-0", nil)
	seg := env.seedLandingSegment(t, "main", "train/main/1", "base-0", "head-1", "passed", nil, baseTime)

	var (
		mu              sync.Mutex
		attempts        int
		secondUnknownAt *time.Time
		secondStatus    string
		secondResultErr error
		secondIntentID  int64
		secondRows      int
	)
	env.gh.setUpdateFn(func(ctx context.Context, branch, sha string) error {
		mu.Lock()
		attempts++
		attempt := attempts
		mu.Unlock()
		if attempt == 1 {
			return &github.Error{Kind: github.GitHub, Status: 502, Message: "bad gateway", MayHaveSucceeded: true}
		}
		rows, err := listLandActions(env.svc.store, env.db, env.repo, "main")
		if err != nil {
			mu.Lock()
			secondResultErr = err
			mu.Unlock()
			return &github.Error{Kind: github.GitHub, Status: 502, Message: "bad gateway", MayHaveSucceeded: true}
		}
		var pending []actionRow
		for _, row := range rows {
			if row.Status == string(actionPending) {
				pending = append(pending, row)
			}
		}
		mu.Lock()
		secondRows = len(pending)
		if len(pending) == 1 {
			secondIntentID = pending[0].ID
			res := storedActionResult(pending[0].Result)
			secondStatus = pending[0].Status
			secondUnknownAt = res.UnknownAt
		}
		mu.Unlock()
		return &github.Error{Kind: github.GitHub, Status: 502, Message: "bad gateway", MayHaveSucceeded: true}
	})

	unknownLandingTickOK(t, env, "main")
	env.clk.Advance(20 * time.Second)
	unknownLandingTickOK(t, env, "main")

	mu.Lock()
	defer mu.Unlock()
	if secondResultErr != nil {
		t.Fatalf("reading actions during second UpdateRef: %v", secondResultErr)
	}
	if attempts != 2 {
		t.Errorf("UpdateRef attempts = %d, want 2", attempts)
	}
	if secondRows != 1 {
		t.Fatalf("pending land actions during second UpdateRef = %d, want 1", secondRows)
	}
	if secondStatus != string(actionPending) {
		t.Errorf("intent status during second UpdateRef = %q, want pending", secondStatus)
	}
	wantStarted := baseTime.Add(20 * time.Second)
	if secondUnknownAt == nil || !secondUnknownAt.Equal(wantStarted) {
		t.Errorf("unknown_at during second UpdateRef = %v, want this attempt start %v", secondUnknownAt, wantStarted)
	}
	if secondIntentID <= 0 {
		t.Errorf("reused intent id = %d, want positive", secondIntentID)
	}
	after := env.loadAction(secondIntentID)
	if after.ID != secondIntentID {
		t.Errorf("stored intent id = %d, want %d", after.ID, secondIntentID)
	}
	if res := decodeActionResult(after.Result); res.UnknownAt == nil || !res.UnknownAt.Equal(wantStarted) {
		t.Errorf("stored unknown_at after second attempt = %v, want %v", res.UnknownAt, wantStarted)
	}
	if got := env.loadSegment(seg.ID); got.State != "passed" || got.Ended != nil {
		t.Errorf("segment = state %q ended %v, want passed", got.State, got.Ended)
	}
}

func TestTickUnknownLandingPausedAfterWaitThenResume(t *testing.T) {
	env := newUnknownLandingEnv(t)
	baseTime := env.clk.Now().UTC()
	pausedAt := baseTime.Add(-time.Minute)
	env.gh.setBranch("main", "base-0")
	env.seedLandingTarget(t, "main", "base-0", func(row *targetRow) {
		row.Paused = true
		row.PausedSince = &pausedAt
		row.PausedReason = "maintenance"
	})
	seg := env.seedLandingSegment(t, "main", "train/main/1", "base-0", "head-1", "passed", nil, baseTime)
	unknownLandingSeedIntent(t, env, seg, baseTime.Add(-50*time.Second))
	unknownLandingTickOK(t, env, "main")
	if attempts := env.gh.updateAttempts(); len(attempts) != 0 {
		t.Errorf("UpdateRef attempts while paused = %+v, want none", attempts)
	}
	lands := unknownLandingLandRows(t, env, "main")
	if len(lands) != 1 || lands[0].Status != string(actionFailed) {
		t.Fatalf("land actions after wait = %+v, want failed unconfirmed", lands)
	}
	if res := decodeActionResult(lands[0].Result); res.ErrorKind != "unconfirmed" {
		t.Errorf("result = %+v, want unconfirmed", res)
	}
	if got := env.loadSegment(seg.ID); got.State != "passed" {
		t.Fatalf("segment while paused = %q, want passed", got.State)
	}

	target := env.loadTarget("main")
	target.Paused = false
	target.PausedSince = nil
	target.PausedReason = ""
	if err := env.svc.store.updateTarget(env.db, target); err != nil {
		t.Fatalf("resuming target: %v", err)
	}
	unknownLandingTickOK(t, env, "main")
	if got := env.loadSegment(seg.ID); got.State != "landed" {
		t.Errorf("segment after resume = %q, want landed", got.State)
	}
	if attempts := env.gh.updateAttempts(); len(attempts) != 1 || attempts[0].SHA != "head-1" {
		t.Errorf("UpdateRef attempts after resume = %+v, want one head-1", attempts)
	}
	lands = unknownLandingLandRows(t, env, "main")
	if len(lands) != 2 || lands[1].Status != string(actionDone) {
		t.Errorf("land actions after resume = %+v, want failed then done", lands)
	}
	unknownLandingWaitIdle(t, env)
}

// TestTickUnknownLandingAncestryFallsBackToCompare covers the non-git fallback
// case of the reference ancestry preference test.
func TestTickUnknownLandingAncestryFallsBackToCompare(t *testing.T) {
	env := newUnknownLandingEnv(t)
	baseTime := env.clk.Now().UTC()
	env.gh.setBranch("main", "base-0")
	env.seedLandingTarget(t, "main", "base-0", nil)
	seg := env.seedLandingSegment(t, "main", "train/main/1", "base-0", "head-1", "passed", nil, baseTime)
	unknownLandingSeedIntent(t, env, seg, baseTime.Add(-10*time.Second))
	env.gh.setBranch("main", "observed")
	env.gh.setCompareFn(func(_ context.Context, base, head string) (github.CommitRelation, error) {
		return github.CommitDiverged, nil
	})
	unknownLandingTickOK(t, env, "main")
	if calls := env.gh.compareCount(); calls != 1 {
		t.Errorf("CompareCommits calls = %d, want 1", calls)
	}
	if got := env.loadSegment(seg.ID); got.State != "voided" {
		t.Errorf("segment = %q, want voided", got.State)
	}
}

func TestTickAncestryRunsOutsideWriteTransaction(t *testing.T) {
	t.Run("blocked compare does not block another target cancel", func(t *testing.T) {
		env := newUnknownLandingEnv(t)
		baseTime := env.clk.Now().UTC()
		env.gh.setBranch("main", "base-0")
		env.seedLandingTarget(t, "main", "base-0", nil)
		seg := env.seedLandingSegment(t, "main", "train/main/1", "base-0", "head-1", "passed", nil, baseTime)
		unknownLandingSeedIntent(t, env, seg, baseTime.Add(-10*time.Second))
		env.gh.setBranch("main", "other-head")

		env.seedLandingTarget(t, "integ/other", "other-base", nil)
		otherSeg := env.seedLandingSegment(t, "integ/other", "train/integ/other/1", "other-base", "other-head", "accepted", nil, baseTime)

		entered := make(chan struct{})
		release := make(chan struct{})
		var releaseOnce sync.Once
		releaseCompare := func() { releaseOnce.Do(func() { close(release) }) }
		defer releaseCompare()
		var enterOnce sync.Once
		env.gh.setCompareFn(func(_ context.Context, base, head string) (github.CommitRelation, error) {
			enterOnce.Do(func() { close(entered) })
			<-release
			return github.CommitDiverged, nil
		})

		tickDone := make(chan error, 1)
		go func() { tickDone <- env.svc.TickNow(context.Background(), "main") }()
		select {
		case <-entered:
		case <-time.After(tickTestTimeout):
			t.Fatal("timed out waiting for CompareCommits to start")
		}

		type cancelResult struct {
			resp CancelResponse
			err  error
		}
		cancelDone := make(chan cancelResult, 1)
		started := time.Now()
		go func() {
			resp, err := env.svc.Cancel(context.Background(), CancelRequest{ID: otherSeg.ID, Reason: "stop", RequestedBy: "tester"})
			cancelDone <- cancelResult{resp: resp, err: err}
		}()
		var result cancelResult
		select {
		case result = <-cancelDone:
		case <-time.After(2 * time.Second):
			releaseCompare()
			t.Fatal("Cancel on another target blocked while ancestry comparison was running")
		}
		if err := result.err; err != nil {
			releaseCompare()
			t.Fatalf("Cancel on another target: %v", err)
		}
		if elapsed := time.Since(started); elapsed >= 2*time.Second {
			t.Errorf("Cancel took %v, want under 2s while compare blocked", elapsed)
		}
		if len(result.resp.VoidedSegments) != 1 || result.resp.VoidedSegments[0] != otherSeg.ID {
			t.Errorf("cancel voided segments = %v, want [%d]", result.resp.VoidedSegments, otherSeg.ID)
		}
		releaseCompare()
		select {
		case err := <-tickDone:
			if err != nil {
				t.Fatalf("TickNow main: %v", err)
			}
		case <-time.After(tickTestTimeout):
			t.Fatal("timed out waiting for main tick after compare released")
		}
	})

	t.Run("clock advance during compare uses read time for observed_at and transaction time for events", func(t *testing.T) {
		env := newUnknownLandingEnv(t)
		baseTime := env.clk.Now().UTC()
		env.gh.setBranch("main", "base-0")
		env.seedLandingTarget(t, "main", "base-0", nil)
		seg := env.seedLandingSegment(t, "main", "train/main/1", "base-0", "head-1", "passed", nil, baseTime)
		unknownLandingSeedIntent(t, env, seg, baseTime.Add(-10*time.Second))
		env.gh.setBranch("main", "other-head")
		var advanceOnce sync.Once
		env.gh.setCompareFn(func(_ context.Context, base, head string) (github.CommitRelation, error) {
			advanceOnce.Do(func() { env.clk.Advance(10 * time.Second) })
			return github.CommitDiverged, nil
		})
		unknownLandingTickOK(t, env, "main")
		committed := baseTime.Add(10 * time.Second)
		events := env.events("main")
		if len(events) != 2 || events[0].Type != "segment_voided" || events[1].Type != "target_changed_externally" {
			t.Fatalf("events = %+v, want voided then target_changed_externally", events)
		}
		for i, event := range events {
			if !event.At.Equal(committed) {
				t.Errorf("event %d at = %v, want transaction time %v", i, event.At, committed)
			}
		}
		target := env.loadTarget("main")
		if target.ObservedAt == nil || !target.ObservedAt.Equal(baseTime) || !target.Updated.Equal(committed) {
			t.Errorf("target observed=%v updated=%v, want observed %v updated %v", target.ObservedAt, target.Updated, baseTime, committed)
		}
	})

	t.Run("dependency change during compare aborts round without writing", func(t *testing.T) {
		cases := []struct {
			name   string
			mutate func(t *testing.T, env *unknownLandingEnv, seg segmentRow, intentID int64, unknownAt time.Time)
		}{
			{
				name: "last landed head changed",
				mutate: func(t *testing.T, env *unknownLandingEnv, _ segmentRow, _ int64, _ time.Time) {
					t.Helper()
					target := env.loadTarget("main")
					target.LastLandedHead = "changed-head"
					if err := env.svc.store.updateTarget(env.db, target); err != nil {
						t.Fatalf("updating target dependency: %v", err)
					}
				},
			},
			{
				name: "intent unknown_at changed",
				mutate: func(t *testing.T, env *unknownLandingEnv, _ segmentRow, intentID int64, unknownAt time.Time) {
					t.Helper()
					changed := unknownAt.Add(time.Second)
					raw, err := json.Marshal(actionResult{UnknownAt: &changed})
					if err != nil {
						t.Fatalf("encoding result: %v", err)
					}
					if err := env.db.Table("train_actions").Where("id = ?", intentID).Update("result", string(raw)).Error; err != nil {
						t.Fatalf("updating intent unknown_at: %v", err)
					}
				},
			},
			{
				name: "intent id changed",
				mutate: func(t *testing.T, env *unknownLandingEnv, seg segmentRow, intentID int64, unknownAt time.Time) {
					t.Helper()
					row := env.loadAction(intentID)
					rawResult, err := json.Marshal(actionResult{UnknownAt: &unknownAt})
					if err != nil {
						t.Fatalf("encoding result: %v", err)
					}
					replacement, err := env.svc.store.insertAction(env.db, actionRow{
						Repo:    row.Repo,
						Target:  row.Target,
						Kind:    row.Kind,
						Intent:  row.Intent,
						Result:  string(rawResult),
						Status:  string(actionPending),
						Created: row.Created,
					})
					if err != nil {
						t.Fatalf("inserting replacement intent: %v", err)
					}
					if replacement == intentID {
						t.Fatalf("replacement intent id = %d, want a new row", replacement)
					}
					if err := env.db.Table("train_actions").Where("id = ?", intentID).
						Updates(map[string]any{"status": string(actionFailed), "result": `{"error_kind":"segment-ended"}`}).Error; err != nil {
						t.Fatalf("ending original intent: %v", err)
					}
				},
			},
			{
				name: "first segment head changed",
				mutate: func(t *testing.T, env *unknownLandingEnv, seg segmentRow, _ int64, _ time.Time) {
					t.Helper()
					row := env.loadSegment(seg.ID)
					row.Head = "changed-head"
					if err := env.svc.store.updateSegment(env.db, row); err != nil {
						t.Fatalf("updating segment head: %v", err)
					}
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				env := newUnknownLandingEnv(t)
				baseTime := env.clk.Now().UTC()
				env.gh.setBranch("main", "base-0")
				env.seedLandingTarget(t, "main", "base-0", nil)
				seg := env.seedLandingSegment(t, "main", "train/main/1", "base-0", "head-1", "passed", nil, baseTime)
				unknownAt := baseTime.Add(-10 * time.Second)
				intentID := unknownLandingSeedIntent(t, env, seg, unknownAt)
				env.gh.setBranch("main", "other-head")

				entered := make(chan struct{})
				release := make(chan struct{})
				var enterOnce sync.Once
				var releaseOnce sync.Once
				releaseCompare := func() { releaseOnce.Do(func() { close(release) }) }
				defer releaseCompare()
				env.gh.setCompareFn(func(_ context.Context, base, head string) (github.CommitRelation, error) {
					enterOnce.Do(func() { close(entered) })
					<-release
					return github.CommitDiverged, nil
				})

				tickDone := make(chan error, 1)
				go func() { tickDone <- env.svc.TickNow(context.Background(), "main") }()
				select {
				case <-entered:
				case <-time.After(tickTestTimeout):
					t.Fatal("timed out waiting for CompareCommits to start")
				}
				tc.mutate(t, env, seg, intentID, unknownAt)
				releaseCompare()
				select {
				case err := <-tickDone:
					if err != nil {
						t.Fatalf("TickNow: %v", err)
					}
				case <-time.After(tickTestTimeout):
					t.Fatal("timed out waiting for TickNow")
				}
				if events := env.events("main"); len(events) != 0 {
					t.Errorf("events = %+v, want none after dependency changed", events)
				}
				if got := env.loadSegment(seg.ID); got.State != "passed" || got.Ended != nil {
					t.Errorf("segment = state %q ended %v, want still passed", got.State, got.Ended)
				}
				if pending := unknownLandingPendingLandRows(t, env, "main"); len(pending) != 1 {
					t.Errorf("pending land actions = %+v, want one", pending)
				}
				if updated := env.loadTarget("main"); updated.TargetHead != "base-0" || updated.ObservedAt == nil || !updated.ObservedAt.Equal(baseTime) {
					t.Errorf("target = %+v, want no write beyond seeded dependency", updated)
				}
			})
		}
	})
}

func TestTickObservedAtKeepsLaterLandingValue(t *testing.T) {
	env := newUnknownLandingEnv(t)
	baseTime := env.clk.Now().UTC()
	env.gh.setBranch("main", "head-1")
	env.seedLandingTarget(t, "main", "base-0", func(row *targetRow) { row.NextBase = "head-1" })
	seg := env.seedLandingSegment(t, "main", "train/main/1", "base-0", "head-1", "passed", nil, baseTime.Add(-10*time.Second))
	var advanceOnce sync.Once
	env.gh.setBranchHook(func(ctx context.Context, branch string) (string, error, bool) {
		if branch == "main" {
			advanceOnce.Do(func() { env.clk.Advance(10 * time.Second) })
		}
		return "", nil, false
	})
	unknownLandingTickOK(t, env, "main")
	landedAt := baseTime.Add(10 * time.Second)
	if got := env.loadSegment(seg.ID); got.State != "landed" || got.Ended == nil || !got.Ended.Equal(landedAt) {
		t.Errorf("segment = state %q ended %v, want landed at %v", got.State, got.Ended, landedAt)
	}
	target := env.loadTarget("main")
	if target.ObservedAt == nil || !target.ObservedAt.Equal(landedAt) {
		t.Errorf("target observed_at = %v, want landing commit time %v", target.ObservedAt, landedAt)
	}
	if !target.Updated.Equal(landedAt) {
		t.Errorf("target updated = %v, want %v", target.Updated, landedAt)
	}
	events := env.events("main")
	if len(events) != 1 || events[0].Type != "segment_landed" || !events[0].At.Equal(landedAt) {
		t.Errorf("events = %+v, want one segment_landed at %v", events, landedAt)
	}
	unknownLandingWaitIdle(t, env)
}

func TestTickFailureTimeoutUsesReadStartTime(t *testing.T) {
	env := newUnknownLandingEnv(t)
	baseTime := env.clk.Now().UTC()
	env.gh.setBranch("main", "base-0")
	env.seedLandingTarget(t, "main", "base-0", nil)
	seg := env.seedLandingSegment(t, "main", "train/main/1", "base-0", "head-1", "failed", nil, baseTime.Add(-time.Hour))
	failedAt := baseTime.Add(-env.svc.cfg.FailureTimeout + time.Second)
	row := env.loadSegment(seg.ID)
	row.FailedAt = &failedAt
	if err := env.svc.store.updateSegment(env.db, row); err != nil {
		t.Fatalf("updating failed_at: %v", err)
	}
	var advanceOnce sync.Once
	env.gh.setBranchHook(func(ctx context.Context, branch string) (string, error, bool) {
		if branch != "main" {
			advanceOnce.Do(func() { env.clk.Advance(2 * time.Second) })
		}
		return "", nil, false
	})
	env.svc.tickExtension = newPipelineDeps(env.svc, env.arb, env.act)
	unknownLandingTickOK(t, env, "main")
	if got := env.loadSegment(seg.ID); got.State != "failed" || got.Ended != nil {
		t.Errorf("segment = state %q ended %v, want still failed this round", got.State, got.Ended)
	}
	if events := env.events("main"); len(events) != 0 {
		t.Errorf("events = %+v, want none this round", events)
	}
	target := env.loadTarget("main")
	if target.ObservedAt == nil || !target.ObservedAt.Equal(baseTime) {
		t.Errorf("target observed_at = %v, want read start %v", target.ObservedAt, baseTime)
	}
	if !target.Updated.Equal(baseTime.Add(2 * time.Second)) {
		t.Errorf("target updated = %v, want commit time %v", target.Updated, baseTime.Add(2*time.Second))
	}
}

func TestTickJudgmentTimeoutStopsWithinWait(t *testing.T) {
	env := newUnknownLandingEnv(t)
	baseTime := env.clk.Now().UTC()
	env.svc.judgmentTimeout = 20 * time.Millisecond
	env.gh.setBranch("main", "base-0")
	env.seedLandingTarget(t, "main", "base-0", nil)
	seg := env.seedLandingSegment(t, "main", "train/main/1", "base-0", "head-1", "passed", nil, baseTime)
	unknownLandingSeedIntent(t, env, seg, baseTime.Add(-10*time.Second))
	env.gh.setBranch("main", "other-head")
	env.gh.setCompareFn(func(ctx context.Context, base, head string) (github.CommitRelation, error) {
		<-ctx.Done()
		return "", ctx.Err()
	})
	started := time.Now()
	unknownLandingTickOK(t, env, "main")
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Errorf("tick took %v, want bounded by short judgment timeout", elapsed)
	}
	if got := env.loadSegment(seg.ID); got.State != "passed" {
		t.Errorf("segment = %q, want passed", got.State)
	}
	if events := env.events("main"); len(events) != 0 {
		t.Errorf("events = %+v, want none", events)
	}
	if pending := unknownLandingPendingLandRows(t, env, "main"); len(pending) != 1 {
		t.Errorf("pending = %+v, want one", pending)
	}
}

func TestTickEndOfRoundFinishesStaleLandIntents(t *testing.T) {
	t.Run("intent for later segment fails segment-ended", func(t *testing.T) {
		env := newUnknownLandingEnv(t)
		baseTime := env.clk.Now().UTC()
		env.gh.setBranch("main", "base-0")
		env.seedLandingTarget(t, "main", "base-0", func(row *targetRow) { row.NextBase = "head-2" })
		seg1 := env.seedLandingSegment(t, "main", "train/main/1", "base-0", "head-1", "passed", nil, baseTime)
		seg2 := env.seedLandingSegment(t, "main", "train/main/2", "head-1", "head-2", "passed", nil, baseTime)
		staleID := unknownLandingSeedIntent(t, env, seg2, baseTime.Add(-10*time.Second))
		env.gh.setUpdateFn(func(ctx context.Context, branch, sha string) error {
			return &github.Error{Kind: github.GitHub, Status: 502, Message: "lost", MayHaveSucceeded: true}
		})
		unknownLandingTickOK(t, env, "main")
		row := env.loadAction(staleID)
		if row.Status != string(actionFailed) {
			t.Fatalf("stale intent status = %q, want failed", row.Status)
		}
		if res := decodeActionResult(row.Result); res.ErrorKind != "segment-ended" {
			t.Errorf("stale result = %+v, want segment-ended", res)
		}
		if got := env.loadSegment(seg1.ID); got.State != "passed" {
			t.Errorf("seg1 = %q, want still pending after unknown push", got.State)
		}
		if pending := unknownLandingPendingLandRows(t, env, "main"); len(pending) != 1 {
			t.Errorf("pending actions = %+v, want first segment intent only", pending)
		}
	})

	t.Run("intent for landed segment finishes done", func(t *testing.T) {
		env := newUnknownLandingEnv(t)
		baseTime := env.clk.Now().UTC()
		env.gh.setBranch("main", "base-0")
		env.seedLandingTarget(t, "main", "base-0", nil)
		ended := baseTime.Add(-time.Second)
		landedSeg := segmentRow{
			Repo:        env.repo,
			Target:      "main",
			Branch:      "train/main/old",
			Kind:        "segment",
			Base:        "base-0",
			Head:        "old-head",
			RequestedBy: "tester",
			State:       "landed",
			AcceptedAt:  baseTime.Add(-time.Minute),
			Ended:       &ended,
		}
		if err := env.svc.store.insertSegment(env.db, &landedSeg); err != nil {
			t.Fatalf("inserting landed segment: %v", err)
		}
		id := landingSeedLandActionRaw(t, env.tickTestEnv, "main", landedSeg.ID, landedSeg.Branch, landedSeg.Base, landedSeg.Head, landedSeg.Head, string(actionPending), baseTime.Add(-time.Minute), nil)
		unknownLandingTickOK(t, env, "main")
		row := env.loadAction(id)
		if row.Status != string(actionDone) {
			t.Fatalf("landed stale intent status = %q, want done", row.Status)
		}
		if res := decodeActionResult(row.Result); res.HeadSHA != "old-head" {
			t.Errorf("result = %+v, want head_sha old-head", res)
		}
	})

	t.Run("unparseable pending land intent fails segment ended", func(t *testing.T) {
		env := newUnknownLandingEnv(t)
		env.gh.setBranch("main", "base-0")
		env.seedLandingTarget(t, "main", "base-0", nil)
		id := env.seedAction("main", actionKindLand, "{not-json", string(actionPending), "", env.clk.Now().Add(-time.Minute))
		unknownLandingTickOK(t, env, "main")
		row := env.loadAction(id)
		if row.Status != string(actionFailed) {
			t.Fatalf("unparseable land intent status = %q, want failed", row.Status)
		}
		if res := decodeActionResult(row.Result); res.ErrorKind != "segment-ended" {
			t.Errorf("unparseable land result = %+v, want segment-ended", res)
		}
	})
}

func TestTickVoidEndsPendingLandIntent(t *testing.T) {
	t.Run("target branch missing ends unknown landing intent", func(t *testing.T) {
		env := newUnknownLandingEnv(t)
		baseTime := env.clk.Now().UTC()
		env.gh.setBranch("main", "base-0")
		env.seedLandingTarget(t, "main", "base-0", nil)
		seg := env.seedLandingSegment(t, "main", "train/main/1", "base-0", "head-1", "passed", nil, baseTime)
		actionID := unknownLandingSeedIntent(t, env, seg, baseTime.Add(-10*time.Second))
		env.gh.removeBranch("main")
		unknownLandingTickOK(t, env, "main")
		if got := env.loadSegment(seg.ID); got.State != "voided" || got.Ended == nil {
			t.Errorf("segment = state %q ended %v, want voided", got.State, got.Ended)
		}
		row := env.loadAction(actionID)
		if row.Status != string(actionFailed) {
			t.Fatalf("land intent status = %q, want failed", row.Status)
		}
		if res := decodeActionResult(row.Result); res.ErrorKind != "segment-ended" {
			t.Errorf("land intent result = %+v, want segment-ended", res)
		}
		if attempts := env.gh.updateAttempts(); len(attempts) != 0 {
			t.Errorf("UpdateRef attempts = %+v, want none", attempts)
		}
	})

	t.Run("legacy pending intent for voided segment ends and later segment proceeds", func(t *testing.T) {
		env := newUnknownLandingEnv(t)
		baseTime := env.clk.Now().UTC()
		env.gh.setBranch("main", "head-1")
		env.seedLandingTarget(t, "main", "head-1", func(row *targetRow) { row.NextBase = "head-2" })
		ended := baseTime.Add(-time.Minute)
		seg1 := segmentRow{
			Repo:        env.repo,
			Target:      "main",
			Branch:      "train/main/1",
			Kind:        "segment",
			Base:        "base-0",
			Head:        "head-1",
			RequestedBy: "tester",
			State:       "voided",
			AcceptedAt:  baseTime.Add(-2 * time.Minute),
			Ended:       &ended,
		}
		if err := env.svc.store.insertSegment(env.db, &seg1); err != nil {
			t.Fatalf("inserting voided segment: %v", err)
		}
		env.gh.setBranch(seg1.Branch, seg1.Head)
		seg2 := env.seedLandingSegment(t, "main", "train/main/2", "head-1", "head-2", "passed", nil, baseTime.Add(-30*time.Second))
		oldID := unknownLandingSeedIntent(t, env, seg1, baseTime.Add(-10*time.Second))
		unknownLandingTickOK(t, env, "main")
		unknownLandingWaitIdle(t, env)
		row := env.loadAction(oldID)
		if row.Status != string(actionFailed) {
			t.Fatalf("old land intent status = %q, want failed", row.Status)
		}
		if res := decodeActionResult(row.Result); res.ErrorKind != "segment-ended" {
			t.Errorf("old land intent result = %+v, want segment-ended", res)
		}
		if got := env.loadSegment(seg2.ID); got.State != "landed" || got.Ended == nil {
			t.Errorf("later segment = state %q ended %v, want landed", got.State, got.Ended)
		}
		if attempts := env.gh.updateAttempts(); len(attempts) != 1 || attempts[0].SHA != "head-2" {
			t.Errorf("UpdateRef attempts = %+v, want one head-2", attempts)
		}
		events := env.events("main")
		if len(events) != 1 || events[0].Type != "segment_landed" || events[0].SegmentID != seg2.ID {
			t.Errorf("events = %+v, want one segment_landed for seg2", events)
		}
	})

	t.Run("restart with pending land verifies and pushes at most once", func(t *testing.T) {
		env := newUnknownLandingEnv(t)
		baseTime := env.clk.Now().UTC()
		env.gh.setBranch("main", "base-0")
		env.seedLandingTarget(t, "main", "base-0", func(row *targetRow) { row.NextBase = "head-1" })
		seg := env.seedLandingSegment(t, "main", "train/main/1", "base-0", "head-1", "passed", nil, baseTime)
		actionID := landingSeedPendingLandAction(t, env.tickTestEnv, seg, "main", baseTime, nil)
		if err := env.svc.Start(context.Background()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		unknownLandingWaitIdle(t, env)
		if got := env.loadSegment(seg.ID); got.State != "landed" || got.Ended == nil {
			t.Errorf("segment after restart = state %q ended %v, want landed", got.State, got.Ended)
		}
		if attempts := env.gh.updateAttempts(); len(attempts) != 1 || attempts[0].Branch != "main" || attempts[0].SHA != "head-1" {
			t.Errorf("UpdateRef attempts after restart = %+v, want exactly one main->head-1", attempts)
		}
		row := env.loadAction(actionID)
		if row.Status != string(actionDone) {
			t.Errorf("land intent status after restart = %q, want done", row.Status)
		}
		events := env.events("main")
		if len(events) != 1 || events[0].Type != "segment_landed" {
			t.Errorf("events after restart = %+v, want one segment_landed", events)
		}
	})
}

func TestUnknownLandingCancelQueuedDuringPushReturns409(t *testing.T) {
	env := newUnknownLandingEnv(t)
	baseTime := env.clk.Now().UTC()
	env.gh.setBranch("main", "base-0")
	env.seedLandingTarget(t, "main", "base-0", func(row *targetRow) { row.NextBase = "head-1" })
	seg := env.seedLandingSegment(t, "main", "train/main/1", "base-0", "head-1", "passed", nil, baseTime)

	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce sync.Once
	var releaseOnce sync.Once
	releasePush := func() { releaseOnce.Do(func() { close(release) }) }
	defer releasePush()
	env.gh.setUpdateFn(func(ctx context.Context, branch, sha string) error {
		env.gh.setBranch("main", seg.Head)
		enterOnce.Do(func() { close(entered) })
		<-release
		return &github.Error{Kind: github.GitHub, Status: 502, Message: "bad gateway", MayHaveSucceeded: true}
	})

	tickDone := make(chan error, 1)
	go func() { tickDone <- env.svc.TickNow(context.Background(), "main") }()
	select {
	case <-entered:
	case <-time.After(tickTestTimeout):
		t.Fatal("timed out waiting for UpdateRef to start")
	}

	type cancelResult struct {
		resp CancelResponse
		err  error
	}
	cancelDone := make(chan cancelResult, 1)
	go func() {
		resp, err := env.svc.Cancel(context.Background(), CancelRequest{ID: seg.ID, Reason: "stop", RequestedBy: "tester"})
		cancelDone <- cancelResult{resp: resp, err: err}
	}()
	var result cancelResult
	select {
	case result = <-cancelDone:
	case <-time.After(tickTestTimeout):
		t.Fatal("timed out waiting for Cancel")
	}
	releasePush()
	unknownLandingRequireUnknownProblem(t, result.err, seg.ID)
	if got := env.loadSegment(seg.ID); got.State != "passed" || got.Ended != nil {
		t.Fatalf("segment after refused cancel = state %q ended %v, want passed", got.State, got.Ended)
	}
	if events := env.events("main"); len(events) != 0 {
		t.Fatalf("events after refused cancel = %+v, want none", events)
	}
	select {
	case err := <-tickDone:
		if err != nil {
			t.Fatalf("TickNow during push: %v", err)
		}
	case <-time.After(tickTestTimeout):
		t.Fatal("timed out waiting for first TickNow")
	}

	unknownLandingTickOK(t, env, "main")
	unknownLandingWaitIdle(t, env)
	if got := env.loadSegment(seg.ID); got.State != "landed" || got.Ended == nil {
		t.Errorf("segment after verification = state %q ended %v, want landed", got.State, got.Ended)
	}
	events := env.events("main")
	landed := 0
	for _, event := range events {
		switch event.Type {
		case "segment_landed":
			landed++
		case "segment_voided", "target_changed_externally":
			t.Errorf("unexpected %s event: %+v", event.Type, event)
		}
	}
	if landed != 1 || len(events) != 1 {
		t.Errorf("events = %+v, want exactly one segment_landed", events)
	}
	if lands := unknownLandingLandRows(t, env, "main"); len(lands) != 1 || lands[0].Status != string(actionDone) {
		t.Errorf("land actions = %+v, want one done", lands)
	}
}

func TestUnknownLandingSyncDisconnectThenCancelReturns409(t *testing.T) {
	env := newUnknownLandingEnv(t)
	baseTime := env.clk.Now().UTC()
	env.gh.setBranch("main", "base-0")
	env.seedLandingTarget(t, "main", "base-0", func(row *targetRow) { row.NextBase = "head-1" })
	seg := env.seedLandingSegment(t, "main", "train/main/1", "base-0", "head-1", "passed", nil, baseTime)

	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce sync.Once
	var releaseOnce sync.Once
	releasePush := func() { releaseOnce.Do(func() { close(release) }) }
	defer releasePush()
	var (
		callCtxMu sync.Mutex
		pushCtx   context.Context
	)
	env.gh.setUpdateFn(func(ctx context.Context, branch, sha string) error {
		callCtxMu.Lock()
		pushCtx = ctx
		callCtxMu.Unlock()
		env.gh.setBranch("main", seg.Head)
		enterOnce.Do(func() { close(entered) })
		<-release
		return &github.Error{Kind: github.GitHub, Status: 502, Message: "bad gateway", MayHaveSucceeded: true}
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	syncDone := make(chan error, 1)
	go func() {
		_, err := env.svc.Sync(ctx, SyncRequest{Target: "main"})
		syncDone <- err
	}()
	select {
	case <-entered:
	case <-time.After(tickTestTimeout):
		t.Fatal("timed out waiting for UpdateRef to start")
	}
	cancel()
	select {
	case err := <-syncDone:
		stopTickRequireInternal500(t, "Sync disconnect", err)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Sync to return after caller disconnect")
	}
	callCtxMu.Lock()
	gotPushCtx := pushCtx
	callCtxMu.Unlock()
	if gotPushCtx == nil {
		t.Fatal("UpdateRef was not started")
	}
	if err := gotPushCtx.Err(); err != nil {
		t.Errorf("UpdateRef context error after caller disconnect = %v, want nil", err)
	}

	type cancelResult struct {
		resp CancelResponse
		err  error
	}
	cancelDone := make(chan cancelResult, 1)
	go func() {
		resp, err := env.svc.Cancel(context.Background(), CancelRequest{ID: seg.ID, Reason: "stop", RequestedBy: "tester"})
		cancelDone <- cancelResult{resp: resp, err: err}
	}()
	var result cancelResult
	select {
	case result = <-cancelDone:
	case <-time.After(tickTestTimeout):
		t.Fatal("timed out waiting for Cancel")
	}
	releasePush()
	unknownLandingRequireUnknownProblem(t, result.err, seg.ID)
	if got := env.loadSegment(seg.ID); got.State != "passed" || got.Ended != nil {
		t.Fatalf("segment after refused cancel = state %q ended %v, want passed", got.State, got.Ended)
	}

	unknownLandingTickOK(t, env, "main")
	unknownLandingWaitIdle(t, env)
	if got := env.loadSegment(seg.ID); got.State != "landed" || got.Ended == nil {
		t.Errorf("segment after verification = state %q ended %v, want landed", got.State, got.Ended)
	}
	events := env.events("main")
	landed := 0
	for _, event := range events {
		switch event.Type {
		case "segment_landed":
			landed++
		case "segment_voided", "target_changed_externally":
			t.Errorf("unexpected %s event: %+v", event.Type, event)
		}
	}
	if landed != 1 || len(events) != 1 {
		t.Errorf("events = %+v, want exactly one segment_landed", events)
	}
	if lands := unknownLandingLandRows(t, env, "main"); len(lands) != 1 || lands[0].Status != string(actionDone) {
		t.Errorf("land actions = %+v, want one done", lands)
	}
}

func TestUnknownLandingSyncServiceCancelDuringPush(t *testing.T) {
	env := newUnknownLandingEnv(t)
	capture := &stopTickLogHandler{}
	env.svc.logger = slog.New(capture)
	baseTime := env.clk.Now().UTC()
	env.gh.setBranch("main", "base-0")
	env.seedLandingTarget(t, "main", "base-0", func(row *targetRow) { row.NextBase = "head-1" })
	seg := env.seedLandingSegment(t, "main", "train/main/1", "base-0", "head-1", "passed", nil, baseTime)

	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce sync.Once
	var releaseOnce sync.Once
	releasePush := func() { releaseOnce.Do(func() { close(release) }) }
	defer releasePush()
	var (
		callCtxMu sync.Mutex
		pushCtx   context.Context
	)
	env.gh.setUpdateFn(func(ctx context.Context, branch, sha string) error {
		callCtxMu.Lock()
		pushCtx = ctx
		callCtxMu.Unlock()
		enterOnce.Do(func() { close(entered) })
		select {
		case <-ctx.Done():
			return &github.Error{Kind: github.GitHub, Status: 502, Message: "bad gateway", MayHaveSucceeded: true}
		case <-release:
			return &github.Error{Kind: github.GitHub, Status: 502, Message: "bad gateway", MayHaveSucceeded: true}
		}
	})

	syncDone := make(chan error, 1)
	go func() {
		_, err := env.svc.Sync(context.Background(), SyncRequest{Target: "main"})
		syncDone <- err
	}()
	select {
	case <-entered:
	case <-time.After(tickTestTimeout):
		t.Fatal("timed out waiting for UpdateRef to start")
	}
	env.svc.workCancel()
	callCtxMu.Lock()
	gotPushCtx := pushCtx
	callCtxMu.Unlock()
	if gotPushCtx == nil {
		t.Fatal("UpdateRef was not started")
	}
	select {
	case <-gotPushCtx.Done():
	case <-time.After(tickTestTimeout):
		t.Fatal("UpdateRef context was not canceled by service context cancel")
	}
	select {
	case err := <-syncDone:
		stopTickRequireInternal500(t, "Sync service cancel", err)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Sync to return after service context cancel")
	}
	releasePush()
	unknownLandingWaitIdle(t, env)
	records := waitForStopTickLogRecords(t, capture, "train sync interrupted by service stop", 1)
	if len(records) != 1 || records[0].level != slog.LevelInfo {
		t.Fatalf("service stop log records = %+v, want one INFO", records)
	}
	for _, rec := range capture.snapshot() {
		if rec.level == slog.LevelError {
			t.Errorf("unexpected ERROR log after service context cancel: %+v", rec)
		}
	}
	if got := env.loadSegment(seg.ID); got.State != "passed" || got.Ended != nil {
		t.Errorf("segment after service context cancel = state %q ended %v, want passed", got.State, got.Ended)
	}
	pending := unknownLandingPendingLandRows(t, env, "main")
	if len(pending) != 1 {
		t.Fatalf("land actions after service context cancel = %+v, want one pending", unknownLandingLandRows(t, env, "main"))
	}
	if res := decodeActionResult(pending[0].Result); res.UnknownAt == nil {
		t.Errorf("pending result = %+v, want unknown_at", res)
	}
}

func TestRestartReconcileThenTickRecordsLandedThenExternal(t *testing.T) {
	env := newUnknownLandingEnv(t)
	realAct := newActionExecutor(env.svc)
	baseTime := env.clk.Now().UTC()
	env.gh.setBranch("main", "base-0")
	env.seedLandingTarget(t, "main", "base-0", func(row *targetRow) { row.NextBase = "head-1" })
	seg := env.seedLandingSegment(t, "main", "train/main/1", "base-0", "head-1", "passed", nil, baseTime)
	later := segmentRow{
		Repo:        env.repo,
		Target:      "main",
		Branch:      "train/main/2",
		Kind:        "segment",
		Base:        "head-1",
		Head:        "head-2",
		RequestedBy: "tester",
		State:       "passed",
		AcceptedAt:  baseTime.Add(-30 * time.Second),
	}
	if err := env.svc.store.insertSegment(env.db, &later); err != nil {
		t.Fatalf("inserting later segment: %v", err)
	}
	env.gh.setBranch(later.Branch, later.Head)
	actionID := unknownLandingSeedIntent(t, env, seg, baseTime.Add(-10*time.Second))
	env.gh.setBranch("main", "external")
	env.gh.setCompareFn(func(_ context.Context, base, head string) (github.CommitRelation, error) {
		if base == "head-1" && head == "external" {
			return github.CommitAhead, nil
		}
		return github.CommitDiverged, nil
	})
	if err := realAct.ReconcilePending(context.Background()); err != nil {
		t.Fatalf("ReconcilePending: %v", err)
	}
	if row := env.loadAction(actionID); row.Status != string(actionPending) {
		t.Fatalf("land intent status after reconcile = %q, want pending", row.Status)
	}
	unknownLandingTickOK(t, env, "main")
	unknownLandingWaitIdle(t, env)
	events := env.events("main")
	wantTypes := []string{"segment_landed", "segment_voided", "target_changed_externally"}
	if len(events) != len(wantTypes) {
		t.Fatalf("events = %+v, want %v", events, wantTypes)
	}
	for i, want := range wantTypes {
		if events[i].Type != want {
			t.Errorf("event %d = %+v, want %s", i, events[i], want)
		}
	}
	if events[1].SegmentID != later.ID {
		t.Errorf("voided segment = %d, want later segment %d", events[1].SegmentID, later.ID)
	}
	if got := env.loadSegment(seg.ID); got.State != "landed" {
		t.Errorf("landed segment = %q, want landed", got.State)
	}
	if got := env.loadSegment(later.ID); got.State != "voided" {
		t.Errorf("later segment = %q, want voided", got.State)
	}
	if row := env.loadAction(actionID); row.Status != string(actionDone) {
		t.Errorf("land intent status = %q, want done", row.Status)
	}
}
