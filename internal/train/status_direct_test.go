package train

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"
)

const (
	statusDirectTargetHead  = "1111111111111111111111111111111111111111"
	statusDirectSegmentHead = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

var (
	_ statusSource                = (*statusDirectSnapshotSource)(nil)
	_ statusSource                = (*statusDirectLockProbeSource)(nil)
	_ resourceBlockedStatusSource = (*statusDirectLockProbeSource)(nil)
)

func statusDirectWaitSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(statusTestHang):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func statusDirectWaitDone(t *testing.T, ch <-chan error, what string) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(statusTestHang):
		t.Fatalf("timed out waiting for %s", what)
		return nil
	}
}

func statusDirectSeedSubmitTarget(t *testing.T, env *submitTestEnv, head string, observed time.Time) targetRow {
	t.Helper()
	row := targetRow{
		Repo:           env.svc.repoKey(),
		Target:         "main",
		TargetHead:     head,
		NextBase:       head,
		LastLandedHead: head,
		ObservedAt:     &observed,
		Updated:        submitTestTime,
	}
	if err := env.svc.store.createTarget(env.db, row); err != nil {
		t.Fatalf("seeding target main: %v", err)
	}
	return row
}

func TestStatusDoesNotWaitForTickBranchHead(t *testing.T) {
	env := newTickTestEnv(t)
	observed := tickTestBase.Add(-time.Hour)
	env.seedTarget("main", statusDirectTargetHead, statusDirectTargetHead, statusDirectTargetHead, tickTestTimePtr(observed), nil)
	env.gh.setBranch("main", statusDirectTargetHead)

	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce sync.Once
	var releaseOnce sync.Once
	releaseFn := func() { releaseOnce.Do(func() { close(release) }) }
	env.gh.setBranchHook(func(ctx context.Context, branch string) (string, error, bool) {
		if branch != "main" {
			return "", nil, false
		}
		enterOnce.Do(func() { close(entered) })
		select {
		case <-release:
			return statusDirectTargetHead, nil, true
		case <-ctx.Done():
			return "", ctx.Err(), true
		}
	})

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		releaseFn()
	})
	tickDone := make(chan error, 1)
	go func() {
		tickDone <- env.svc.TickNow(ctx, "main")
	}()
	statusDirectWaitSignal(t, entered, "tick BranchHead")

	statusCtx, statusCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer statusCancel()
	started := time.Now()
	resp, err := env.svc.Status(statusCtx, StatusRequest{Target: "main"})
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("Status while tick is blocked in BranchHead: %v after %s", err, elapsed)
	}
	if resp.Target != "main" || resp.TargetHead != statusDirectTargetHead || resp.NextBase != statusDirectTargetHead {
		t.Errorf("status during blocked tick = %+v, want target %s head/next_base %s", resp, statusDirectTargetHead, statusDirectTargetHead)
	}
	if !resp.ObservedAt.Equal(observed) {
		t.Errorf("status observed_at = %v, want pre-block snapshot %v", resp.ObservedAt, observed)
	}
	if len(resp.Segments) != 0 {
		t.Errorf("status segments = %+v, want none", resp.Segments)
	}

	releaseFn()
	if err := statusDirectWaitDone(t, tickDone, "blocked tick"); err != nil {
		t.Errorf("tick after release error = %v", err)
	}
}

func TestStatusDoesNotWaitForSubmitValidation(t *testing.T) {
	base := statusDirectTargetHead
	head := statusDirectSegmentHead
	gh := newSubmitTestGitHub(map[string]string{"main": base})
	env := newSubmitTestService(t, submitTestServiceOptions{gh: gh})
	observed := submitTestTime.Add(-time.Hour)
	statusDirectSeedSubmitTarget(t, env, base, observed)

	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce sync.Once
	var releaseOnce sync.Once
	releaseFn := func() { releaseOnce.Do(func() { close(release) }) }
	gh.setBranchHook(func(ctx context.Context, branch string) (string, error, bool) {
		if branch != "train/main/seg1" {
			return "", nil, false
		}
		enterOnce.Do(func() { close(entered) })
		select {
		case <-release:
			return head, nil, true
		case <-ctx.Done():
			return "", ctx.Err(), true
		}
	})

	submitCtx, submitCancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		submitCancel()
		releaseFn()
	})
	submitDone := make(chan error, 1)
	go func() {
		_, err := env.svc.Submit(submitCtx, SubmitRequest{
			Target:      "main",
			Branch:      "train/main/seg1",
			Head:        head,
			Base:        base,
			RequestedBy: "tester",
		})
		submitDone <- err
	}()
	statusDirectWaitSignal(t, entered, "submit branch validation")

	statusCtx, statusCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer statusCancel()
	started := time.Now()
	resp, err := env.svc.Status(statusCtx, StatusRequest{Target: "main"})
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("Status while submit is blocked in validation: %v after %s", err, elapsed)
	}
	if resp.TargetHead != base || resp.NextBase != base || len(resp.Segments) != 0 {
		t.Errorf("status during blocked submit = %+v, want unchanged target %s and no segments", resp, base)
	}
	if !resp.ObservedAt.Equal(observed) {
		t.Errorf("status observed_at = %v, want pre-block snapshot %v", resp.ObservedAt, observed)
	}

	submitCancel()
	if err := statusDirectWaitDone(t, submitDone, "blocked submit"); err == nil {
		t.Error("blocked submit unexpectedly succeeded after context cancellation")
	}
	releaseFn()
}

