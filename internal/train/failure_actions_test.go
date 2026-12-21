package train

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	github "github.com/wangzw/devflow/internal/external/github/rest"
)

type faGitHub struct {
	github.Client

	mu    sync.Mutex
	calls []int64
	rerun github.Rerun
	err   error
}

func (g *faGitHub) RerunFailedJobs(_ context.Context, runID int64) (github.Rerun, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, runID)
	return g.rerun, g.err
}

func (g *faGitHub) callSnapshot() []int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]int64(nil), g.calls...)
}

func faRequireProblem(t *testing.T, err error, status int, code apperr.Code) *apperr.Error {
	t.Helper()
	var perr *apperr.Error
	if !errors.As(err, &perr) || perr == nil {
		t.Fatalf("error = %v, want *apperr.Error %s", err, code)
	}
	p := apperr.Problem(perr)
	if p.Status != status || perr.Code != code || p.Type != apperr.ProblemType(code) {
		t.Fatalf("problem = status %d code %q type %q, want %d %s", p.Status, perr.Code, p.Type, status, code)
	}
	return perr
}

func TestFailureActionRequestValidators(t *testing.T) {
	long := strings.Repeat("a", 1025)
	limit := strings.Repeat("a", 1024)
	var perr *apperr.Error

	if perr = validateRequestedByField("ops"); perr != nil {
		t.Fatalf("validateRequestedByField(ops) = %v, want nil", perr)
	}
	if perr = validateRequestedByField(limit); perr != nil {
		t.Fatalf("validateRequestedByField(1024 bytes) = %v, want nil", perr)
	}
	perr = validateRequestedByField("  ")
	faRequireProblem(t, perr, 400, errorCodeInvalidRequest)
	if !strings.Contains(perr.Detail, "requested_by is required") {
		t.Errorf("blank requested_by detail = %q", perr.Detail)
	}
	perr = validateRequestedByField(long)
	faRequireProblem(t, perr, 400, errorCodeInvalidRequest)
	if !strings.Contains(perr.Detail, "at most 1024 bytes") {
		t.Errorf("long requested_by detail = %q", perr.Detail)
	}

	if perr = validateAcceptRequest(AcceptRequest{RequestedBy: "ops", Reason: "known flaky"}); perr != nil {
		t.Fatalf("validateAcceptRequest(valid) = %v, want nil", perr)
	}
	if perr = validateAcceptRequest(AcceptRequest{RequestedBy: limit, Reason: limit}); perr != nil {
		t.Fatalf("validateAcceptRequest(1024-byte limits) = %v, want nil", perr)
	}
	for name, in := range map[string]AcceptRequest{
		"blank requested_by": {RequestedBy: "  ", Reason: "ok"},
		"long requested_by":  {RequestedBy: long, Reason: "ok"},
		"blank reason":       {RequestedBy: "ops", Reason: " \t"},
		"long reason":        {RequestedBy: "ops", Reason: long},
	} {
		t.Run(name, func(t *testing.T) {
			got := validateAcceptRequest(in)
			faRequireProblem(t, got, 400, errorCodeInvalidRequest)
		})
	}
	if perr = validateAcceptRequest(AcceptRequest{RequestedBy: "ops"}); perr == nil || !strings.Contains(perr.Detail, "reason is required") {
		t.Errorf("missing reason problem = %v, want reason required", perr)
	}
	if perr = validateAcceptRequest(AcceptRequest{RequestedBy: "ops", Reason: long}); perr == nil || !strings.Contains(perr.Detail, "at most 1024 bytes") {
		t.Errorf("long reason problem = %v, want size detail", perr)
	}
}

