package train

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	github "github.com/wangzw/devflow/internal/external/github/rest"
)

type failureCancelDiffExternal struct {
	external.Service
	mu     sync.Mutex
	calls  []evidenceDiffCall
	files  []string
	err    error
	cancel context.CancelFunc
}

func newFailureCancelDiffExternal() *failureCancelDiffExternal {
	return &failureCancelDiffExternal{}
}

func (e *failureCancelDiffExternal) configure(files []string, err error, cancel context.CancelFunc) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.files = cloneEvidenceFiles(files)
	e.err = err
	e.cancel = cancel
}

func (e *failureCancelDiffExternal) callsSnapshot() []evidenceDiffCall {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]evidenceDiffCall(nil), e.calls...)
}

func (e *failureCancelDiffExternal) SegmentDiffFiles(_ context.Context, id external.ProjectID, base, head string) ([]string, error) {
	e.mu.Lock()
	e.calls = append(e.calls, evidenceDiffCall{projectID: id, base: base, head: head})
	files := cloneEvidenceFiles(e.files)
	err := e.err
	cancel := e.cancel
	e.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if err != nil {
		return nil, err
	}
	return files, nil
}

type failureCancelFixture struct {
	env       *lcEnv
	seg       segmentRow
	ext       *failureCancelDiffExternal
	targetURL string
}

func newFailureCancelFixture(t *testing.T) *failureCancelFixture {
	t.Helper()
	env := newLCEnv(t, nil)
	env.seedTarget(nil)
	pr := 107
	seg := env.seedSegment("train/main/cancel-failure", "head-cancel-failure", "segment", checkStateChecking, &pr, nil)
	env.gh.setRequired("main", github.RequiredCheck{Context: "ci/status"})
	targetURL := "https://ci.example.test/status/4"
	env.gh.mu.Lock()
	env.gh.statuses[seg.Head] = []github.CommitStatus{{
		Context:   "ci/status",
		State:     "failure",
		TargetURL: targetURL,
		CreatedAt: env.now.Add(-1 * time.Minute),
	}}
	env.gh.mu.Unlock()
	if err := env.st.insertRun(env.db, &runRow{
		Repo:        env.repo,
		SegmentID:   seg.ID,
		GitHubRunID: 900,
		RunAttempt:  2,
		URL:         "https://example.test/runs/900",
		Verdict:     checkVerdictFailed,
		Conclusion:  "failure",
		DemandJSON:  `{"hosted":1}`,
		FailedJobs:  "[]",
		FailedTests: "[]",
	}); err != nil {
		t.Fatalf("insertRun: %v", err)
	}
	ext := newFailureCancelDiffExternal()
	env.svc.external = ext
	return &failureCancelFixture{env: env, seg: seg, ext: ext, targetURL: targetURL}
}

func (f *failureCancelFixture) assertDiffCalls(t *testing.T, want int) {
	t.Helper()
	calls := f.ext.callsSnapshot()
	if len(calls) != want {
		t.Fatalf("SegmentDiffFiles calls = %+v, want %d", calls, want)
	}
	wantCall := evidenceDiffCall{projectID: 7, base: f.seg.Base, head: f.seg.Head}
	for i, call := range calls {
		if call != wantCall {
			t.Fatalf("SegmentDiffFiles call %d = %+v, want %+v", i, call, wantCall)
		}
	}
}