func TestStatusDoesNotWaitForLandingUpdateRef(t *testing.T) {
	env := newTickTestEnv(t)
	env.gh.setBranch("main", "base-0")
	env.gh.setBranch("train/main/1", "head-1")
	observed := tickTestBase.Add(-time.Hour)
	env.seedTarget("main", "base-0", "head-1", "base-0", tickTestTimePtr(observed), nil)
	env.seedSegment("main", "train/main/1", "base-0", "head-1", "passed", statusTestIntPtr(301))

	gh := newLandingTestGitHub(env.gh)
	env.svc.githubClient = gh
	act := &landingTestActionRuntime{svc: env.svc}
	env.svc.act = act
	env.svc.tickExtension = newPipelineDeps(env.svc, nil, act)
	env.svc.statusSource = &serviceStatusSource{svc: env.svc}

	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce sync.Once
	var releaseOnce sync.Once
	releaseFn := func() { releaseOnce.Do(func() { close(release) }) }
	gh.setUpdateFn(func(ctx context.Context, branch, _ string) error {
		if branch != "main" {
			return nil
		}
		enterOnce.Do(func() { close(entered) })
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		releaseFn()
	})
	tickDone := make(chan error, 1)
	go func() {
		tickDone <- env.svc.TickNow(ctx, "main")
	}()
	statusDirectWaitSignal(t, entered, "landing UpdateRef")

	statusCtx, statusCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer statusCancel()
	started := time.Now()
	resp, err := env.svc.Status(statusCtx, StatusRequest{Target: "main"})
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("Status while landing is blocked in UpdateRef: %v after %s", err, elapsed)
	}
	if resp.TargetHead != "base-0" || resp.NextBase != "head-1" {
		t.Errorf("status target_head/next_base = %q/%q, want base-0/head-1", resp.TargetHead, resp.NextBase)
	}
	if len(resp.Segments) != 1 || resp.Segments[0].State != "passed" || resp.Segments[0].Head != "head-1" {
		t.Errorf("status segments during blocked UpdateRef = %+v, want one passed head-1", resp.Segments)
	}

	releaseFn()
	if err := statusDirectWaitDone(t, tickDone, "blocked landing tick"); err != nil {
		t.Errorf("landing tick after release error = %v", err)
	}
}

func TestStatusReturnsWhileAnotherConnectionHoldsWriteLock(t *testing.T) {
	env := newStatusTestEnvOn(t, newWALStoreTestDB(t), statusTestProject(), statusTestConfig(), newStatusTestGitHub(), &statusTestClock{now: statusTestNow})
	observed := env.now.Add(-time.Hour)
	statusTestSeedTarget(t, env, func(row *targetRow) {
		row.TargetHead = statusDirectTargetHead
		row.NextBase = statusDirectTargetHead
		row.LastLandedHead = statusDirectTargetHead
		row.ObservedAt = statusTestTimePtr(observed)
	})
	readOnlyHoldWALWriteLock(t, env.db, env.repo, "main")

	statusCtx, statusCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer statusCancel()
	started := time.Now()
	resp, err := env.svc.Status(statusCtx, StatusRequest{Target: "main"})
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("Status while another connection holds write lock: %v after %s", err, elapsed)
	}
	if elapsed >= 2*time.Second {
		t.Errorf("Status took %s while write lock held, want under 2s", elapsed)
	}
	if resp.TargetHead != statusDirectTargetHead || resp.NextBase != statusDirectTargetHead || !resp.ObservedAt.Equal(observed) {
		t.Errorf("status during write lock = %+v, want pre-write snapshot", resp)
	}
}