func TestRetryValidationAndAcceptValidationSegmentAndTarget(t *testing.T) {
	ended := lcBaseTime
	var perr *apperr.Error
	if perr = retryableSegmentProblem(segmentRow{State: "failed"}); perr != nil {
		t.Fatalf("retryableSegmentProblem(failed) = %v, want nil", perr)
	}
	perr = retryableSegmentProblem(segmentRow{State: "checking"})
	faRequireProblem(t, perr, 409, errorCodeInvalidState)
	if perr.Title != "segment is not failed" || perr.Detail != "only failed segments can be retried" {
		t.Errorf("retryableSegmentProblem = %q / %q", perr.Title, perr.Detail)
	}
	perr = retryableSegmentProblem(segmentRow{State: "failed", Ended: &ended})
	faRequireProblem(t, perr, 409, errorCodeInvalidState)

	if perr = acceptableSegmentProblem(segmentRow{State: "failed"}); perr != nil {
		t.Fatalf("acceptableSegmentProblem(failed) = %v, want nil", perr)
	}
	perr = acceptableSegmentProblem(segmentRow{State: "passed"})
	faRequireProblem(t, perr, 409, errorCodeInvalidState)
	if perr.Detail != "only failed segments can accept a failure" {
		t.Errorf("acceptableSegmentProblem detail = %q", perr.Detail)
	}
	perr = acceptableSegmentProblem(segmentRow{State: "failed", Ended: &ended})
	faRequireProblem(t, perr, 409, errorCodeInvalidState)

	normal := segmentRow{State: "failed", Kind: "segment"}
	urgent := segmentRow{State: "failed", Kind: "urgent"}
	if perr = retryTargetProblem(targetRow{}, normal); perr != nil {
		t.Fatalf("retryTargetProblem(healthy) = %v, want nil", perr)
	}
	paused := targetRow{Paused: true}
	if perr = retryTargetProblem(paused, urgent); perr == nil || perr.Title != "target is paused" {
		t.Errorf("retryTargetProblem(paused urgent) = %v, want target is paused", perr)
	}
	faRequireProblem(t, retryTargetProblem(paused, normal), 409, errorCodeInvalidState)
	invalid := targetRow{InvalidAt: &ended, Paused: true}
	if perr = retryTargetProblem(invalid, urgent); perr == nil || perr.Title != "target is invalid" {
		t.Errorf("retryTargetProblem(invalid urgent) = %v, want target is invalid", perr)
	}
	broken := targetRow{BrokenHead: "deadbeef"}
	faRequireProblem(t, retryTargetProblem(broken, normal), 409, errorCodeInvalidState)
	if perr = retryTargetProblem(broken, normal); perr.Detail != "a broken target can only retry urgent segments" {
		t.Errorf("broken target detail = %q", perr.Detail)
	}
	if perr = retryTargetProblem(broken, urgent); perr != nil {
		t.Fatalf("retryTargetProblem(broken urgent) = %v, want nil", perr)
	}

	if failureTargetBroken(targetRow{}) {
		t.Error("failureTargetBroken(empty) = true, want false")
	}
	if !failureTargetBroken(targetRow{BrokenAt: &ended}) || !failureTargetBroken(targetRow{BrokenHead: "x"}) {
		t.Error("failureTargetBroken should detect broken_at or broken_head")
	}
}

func TestFailureActionProblemHelpers(t *testing.T) {
	cfg := DefaultConfig()
	cfg.DefaultTarget = "main"
	svc, err := New(Options{Project: external.Project{ID: 17, Name: "acme/app", Target: "main"}, Config: cfg})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	original := newConflictProblem("conflict title", "conflict detail", nil)
	if got := failureActionProblem(svc, "retrying segment", original); got != original {
		t.Error("failureActionProblem did not pass through *apperr.Error")
	}
	wrapped := errors.Join(errors.New("outer"), original)
	if got := failureActionProblem(svc, "retrying segment", wrapped); got != original {
		t.Error("failureActionProblem did not unwrap *apperr.Error")
	}
	requireInternal500 := func(name string, got *apperr.Error) {
		t.Helper()
		if got == nil {
			t.Fatalf("%s problem = nil, want internal 500", name)
		}
		p := apperr.Problem(got)
		if got.Code != apperr.Internal || p.Status != 500 || p.Type != apperr.ProblemType(apperr.Internal) {
			t.Errorf("%s problem = code %q status %d type %q, want internal 500", name, got.Code, p.Status, p.Type)
		}
	}
	requireInternal500("context", failureActionProblem(svc, "retrying segment", context.Canceled))
	requireInternal500("actor stopped", failureActionProblem(svc, "retrying segment", errActorStopped))
	requireInternal500("store", failureActionProblem(svc, "retrying segment", errors.New("boom")))
	requireInternal500("actor", failureActionActorProblem(svc, errActorStopped))
	requireInternal500("actor store", failureActionActorProblem(svc, errors.New("boom")))
}