func TestCheckLifecycleCanceledFinalizeLeavesChecking(t *testing.T) {
	fx := newFailureCancelFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fx.ext.configure(nil, context.Canceled, cancel)

	err := stagePollChecks(ctx, fx.env.svc, fx.env.arb, fx.env.act, fx.env.actor, fx.env.tickState(), fx.env.now)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("stagePollChecks canceled error = %v, want context.Canceled", err)
	}
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatalf("ctx.Err() = %v, want context.Canceled", ctx.Err())
	}

	got := fx.env.segment(fx.seg.ID)
	if got.State != checkStateChecking || got.Ended != nil || got.FailedAt != nil || got.DiffFiles != "" {
		t.Fatalf("segment after canceled finalize = %+v, want untouched checking", got)
	}
	if rows := fx.env.failures(fx.seg.ID); len(rows) != 0 {
		t.Fatalf("failure rows after canceled finalize = %+v, want none", rows)
	}
	events := fx.env.events()
	if len(events) != 0 {
		t.Fatalf("events after canceled finalize = %v, want none", lcEventTypes(events))
	}
	for _, event := range events {
		if event.Type == "segment_failed" || event.Type == "segment_landed" {
			t.Fatalf("unexpected event after canceled finalize = %+v", event)
		}
	}
	if actions := fx.env.actions(); len(actions) != 0 {
		t.Fatalf("actions after canceled finalize = %+v, want none", actions)
	}
	if releases := fx.env.arb.releaseSnapshot(); len(releases) != 0 {
		t.Fatalf("releases after canceled finalize = %+v, want none", releases)
	}
	target, found, err := fx.env.st.targetByKey(fx.env.db, fx.env.repo, fx.env.target)
	if err != nil || !found {
		t.Fatalf("targetByKey: found=%v err=%v", found, err)
	}
	if target.LastLandedHead != "target-head" {
		t.Fatalf("target LastLandedHead = %q, want unchanged target-head", target.LastLandedHead)
	}
	fx.assertDiffCalls(t, 1)
}