func TestStatusNextBaseConsistentDuringConcurrentSubmits(t *testing.T) {
	gh := newSubmitTestGitHub(nil)
	env := newSubmitTestService(t, submitTestServiceOptions{gh: gh, db: newWALStoreTestDB(t)})
	base := submitTestSHA('0')
	heads := []string{
		submitTestSHA('1'),
		submitTestSHA('2'),
		submitTestSHA('3'),
		submitTestSHA('4'),
		submitTestSHA('5'),
	}
	statusDirectSeedSubmitTarget(t, env, base, submitTestTime)
	gh.setBranch("main", base)
	branches := make([][]string, len(heads))
	for i, head := range heads {
		original := fmt.Sprintf("train/main/%d", i+1)
		alternate := fmt.Sprintf("train/main/%d-alt", i+1)
		gh.setBranch(original, head)
		gh.setBranch(alternate, head)
		branches[i] = []string{original, alternate}
	}

	initial, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
	if err != nil {
		t.Fatalf("initial Status: %v", err)
	}
	if len(initial.Segments) != 0 || initial.NextBase != base || initial.TargetHead != base {
		t.Fatalf("initial status = %+v, want empty queue at target head %s", initial, base)
	}

	stopReader := make(chan struct{})
	readerDone := make(chan struct{})
	var readerMu sync.Mutex
	var violations []string
	recordViolation := func(format string, args ...any) {
		readerMu.Lock()
		violations = append(violations, fmt.Sprintf(format, args...))
		readerMu.Unlock()
	}
	go func() {
		defer close(readerDone)
		for {
			select {
			case <-stopReader:
				return
			default:
			}
			ctx, cancel := context.WithTimeout(context.Background(), submitTestHang)
			statusResp, statusErr := env.svc.Status(ctx, StatusRequest{Target: "main"})
			cancel()
			if statusErr != nil {
				recordViolation("Status error: %v", statusErr)
				return
			}
			if len(statusResp.Segments) > 0 {
				lastHead := statusResp.Segments[len(statusResp.Segments)-1].Head
				if statusResp.NextBase != lastHead {
					recordViolation("next_base=%q, last open segment head=%q, segments=%d", statusResp.NextBase, lastHead, len(statusResp.Segments))
					return
				}
			} else if statusResp.NextBase != statusResp.TargetHead || statusResp.NextBase != base {
				recordViolation("empty queue next_base=%q, target_head=%q, want %q", statusResp.NextBase, statusResp.TargetHead, base)
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()
	var stopReaderOnce sync.Once
	stopReaderFn := func() { stopReaderOnce.Do(func() { close(stopReader) }) }
	t.Cleanup(func() {
		stopReaderFn()
		<-readerDone
	})

	currentBase := base
	for level, group := range branches {
		start := make(chan struct{})
		results := make(chan error, len(group))
		for _, branch := range group {
			go func(branch string) {
				<-start
				ctx, cancel := context.WithTimeout(context.Background(), submitTestHang)
				_, submitErr := env.svc.Submit(ctx, SubmitRequest{
					Target:      "main",
					Branch:      branch,
					Head:        heads[level],
					Base:        currentBase,
					RequestedBy: "tester",
				})
				cancel()
				results <- submitErr
			}(branch)
		}
		close(start)
		successes := 0
		for range group {
			submitErr := <-results
			if submitErr == nil {
				successes++
				continue
			}
			submitCheckProblem(t, submitErr, 409, "conflict")
		}
		if successes != 1 {
			t.Fatalf("level %d concurrent submits: successes = %d, want 1", level+1, successes)
		}
		currentBase = heads[level]
	}
	stopReaderFn()
	<-readerDone

	readerMu.Lock()
	violationsCopy := append([]string(nil), violations...)
	readerMu.Unlock()
	if len(violationsCopy) != 0 {
		t.Fatalf("status invariant violations during concurrent submits:\n%s", strings.Join(violationsCopy, "\n"))
	}

	final, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
	if err != nil {
		t.Fatalf("final Status: %v", err)
	}
	if len(final.Segments) != len(heads) || final.NextBase != heads[len(heads)-1] {
		t.Errorf("final status = %+v, want %d segments and next_base %s", final, len(heads), heads[len(heads)-1])
	}
}

func TestStatusReflectsWriteImmediately(t *testing.T) {
	t.Run("submit", func(t *testing.T) {
		base := submitTestSHA('0')
		head := submitTestSHA('1')
		gh := newSubmitTestGitHub(map[string]string{"main": base, "train/main/1": head})
		env := newSubmitTestService(t, submitTestServiceOptions{gh: gh})
		statusDirectSeedSubmitTarget(t, env, base, submitTestTime.Add(-time.Hour))
		resp, err := env.svc.Submit(context.Background(), SubmitRequest{
			Target:      "main",
			Branch:      "train/main/1",
			Head:        head,
			Base:        base,
			RequestedBy: "tester",
		})
		if err != nil {
			t.Fatalf("Submit: %v", err)
		}
		status, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("Status after Submit: %v", err)
		}
		if len(status.Segments) != 1 || status.Segments[0].SegmentID != resp.SegmentID || status.Segments[0].State != "accepted" || status.Segments[0].Head != head {
			t.Errorf("status after Submit segments = %+v, want accepted segment %d", status.Segments, resp.SegmentID)
		}
		if status.NextBase != head || status.Cursor != resp.Cursor {
			t.Errorf("status after Submit next_base/cursor = %q/%d, want %q/%d", status.NextBase, status.Cursor, head, resp.Cursor)
		}
	})

	t.Run("cancel", func(t *testing.T) {
		env := newLCEnv(t, nil)
		observed := env.now.Add(-time.Hour)
		env.seedTarget(func(row *targetRow) {
			row.TargetHead = statusDirectTargetHead
			row.NextBase = statusDirectTargetHead
			row.LastLandedHead = statusDirectTargetHead
			row.ObservedAt = lcTimePtr(observed)
		})
		seg := env.seedSegment("train/main/cancel", "head-cancel", "segment", "accepted", nil, nil)
		resp, err := env.svc.Cancel(context.Background(), CancelRequest{ID: seg.ID, Reason: "stop", RequestedBy: "ops"})
		if err != nil {
			t.Fatalf("Cancel: %v", err)
		}
		status, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("Status after Cancel: %v", err)
		}
		if len(status.Segments) != 0 || status.NextBase != statusDirectTargetHead {
			t.Errorf("status after Cancel = %+v, want no segments and next_base %s", status, statusDirectTargetHead)
		}
		if status.Cursor != resp.Cursor {
			t.Errorf("status cursor after Cancel = %d, want %d", status.Cursor, resp.Cursor)
		}
	})

	t.Run("retry", func(t *testing.T) {
		env := newLCEnv(t, nil)
		observed := env.now.Add(-time.Hour)
		env.seedTarget(func(row *targetRow) {
			row.TargetHead = statusDirectTargetHead
			row.NextBase = "head-retry"
			row.LastLandedHead = statusDirectTargetHead
			row.ObservedAt = lcTimePtr(observed)
		})
		seg := wi2FailedSegment(t, env, "train/main/retry", "head-retry", nil)
		wi2SeedRunFailure(t, env, seg.ID, 701, 1, `{"hosted":1}`)
		resp, err := env.svc.Retry(context.Background(), RetryRequest{ID: seg.ID, RequestedBy: "ops"})
		if err != nil {
			t.Fatalf("Retry: %v", err)
		}
		status, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("Status after Retry: %v", err)
		}
		if len(status.Segments) != 1 || status.Segments[0].SegmentID != seg.ID || status.Segments[0].State != "checking" {
			t.Errorf("status after Retry segments = %+v, want segment %d checking", status.Segments, seg.ID)
		}
		if status.Cursor != resp.Cursor {
			t.Errorf("status cursor after Retry = %d, want %d", status.Cursor, resp.Cursor)
		}
	})

	t.Run("accept", func(t *testing.T) {
		env := newLCEnv(t, nil)
		observed := env.now.Add(-time.Hour)
		env.seedTarget(func(row *targetRow) {
			row.TargetHead = statusDirectTargetHead
			row.NextBase = "head-accept"
			row.LastLandedHead = statusDirectTargetHead
			row.ObservedAt = lcTimePtr(observed)
		})
		seg := wi2FailedSegment(t, env, "train/main/accept", "head-accept", nil)
		wi2SeedRunFailure(t, env, seg.ID, 702, 1, `{"hosted":1}`)
		resp, err := env.svc.Accept(context.Background(), AcceptRequest{ID: seg.ID, Reason: "flaky", RequestedBy: "ops"})
		if err != nil {
			t.Fatalf("Accept: %v", err)
		}
		status, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("Status after Accept: %v", err)
		}
		if len(status.Segments) != 1 || status.Segments[0].SegmentID != seg.ID || status.Segments[0].State != "passed" {
			t.Errorf("status after Accept segments = %+v, want segment %d passed", status.Segments, seg.ID)
		}
		if status.Cursor != resp.Cursor {
			t.Errorf("status cursor after Accept = %d, want %d", status.Cursor, resp.Cursor)
		}
	})

	t.Run("pause", func(t *testing.T) {
		env := newLCEnv(t, nil)
		observed := env.now.Add(-time.Hour)
		env.seedTarget(func(row *targetRow) {
			row.TargetHead = statusDirectTargetHead
			row.NextBase = statusDirectTargetHead
			row.LastLandedHead = statusDirectTargetHead
			row.ObservedAt = lcTimePtr(observed)
		})
		resp, err := env.svc.Pause(context.Background(), PauseRequest{Target: "main", Reason: "maintenance", RequestedBy: "ops"})
		if err != nil {
			t.Fatalf("Pause: %v", err)
		}
		status, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("Status after Pause: %v", err)
		}
		if !status.Paused.Paused || status.Paused.Reason != "maintenance" || !status.Paused.Since.Equal(resp.Since) {
			t.Errorf("status after Pause paused = %+v, want since %v reason maintenance", status.Paused, resp.Since)
		}
	})

	t.Run("resume", func(t *testing.T) {
		env := newLCEnv(t, nil)
		observed := env.now.Add(-time.Hour)
		pausedAt := env.now.Add(-time.Minute)
		env.seedTarget(func(row *targetRow) {
			row.TargetHead = statusDirectTargetHead
			row.NextBase = statusDirectTargetHead
			row.LastLandedHead = statusDirectTargetHead
			row.ObservedAt = lcTimePtr(observed)
			row.Paused = true
			row.PausedSince = lcTimePtr(pausedAt)
			row.PausedReason = "maintenance"
		})
		resp, err := env.svc.Resume(context.Background(), ResumeRequest{Target: "main", Reason: "done", RequestedBy: "ops"})
		if err != nil {
			t.Fatalf("Resume: %v", err)
		}
		if resp.State != "running" {
			t.Fatalf("Resume state = %q, want running", resp.State)
		}
		status, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("Status after Resume: %v", err)
		}
		if status.Paused.Paused {
			t.Errorf("status after Resume paused = %+v, want false", status.Paused)
		}
	})
}