func TestRerunFailedRunsForSegmentFiltersAndOrders(t *testing.T) {
	env := newLCEnv(t, nil)
	env.seedTarget(nil)
	seg := env.seedSegment("train/main/fa-runs", "head-fa-runs", "segment", "failed", nil, nil)
	insertRun := func(githubRunID int64, attempt int) runRow {
		t.Helper()
		row := runRow{
			Repo:        env.repo,
			SegmentID:   seg.ID,
			GitHubRunID: githubRunID,
			RunAttempt:  attempt,
			Verdict:     "failed",
		}
		if err := env.st.insertRun(env.db, &row); err != nil {
			t.Fatalf("insertRun(%d): %v", githubRunID, err)
		}
		return row
	}
	linkFailure := func(runID *int64) {
		t.Helper()
		if err := env.st.insertFailure(env.db, env.repo, seg.ID, failureRow{
			RunID: runID, Source: "check_run", CheckName: "unit", Conclusion: "failure",
		}, "[]", 0); err != nil {
			t.Fatalf("insertFailure: %v", err)
		}
	}
	run101 := insertRun(101, 0)
	run202 := insertRun(202, 2)
	insertRun(303, 3)
	runZero := insertRun(0, 1)
	linkFailure(&run101.ID)
	linkFailure(&run101.ID)
	linkFailure(&run202.ID)
	linkFailure(nil)
	linkFailure(&runZero.ID)

	got, err := failedRunsForSegment(env.st, env.db, env.repo, seg.ID)
	if err != nil {
		t.Fatalf("failedRunsForSegment: %v", err)
	}
	want := []failedRunRequest{{RunID: 101, PreviousAttempt: 1}, {RunID: 202, PreviousAttempt: 2}}
	if len(got) != len(want) {
		t.Fatalf("failedRunsForSegment = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("failedRunsForSegment[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}

	otherRepo, err := failedRunsForSegment(env.st, env.db, "project:999", seg.ID)
	if err != nil {
		t.Fatalf("failedRunsForSegment(other repo): %v", err)
	}
	if len(otherRepo) != 0 {
		t.Errorf("failedRunsForSegment(other repo) = %+v, want none", otherRepo)
	}
	if _, err := failedRunsForSegment(nil, env.db, env.repo, seg.ID); err == nil {
		t.Error("failedRunsForSegment(nil store) succeeded, want error")
	}
	if _, err := failedRunsForSegment(env.st, env.db, "", seg.ID); err == nil {
		t.Error("failedRunsForSegment(empty repo) succeeded, want error")
	}
}

func faRerunRow(t *testing.T, repo, target string, segID, runID int64) actionRow {
	t.Helper()
	intent := actionIntent{Kind: actionKindRerunFailedJobs, Target: target, SegmentID: segID, RunID: runID}
	raw, err := json.Marshal(intent)
	if err != nil {
		t.Fatalf("marshal intent: %v", err)
	}
	return actionRow{
		Repo:   repo,
		Target: target,
		Kind:   actionKindRerunFailedJobs,
		Intent: string(raw),
		Status: string(actionPending),
	}
}

func faRegisteredRerunHandler(t *testing.T, act *lcActionRuntime) actionHandler {
	t.Helper()
	act.mu.Lock()
	defer act.mu.Unlock()
	h := act.handlers[actionKindRerunFailedJobs]
	if h == nil {
		t.Fatal("rerun_failed_jobs handler was not registered")
	}
	return h
}

func TestRerunFailedJobsHandlerRunsAndSkips(t *testing.T) {
	env := newLCEnv(t, nil)
	env.seedTarget(nil)
	activeSeg := env.seedSegment("train/main/fa-active", "head-active", "segment", checkStateChecking, nil, nil)
	gh := &faGitHub{rerun: github.Rerun{RunID: 456}}
	env.svc.githubClient = gh
	registerRerunFailedJobsHandler(env.svc, env.act)
	h := faRegisteredRerunHandler(t, env.act)

	res, out, err := h(nil, nil, faRerunRow(t, env.repo, env.target, activeSeg.ID, 123))
	if err != nil || out != actionDone || res.RunID != 456 {
		t.Fatalf("rerun result = (%+v, %q, %v), want run 456 done", res, out, err)
	}
	if calls := gh.callSnapshot(); len(calls) != 1 || calls[0] != 123 {
		t.Fatalf("rerun calls = %v, want [123]", calls)
	}

	gh.mu.Lock()
	gh.rerun = github.Rerun{}
	gh.mu.Unlock()
	res, out, err = h(context.Background(), nil, faRerunRow(t, env.repo, "", activeSeg.ID, 123))
	if err != nil || out != actionDone || res.RunID != 123 {
		t.Fatalf("rerun fallback result = (%+v, %q, %v), want run 123 done", res, out, err)
	}

	inactiveSeg := env.seedSegment("train/main/fa-passed", "head-passed", "segment", checkStatePassed, nil, nil)
	gh.mu.Lock()
	gh.calls = nil
	gh.mu.Unlock()
	res, out, err = h(context.Background(), nil, faRerunRow(t, env.repo, env.target, inactiveSeg.ID, 124))
	if err != nil || out != actionDone || res != (actionResult{}) {
		t.Fatalf("inactive rerun = (%+v, %q, %v), want empty done", res, out, err)
	}
	if calls := gh.callSnapshot(); len(calls) != 0 {
		t.Fatalf("inactive rerun calls = %v, want none", calls)
	}

	res, out, err = h(context.Background(), nil, faRerunRow(t, env.repo, "release", activeSeg.ID, 125))
	if err != nil || out != actionDone || res != (actionResult{}) || len(gh.callSnapshot()) != 0 {
		t.Fatalf("target mismatch rerun = (%+v, %q, %v) calls=%v, want empty done", res, out, err, gh.callSnapshot())
	}

	res, out, err = h(context.Background(), nil, faRerunRow(t, "project:999", env.target, activeSeg.ID, 126))
	if err != nil || out != actionDone || res != (actionResult{}) || len(gh.callSnapshot()) != 0 {
		t.Fatalf("cross-project rerun = (%+v, %q, %v) calls=%v, want empty done", res, out, err, gh.callSnapshot())
	}

	res, out, err = h(context.Background(), nil, faRerunRow(t, env.repo, env.target, activeSeg.ID, 0))
	if err != nil || out != actionFailed || res.ErrorKind != "invalid-request" || !strings.Contains(res.Error, "missing run_id") {
		t.Fatalf("missing run_id rerun = (%+v, %q, %v), want invalid-request failure", res, out, err)
	}
	retained := env.segment(activeSeg.ID)
	if retained.State != checkStateChecking {
		t.Fatalf("segment state after reruns = %q, want checking", retained.State)
	}
}

func TestRerunFailedJobsHandlerErrors(t *testing.T) {
	env := newLCEnv(t, nil)
	env.seedTarget(nil)
	activeSeg := env.seedSegment("train/main/fa-errors", "head-errors", "segment", checkStateChecking, nil, nil)
	registerRerunFailedJobsHandler(env.svc, env.act)
	h := faRegisteredRerunHandler(t, env.act)

	for name, row := range map[string]actionRow{
		"empty intent":     {Repo: env.repo, Target: env.target, Kind: actionKindRerunFailedJobs},
		"malformed intent": {Repo: env.repo, Target: env.target, Kind: actionKindRerunFailedJobs, Intent: "{"},
	} {
		t.Run(name, func(t *testing.T) {
			res, out, err := h(context.Background(), nil, row)
			if err != nil || out != actionFailed || res.ErrorKind != "invalid-request" || res.Error == "" {
				t.Fatalf("decode error = (%+v, %q, %v), want invalid-request failure", res, out, err)
			}
		})
	}

	nilHandler := rerunFailedJobsHandler(nil)
	res, out, err := nilHandler(context.Background(), nil, actionRow{Kind: actionKindRerunFailedJobs})
	if err != nil || out != actionFailed || res.Error != "train: service is nil" {
		t.Fatalf("nil service handler = (%+v, %q, %v), want service is nil failure", res, out, err)
	}

	noStore := rerunFailedJobsHandler(&Service{cfg: env.cfg, project: env.svc.project})
	res, out, err = noStore(context.Background(), nil, faRerunRow(t, "", env.target, activeSeg.ID, 200))
	if err == nil || out != actionPending || res.ErrorKind != "github-error" || !strings.Contains(res.Error, "database is not configured") {
		t.Fatalf("no store handler = (%+v, %q, %v), want pending configured error", res, out, err)
	}

	gh := &faGitHub{err: errors.New("rerun boom")}
	env.svc.githubClient = gh
	res, out, err = h(context.Background(), nil, faRerunRow(t, env.repo, env.target, activeSeg.ID, 201))
	if !errors.Is(err, gh.err) || out != "" || res != (actionResult{}) {
		t.Fatalf("github error handler = (%+v, %q, %v), want raw error", res, out, err)
	}

	env.svc.githubClient = nil
	res, out, err = h(context.Background(), nil, faRerunRow(t, env.repo, env.target, activeSeg.ID, 202))
	if err == nil || out != actionPending || res.ErrorKind != "github-error" || !strings.Contains(res.Error, "not configured") {
		t.Fatalf("nil client handler = (%+v, %q, %v), want pending not-configured", res, out, err)
	}
}

func TestRerunFailedJobsHandlerRegistration(t *testing.T) {
	act := newLCActionRuntime(nil)
	registerRerunFailedJobsHandler(nil, act)
	registerRerunFailedJobsHandler(&Service{}, nil)
	act.mu.Lock()
	if len(act.handlers) != 0 {
		act.mu.Unlock()
		t.Fatal("nil service or nil runtime registered handlers")
	}
	act.mu.Unlock()

	svc := &Service{cfg: DefaultConfig()}
	registerRerunFailedJobsHandler(svc, act)
	h := faRegisteredRerunHandler(t, act)
	res, out, err := h(context.Background(), nil, actionRow{Kind: actionKindRerunFailedJobs, Intent: `{}`})
	if err != nil || out != actionFailed || res.ErrorKind != "invalid-request" {
		t.Fatalf("registered handler empty intent = (%+v, %q, %v), want invalid-request failure", res, out, err)
	}
}