func TestCheckLifecycleCanceledFinalizeRetriesOnNextTick(t *testing.T) {
	fx := newFailureCancelFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fx.ext.configure(nil, context.Canceled, cancel)

	if err := stagePollChecks(ctx, fx.env.svc, fx.env.arb, fx.env.act, fx.env.actor, fx.env.tickState(), fx.env.now); !errors.Is(err, context.Canceled) {
		t.Fatalf("first stagePollChecks error = %v, want context.Canceled", err)
	}
	if rows := fx.env.failures(fx.seg.ID); len(rows) != 0 {
		t.Fatalf("failure rows after canceled attempt = %+v, want none", rows)
	}
	if events := fx.env.events(); len(events) != 0 {
		t.Fatalf("events after canceled attempt = %v, want none", lcEventTypes(events))
	}
	fx.assertDiffCalls(t, 1)

	fx.ext.configure([]string{"a.go", "b.go"}, nil, nil)
	if err := fx.env.pollChecks(); err != nil {
		t.Fatalf("retry pollChecks: %v", err)
	}

	got := fx.env.segment(fx.seg.ID)
	if got.State != checkStateFailed || got.Ended != nil || got.FailedAt == nil ||
		!got.FailedAt.Equal(fx.env.now) || got.DiffFiles != `["a.go","b.go"]` {
		t.Fatalf("segment after retry = %+v, want failed with diff", got)
	}
	if got.CheckWaitCount != 0 || got.CheckWaitNames != "" {
		t.Fatalf("segment check wait after retry = %d %q, want cleared", got.CheckWaitCount, got.CheckWaitNames)
	}

	events := fx.env.events()
	if gotTypes := lcEventTypes(events); !slices.Equal(gotTypes, []string{"segment_failed"}) {
		t.Fatalf("event types after retry = %v, want [segment_failed]", gotTypes)
	}
	failedEvent := events[0]
	if failedEvent.Target != fx.env.target || failedEvent.SegmentID != fx.seg.ID || failedEvent.Failure == nil {
		t.Fatalf("segment_failed event = %+v", failedEvent)
	}
	failure := failedEvent.Failure
	if failure.Attempts != 2 || failure.DiffFileCount != 2 ||
		!slices.Equal(failure.DiffFiles, []string{"a.go", "b.go"}) {
		t.Fatalf("failure evidence = %+v, want attempts 2 and complete diff", failure)
	}
	if len(failure.Checks) != 1 {
		t.Fatalf("failure checks = %+v, want 1", failure.Checks)
	}
	check := failure.Checks[0]
	if check.Check != "ci/status" || check.Source != "commit_status" ||
		check.State == nil || *check.State != "failure" ||
		check.TargetURL == nil || *check.TargetURL != fx.targetURL || len(check.Tests) != 0 {
		t.Fatalf("failure check = %+v", check)
	}

	rows := fx.env.failures(fx.seg.ID)
	if len(rows) != 1 {
		t.Fatalf("failure rows after retry = %d, want 1", len(rows))
	}
	row := rows[0]
	if row.Repo != fx.env.repo || row.SegmentID != fx.seg.ID || row.Source != "commit_status" ||
		row.CheckName != "ci/status" || row.Context != "ci/status" || row.Test != "" ||
		row.State != "failure" || row.TargetURL != fx.targetURL ||
		row.DiffFileCount != 2 || row.DiffFilesJSON != `["a.go","b.go"]` || row.Evidence == "" {
		t.Fatalf("failure row = %+v", row)
	}
	var evidence FailureCheck
	if err := json.Unmarshal([]byte(row.Evidence), &evidence); err != nil {
		t.Fatalf("failure row evidence = %q err=%v", row.Evidence, err)
	}
	if evidence.Check != "ci/status" || evidence.Source != "commit_status" ||
		evidence.State == nil || *evidence.State != "failure" ||
		evidence.TargetURL == nil || *evidence.TargetURL != fx.targetURL || len(evidence.Tests) != 0 {
		t.Fatalf("failure row evidence = %+v", evidence)
	}
	if releases := fx.env.arb.releaseSnapshot(); len(releases) != 1 ||
		releases[0].target != fx.env.target || releases[0].segmentID != int(fx.seg.ID) {
		t.Fatalf("releases after retry = %+v, want one for segment", releases)
	}
	fx.assertDiffCalls(t, 2)

	if err := fx.env.pollChecks(); err != nil {
		t.Fatalf("repeated pollChecks: %v", err)
	}
	if eventsAfter := fx.env.events(); len(eventsAfter) != 1 {
		t.Fatalf("events after repeated poll = %d, want 1", len(eventsAfter))
	}
	if rowsAfter := fx.env.failures(fx.seg.ID); len(rowsAfter) != 1 {
		t.Fatalf("failure rows after repeated poll = %d, want 1", len(rowsAfter))
	}

	t.Run("non-context diff error records failure with empty diff", func(t *testing.T) {
		sub := newFailureCancelFixture(t)
		sub.ext.configure(nil, errors.New("external-unavailable: clone unreadable"), nil)
		if err := sub.env.pollChecks(); err != nil {
			t.Fatalf("pollChecks with non-context diff error: %v", err)
		}
		got := sub.env.segment(sub.seg.ID)
		if got.State != checkStateFailed || got.FailedAt == nil || !got.FailedAt.Equal(sub.env.now) || got.DiffFiles != "[]" {
			t.Fatalf("segment after non-context diff error = %+v, want failed with empty diff", got)
		}
		events := sub.env.events()
		if gotTypes := lcEventTypes(events); !slices.Equal(gotTypes, []string{"segment_failed"}) {
			t.Fatalf("event types after non-context diff error = %v, want [segment_failed]", gotTypes)
		}
		if events[0].Failure == nil || events[0].Failure.DiffFileCount != 0 ||
			len(events[0].Failure.DiffFiles) != 0 || events[0].Failure.Attempts != 2 {
			t.Fatalf("failure evidence after non-context diff error = %+v", events[0].Failure)
		}
		rows := sub.env.failures(sub.seg.ID)
		if len(rows) != 1 || rows[0].DiffFileCount != 0 || rows[0].DiffFilesJSON != "[]" ||
			rows[0].CheckName != "ci/status" {
			t.Fatalf("failure rows after non-context diff error = %+v", rows)
		}
		sub.assertDiffCalls(t, 1)
	})
}