type statusDirectSnapshotSource struct {
	inner          *serviceStatusSource
	beforeSegments func()
	once           sync.Once
}

func (s *statusDirectSnapshotSource) Resources(target string) map[string]ResourceStatus {
	return s.inner.Resources(target)
}

func (s *statusDirectSnapshotSource) SegmentRuntime(tx *gorm.DB, seg segmentRow) (segmentRuntimeInfo, error) {
	return s.inner.SegmentRuntime(tx, seg)
}

func (s *statusDirectSnapshotSource) TargetRuntime(tx *gorm.DB, row targetRow) (targetRuntimeInfo, error) {
	s.once.Do(s.beforeSegments)
	return s.inner.TargetRuntime(tx, row)
}

func TestStatusSnapshotConsistentWithConcurrentCommit(t *testing.T) {
	env := newStatusTestEnvOn(t, newWALStoreTestDB(t), statusTestProject(), statusTestConfig(), newStatusTestGitHub(), &statusTestClock{now: statusTestNow})
	oldObserved := env.now.Add(-time.Hour)
	oldHead := "old-target-head"
	oldSegmentHead := "old-segment-head"
	statusTestSeedTarget(t, env, func(row *targetRow) {
		row.TargetHead = oldHead
		row.NextBase = oldSegmentHead
		row.LastLandedHead = oldHead
		row.ObservedAt = statusTestTimePtr(oldObserved)
		row.LastCursor = 41
	})
	oldSegment := statusTestSeedSegment(t, env, "train/main/old", func(seg *segmentRow) {
		seg.State = "passed"
		seg.Base = oldHead
		seg.Head = oldSegmentHead
		seg.AcceptedAt = oldObserved
	})
	env.svc.statusSource = &serviceStatusSource{svc: env.svc}
	inner, ok := env.svc.statusSource.(*serviceStatusSource)
	if !ok {
		t.Fatalf("statusSource = %T, want *serviceStatusSource", env.svc.statusSource)
	}
	newSegmentHead := "new-segment-head"
	newAcceptedAt := env.now.Add(time.Minute)
	committed := false
	var commitErr error
	env.svc.statusSource = &statusDirectSnapshotSource{
		inner: inner,
		beforeSegments: func() {
			sqlDB, err := env.db.DB()
			if err != nil {
				commitErr = fmt.Errorf("reaching test connection pool: %w", err)
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), statusTestHang)
			defer cancel()
			conn, err := sqlDB.Conn(ctx)
			if err != nil {
				commitErr = fmt.Errorf("taking writer connection: %w", err)
				return
			}
			defer func() { _ = conn.Close() }()
			tx, err := conn.BeginTx(ctx, nil)
			if err != nil {
				commitErr = fmt.Errorf("beginning writer transaction: %w", err)
				return
			}
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO train_segments (repo, target, branch, kind, base, head, requested_by, state, accepted_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				env.repo, "main", "train/main/new", "segment", oldSegmentHead, newSegmentHead, "writer", "accepted", newAcceptedAt); err != nil {
				_ = tx.Rollback()
				commitErr = fmt.Errorf("inserting concurrent segment: %w", err)
				return
			}
			if _, err := tx.ExecContext(ctx,
				`UPDATE train_targets SET next_base = ? WHERE repo = ? AND target = ?`,
				newSegmentHead, env.repo, "main"); err != nil {
				_ = tx.Rollback()
				commitErr = fmt.Errorf("updating next_base: %w", err)
				return
			}
			if err := tx.Commit(); err != nil {
				commitErr = fmt.Errorf("committing concurrent write: %w", err)
				return
			}
			committed = true
		},
	}

	resp, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
	if err != nil {
		t.Fatalf("Status with concurrent commit: %v", err)
	}
	if commitErr != nil {
		t.Fatalf("concurrent commit between targets and segments reads: %v", commitErr)
	}
	if !committed {
		t.Fatal("concurrent commit did not run between targets and segments reads")
	}
	if resp.TargetHead != oldHead || resp.NextBase != oldSegmentHead || resp.Cursor != 41 || !resp.ObservedAt.Equal(oldObserved) {
		t.Errorf("target snapshot = head %q next_base %q cursor %d observed_at %v, want head %q next_base %q cursor 41 observed_at %v",
			resp.TargetHead, resp.NextBase, resp.Cursor, resp.ObservedAt, oldHead, oldSegmentHead, oldObserved)
	}
	if len(resp.Segments) != 1 || resp.Segments[0].SegmentID != oldSegment.ID || resp.Segments[0].Head != oldSegmentHead {
		t.Errorf("segments = %+v, want only old segment %d head %q", resp.Segments, oldSegment.ID, oldSegmentHead)
	}
}

func TestStatusWorksWithSingleConnectionPool(t *testing.T) {
	env := newStatusTestEnv(t, nil)
	env.svc.statusSource = &serviceStatusSource{svc: env.svc}
	observed := env.now.Add(-time.Hour)
	brokenAt := env.now.Add(-2 * time.Hour)
	statusTestSeedTarget(t, env, func(row *targetRow) {
		row.TargetHead = statusDirectTargetHead
		row.NextBase = statusDirectTargetHead
		row.LastLandedHead = statusDirectTargetHead
		row.ObservedAt = statusTestTimePtr(observed)
		row.BrokenAt = statusTestTimePtr(brokenAt)
		row.BrokenHead = statusDirectTargetHead
		row.BrokenDetail = `[{"check":"unit","source":"check_run","tests":[]}]`
	})
	failed := statusTestSeedSegment(t, env, "train/main/failed", func(seg *segmentRow) {
		seg.State = "failed"
		seg.Head = "failed-head"
	})
	failedRun := statusTestSeedRun(t, env, failed.ID, 9001, 1, statusTestTimePtr(env.now), nil)
	statusTestSeedFailure(t, env, failed.ID, failureRow{
		RunID:      &failedRun.ID,
		Source:     "check_run",
		CheckName:  "unit",
		Conclusion: "failure",
	}, "", 0)
	checking := statusTestSeedSegment(t, env, "train/main/checking", func(seg *segmentRow) {
		seg.State = "checking"
		seg.Head = "checking-head"
	})
	statusTestSeedRun(t, env, checking.ID, 9002, 1, statusTestTimePtr(env.now), nil)
	statusTestSeedSegment(t, env, "train/main/passed", func(seg *segmentRow) {
		seg.State = "passed"
		seg.Head = "passed-head"
	})

	sqlDB, err := env.db.DB()
	if err != nil {
		t.Fatalf("reaching test connection pool: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)

	ctx, cancel := context.WithTimeout(context.Background(), statusTestHang)
	defer cancel()
	started := time.Now()
	resp, err := env.svc.Status(ctx, StatusRequest{Target: "main"})
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("Status with a single pooled connection: %v after %s", err, elapsed)
	}
	if resp.TargetHead != statusDirectTargetHead || resp.NextBase != statusDirectTargetHead || !resp.ObservedAt.Equal(observed) {
		t.Errorf("status target fields = %+v, want head/next_base %s observed_at %v", resp, statusDirectTargetHead, observed)
	}
	if resp.Broken == nil || !resp.Broken.Since.Equal(brokenAt) {
		t.Errorf("status broken = %+v, want since %v", resp.Broken, brokenAt)
	}
	if len(resp.Segments) != 3 {
		t.Fatalf("status segments = %+v, want 3", resp.Segments)
	}
	if resp.Segments[0].State != "failed" || resp.Segments[0].Failure == nil {
		t.Errorf("failed segment = %+v, want failure evidence", resp.Segments[0])
	}
	if resp.Segments[1].BlockedBy != "waiting_for_check" || resp.Segments[1].BlockedDetail == nil || *resp.Segments[1].BlockedDetail != "1 required checks pending" {
		t.Errorf("checking segment block = %s/%v, want waiting_for_check with pending run", resp.Segments[1].BlockedBy, resp.Segments[1].BlockedDetail)
	}
}

type statusDirectLockProbeSource struct {
	inner             *serviceStatusSource
	onResourceBlocked func()
}

func (s *statusDirectLockProbeSource) Resources(target string) map[string]ResourceStatus {
	return s.inner.Resources(target)
}

func (s *statusDirectLockProbeSource) SegmentRuntime(tx *gorm.DB, seg segmentRow) (segmentRuntimeInfo, error) {
	return s.inner.SegmentRuntime(tx, seg)
}

func (s *statusDirectLockProbeSource) TargetRuntime(tx *gorm.DB, row targetRow) (targetRuntimeInfo, error) {
	return s.inner.TargetRuntime(tx, row)
}

func (s *statusDirectLockProbeSource) resourceBlocked(seg segmentRow) (bool, string) {
	if s.onResourceBlocked != nil {
		s.onResourceBlocked()
	}
	return s.inner.resourceBlocked(seg)
}

func TestStatusWaitsForArbiterWithoutHoldingDatabaseConnection(t *testing.T) {
	env := newStatusTestEnv(t, nil)
	statusTestSeedTarget(t, env, func(row *targetRow) {
		row.TargetHead = statusDirectTargetHead
		row.NextBase = statusDirectTargetHead
		row.LastLandedHead = statusDirectTargetHead
		row.ObservedAt = statusTestTimePtr(env.now.Add(-time.Hour))
	})
	statusTestSeedSegment(t, env, "train/main/lock", func(seg *segmentRow) {
		seg.State = "accepted"
		seg.Head = statusDirectSegmentHead
	})

	sqlDB, err := env.db.DB()
	if err != nil {
		t.Fatalf("reaching test connection pool: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	arb := newArbiter(nil, nil)
	env.svc.arb = arb
	env.svc.statusSource = &serviceStatusSource{svc: env.svc}
	inner, ok := env.svc.statusSource.(*serviceStatusSource)
	if !ok {
		t.Fatalf("statusSource = %T, want *serviceStatusSource", env.svc.statusSource)
	}
	reached := make(chan struct{})
	var reachedOnce sync.Once
	env.svc.statusSource = &statusDirectLockProbeSource{
		inner: inner,
		onResourceBlocked: func() {
			reachedOnce.Do(func() { close(reached) })
		},
	}

	arb.mu.Lock()
	released := false
	defer func() {
		if !released {
			arb.mu.Unlock()
		}
	}()
	statusCtx, statusCancel := context.WithTimeout(context.Background(), statusTestHang)
	defer statusCancel()
	type statusResult struct {
		resp StatusResponse
		err  error
	}
	done := make(chan statusResult, 1)
	go func() {
		resp, err := env.svc.Status(statusCtx, StatusRequest{Target: "main"})
		done <- statusResult{resp: resp, err: err}
	}()
	statusDirectWaitSignal(t, reached, "status waiting for arbiter lock")

	queryCtx, queryCancel := context.WithTimeout(context.Background(), statusTestHang)
	defer queryCancel()
	if err := env.db.WithContext(queryCtx).Transaction(func(tx *gorm.DB) error {
		var count int64
		if err := tx.Table("train_targets").Where("repo = ? AND target = ?", env.repo, "main").Count(&count).Error; err != nil {
			return err
		}
		if count != 1 {
			return fmt.Errorf("target count = %d, want 1", count)
		}
		return nil
	}); err != nil {
		t.Fatalf("database access while status waits for arbiter: %v", err)
	}

	arb.mu.Unlock()
	released = true
	select {
	case result := <-done:
		if result.err != nil {
			t.Fatalf("Status after arbiter lock release: %v", result.err)
		}
		if result.resp.TargetHead != statusDirectTargetHead || result.resp.NextBase != statusDirectTargetHead {
			t.Errorf("status after arbiter lock = %+v, want head/next_base %s", result.resp, statusDirectTargetHead)
		}
		if len(result.resp.Segments) != 1 || result.resp.Segments[0].Head != statusDirectSegmentHead {
			t.Errorf("status segments after arbiter lock = %+v, want one segment head %s", result.resp.Segments, statusDirectSegmentHead)
		}
	case <-time.After(statusTestHang):
		t.Fatal("Status did not return after releasing arbiter lock")
	}
}

func TestStatusCanceledDuringSnapshotLogsCanceledAtInfo(t *testing.T) {
	env := newStatusTestEnv(t, nil)
	statusTestSeedTarget(t, env, func(row *targetRow) {
		row.TargetHead = statusDirectTargetHead
		row.NextBase = statusDirectTargetHead
		row.LastLandedHead = statusDirectTargetHead
		row.ObservedAt = statusTestTimePtr(env.now.Add(-time.Hour))
	})
	statusTestSeedSegment(t, env, "train/main/cancel-source", func(seg *segmentRow) {
		seg.State = "accepted"
		seg.Head = statusDirectSegmentHead
	})
	capture := &runtimeErrorsTestHandler{}
	env.svc.logger = slog.New(capture)
	sqlDB, err := env.db.DB()
	if err != nil {
		t.Fatalf("reaching test connection pool: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var cancelOnce sync.Once
	env.svc.statusSource = &statusTestSource{
		segment: func(segmentRow) (segmentRuntimeInfo, error) {
			cancelOnce.Do(cancel)
			return segmentRuntimeInfo{}, nil
		},
	}

	if _, err := env.svc.Status(ctx, StatusRequest{Target: "main"}); err == nil {
		t.Fatal("Status after request cancellation returned nil error")
	} else {
		statusTestRequireBaseProblem(t, err)
	}
	if err := readOnlyWaitTransactionRollback(env.db); err != nil {
		t.Fatalf("waiting for transaction rollback after cancellation: %v", err)
	}
	eventsTestRequireLog(t, capture, slog.LevelInfo, "train request canceled by caller", "context canceled")
}

func TestStatusTimeoutDuringSnapshotLogsContextEnded(t *testing.T) {
	env := newStatusTestEnv(t, nil)
	statusTestSeedTarget(t, env, func(row *targetRow) {
		row.TargetHead = statusDirectTargetHead
		row.NextBase = statusDirectTargetHead
		row.LastLandedHead = statusDirectTargetHead
		row.ObservedAt = statusTestTimePtr(env.now.Add(-time.Hour))
	})
	statusTestSeedSegment(t, env, "train/main/timeout-source", func(seg *segmentRow) {
		seg.State = "accepted"
		seg.Head = statusDirectSegmentHead
	})
	capture := &runtimeErrorsTestHandler{}
	env.svc.logger = slog.New(capture)
	sqlDB, err := env.db.DB()
	if err != nil {
		t.Fatalf("reaching test connection pool: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	entered := false
	env.svc.statusSource = &statusTestSource{
		segment: func(segmentRow) (segmentRuntimeInfo, error) {
			entered = true
			<-ctx.Done()
			return segmentRuntimeInfo{}, ctx.Err()
		},
	}

	if _, err := env.svc.Status(ctx, StatusRequest{Target: "main"}); err == nil {
		t.Fatal("Status after request timeout returned nil error")
	} else {
		statusTestRequireBaseProblem(t, err)
	}
	if !entered {
		t.Fatal("status snapshot timeout fired before reaching SegmentRuntime")
	}
	if err := readOnlyWaitTransactionRollback(env.db); err != nil {
		t.Fatalf("waiting for transaction rollback after timeout: %v", err)
	}
	eventsTestRequireLog(t, capture, slog.LevelError, "train request context ended", "deadline exceeded")
}
