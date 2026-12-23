package train

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
)

type statusCursorProblem struct {
	Code       apperr.Code
	Status     int
	Type       string
	Title      string
	Detail     string
	Extensions apperr.Extensions
}

func statusCursorProblemOf(t *testing.T, err error) statusCursorProblem {
	t.Helper()
	if err == nil {
		t.Fatal("error = nil, want *apperr.Error")
	}
	var perr *apperr.Error
	if !errors.As(err, &perr) || perr == nil {
		t.Fatalf("error %T %v, want *apperr.Error", err, err)
	}
	wire := apperr.Problem(perr)
	return statusCursorProblem{
		Code:       perr.Code,
		Status:     wire.Status,
		Type:       wire.Type,
		Title:      wire.Title,
		Detail:     wire.Detail,
		Extensions: perr.Extensions,
	}
}

func statusCursorSeedTarget(t *testing.T, env *statusTestEnv, target string, mutate func(*targetRow)) targetRow {
	t.Helper()
	row := targetRow{
		Repo:           env.repo,
		Target:         target,
		TargetHead:     target + "-head",
		NextBase:       target + "-head",
		LastLandedHead: target + "-head",
		Updated:        env.now,
	}
	if mutate != nil {
		mutate(&row)
	}
	if err := env.svc.store.createTarget(env.db, row); err != nil {
		t.Fatalf("seeding target %s: %v", target, err)
	}
	return row
}

func TestStatusWithCursorSnapshotAndCursor(t *testing.T) {
	t.Run("matches Status and returns cursor from target", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		observed := env.now.Add(-30 * time.Minute)
		statusTestSeedTarget(t, env, func(row *targetRow) {
			row.TargetHead = "head-main"
			row.NextBase = "head-main"
			row.LastLandedHead = "head-main"
			row.ObservedAt = statusTestTimePtr(observed)
			row.LastCursor = 1842
		})
		statusTestSeedSegment(t, env, "train/main/one", func(row *segmentRow) {
			row.State = "passed"
			row.Head = "head-one"
		})

		withCursor, cursor, err := env.svc.StatusWithCursor(context.Background(), StatusRequest{Project: "other/ignored"})
		if err != nil {
			t.Fatalf("StatusWithCursor: %v", err)
		}
		if cursor != 1842 || withCursor.Cursor != cursor {
			t.Errorf("cursor=%d response.cursor=%d, want 1842", cursor, withCursor.Cursor)
		}
		if withCursor.Target != "main" || withCursor.TargetHead != "head-main" || !withCursor.ObservedAt.Equal(observed) {
			t.Errorf("snapshot = %+v, want main/head-main at %v", withCursor, observed)
		}
		if len(withCursor.Segments) != 1 || withCursor.Segments[0].Head != "head-one" {
			t.Errorf("segments = %+v, want one head-one", withCursor.Segments)
		}

		status, err := env.svc.Status(context.Background(), StatusRequest{Project: "other/ignored"})
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		if !reflect.DeepEqual(status, withCursor) {
			t.Errorf("Status snapshot = %+v, StatusWithCursor snapshot = %+v; want identical", status, withCursor)
		}
		if calls := env.gh.totalBranchHeadCalls(); calls != 0 {
			t.Errorf("BranchHead calls for existing target = %d, want 0", calls)
		}
	})

	t.Run("empty and explicit targets auto register", func(t *testing.T) {
		env := newStatusTestEnv(t, func(_ *Config, gh *statusTestGitHub) {
			gh.setBranch("main", "head-main")
			gh.setBranch("integ/release", "head-release")
		})

		resp, cursor, err := env.svc.StatusWithCursor(context.Background(), StatusRequest{})
		if err != nil {
			t.Fatalf("StatusWithCursor empty target: %v", err)
		}
		if resp.Target != "main" || resp.TargetHead != "head-main" || cursor != 0 || resp.Cursor != 0 {
			t.Errorf("default snapshot = %+v cursor=%d, want main/head-main/0", resp, cursor)
		}
		if calls := env.gh.branchHeadCalls("main"); calls != 1 {
			t.Errorf("BranchHead(main) calls = %d, want 1", calls)
		}
		if _, _, err := env.svc.StatusWithCursor(context.Background(), StatusRequest{}); err != nil {
			t.Fatalf("second StatusWithCursor empty target: %v", err)
		}
		if calls := env.gh.branchHeadCalls("main"); calls != 1 {
			t.Errorf("BranchHead(main) calls after view = %d, want 1", calls)
		}

		resp, cursor, err = env.svc.StatusWithCursor(context.Background(), StatusRequest{Target: "integ/release", Project: "other/ignored"})
		if err != nil {
			t.Fatalf("StatusWithCursor explicit target: %v", err)
		}
		if resp.Target != "integ/release" || resp.TargetHead != "head-release" || cursor != 0 || resp.Cursor != 0 {
			t.Errorf("explicit snapshot = %+v cursor=%d, want integ/release/head-release/0", resp, cursor)
		}
		if calls := env.gh.branchHeadCalls("integ/release"); calls != 1 {
			t.Errorf("BranchHead(integ/release) calls = %d, want 1", calls)
		}
	})

	t.Run("snapshot and cursor share one read transaction", func(t *testing.T) {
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
					env.repo, "main", "train/main/new", "segment", oldSegmentHead, newSegmentHead, "writer", "accepted", env.now.Add(time.Minute)); err != nil {
					_ = tx.Rollback()
					commitErr = fmt.Errorf("inserting concurrent segment: %w", err)
					return
				}
				if _, err := tx.ExecContext(ctx,
					`UPDATE train_targets SET next_base = ?, last_cursor = ? WHERE repo = ? AND target = ?`,
					newSegmentHead, 99, env.repo, "main"); err != nil {
					_ = tx.Rollback()
					commitErr = fmt.Errorf("updating target: %w", err)
					return
				}
				if err := tx.Commit(); err != nil {
					commitErr = fmt.Errorf("committing concurrent write: %w", err)
					return
				}
				committed = true
			},
		}

		resp, cursor, err := env.svc.StatusWithCursor(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("StatusWithCursor with concurrent commit: %v", err)
		}
		if commitErr != nil {
			t.Fatalf("concurrent commit: %v", commitErr)
		}
		if !committed {
			t.Fatal("concurrent commit did not run between target and segment reads")
		}
		if cursor != 41 || resp.Cursor != 41 {
			t.Errorf("cursor=%d response.cursor=%d, want 41 from the same snapshot", cursor, resp.Cursor)
		}
		if resp.TargetHead != oldHead || resp.NextBase != oldSegmentHead || !resp.ObservedAt.Equal(oldObserved) {
			t.Errorf("snapshot = %+v, want old head/next_base/cursor/observed_at", resp)
		}
		if len(resp.Segments) != 1 || resp.Segments[0].SegmentID != oldSegment.ID || resp.Segments[0].Head != oldSegmentHead {
			t.Errorf("segments = %+v, want only old segment %d", resp.Segments, oldSegment.ID)
		}
		row, found, err := env.svc.store.targetByKey(env.db, env.repo, "main")
		if err != nil || !found {
			t.Fatalf("loading target after commit: found=%v err=%v", found, err)
		}
		if row.LastCursor != 99 {
			t.Errorf("persisted last_cursor = %d, want concurrent value 99", row.LastCursor)
		}
	})

	t.Run("read-only transaction rejects writes", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, func(row *targetRow) {
			row.LastCursor = 7
		})
		statusTestSeedSegment(t, env, "train/main/readonly", nil)
		env.svc.statusSource = &statusTestSource{
			segmentTx: func(tx *gorm.DB, _ segmentRow) (segmentRuntimeInfo, error) {
				if err := tx.Table("train_targets").
					Where("repo = ? AND target = ?", env.repo, "main").
					UpdateColumn("last_cursor", 99).Error; err != nil {
					return segmentRuntimeInfo{}, err
				}
				return segmentRuntimeInfo{}, nil
			},
		}
		_, _, err := env.svc.StatusWithCursor(context.Background(), StatusRequest{Target: "main"})
		statusTestRequireBaseProblem(t, err)
		row, found, loadErr := env.svc.store.targetByKey(env.db, env.repo, "main")
		if loadErr != nil || !found {
			t.Fatalf("loading target after rejected write: found=%v err=%v", found, loadErr)
		}
		if row.LastCursor != 7 {
			t.Errorf("last_cursor = %d, want 7 after rolled back write", row.LastCursor)
		}
	})

	t.Run("reads while another connection holds write lock", func(t *testing.T) {
		env := newStatusTestEnvOn(t, newWALStoreTestDB(t), statusTestProject(), statusTestConfig(), newStatusTestGitHub(), &statusTestClock{now: statusTestNow})
		statusTestSeedTarget(t, env, func(row *targetRow) {
			row.LastCursor = 23
		})
		readOnlyHoldWALWriteLock(t, env.db, env.repo, "main")
		var (
			resp   StatusResponse
			cursor int64
		)
		readOnlyCallUnderWriteLock(t, "StatusWithCursor", func(ctx context.Context) error {
			var err error
			resp, cursor, err = env.svc.StatusWithCursor(ctx, StatusRequest{Target: "main"})
			return err
		})
		if cursor != 23 || resp.Cursor != 23 || resp.Target != "main" {
			t.Errorf("snapshot = %+v cursor=%d, want main/23", resp, cursor)
		}
	})

	t.Run("injected status source is used", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, func(row *targetRow) {
			row.LastCursor = 12
		})
		statusTestSeedSegment(t, env, "train/main/checking", func(row *segmentRow) {
			row.State = "checking"
		})
		env.svc.statusSource = &statusTestSource{
			resources: map[string]ResourceStatus{"custom": {Pending: 2, Available: statusTestIntPtr(1)}},
			segment: func(segmentRow) (segmentRuntimeInfo, error) {
				return segmentRuntimeInfo{WaitingForCheck: "hook pending"}, nil
			},
		}
		resp, cursor, err := env.svc.StatusWithCursor(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("StatusWithCursor with injected source: %v", err)
		}
		if cursor != 12 || resp.Cursor != 12 {
			t.Errorf("cursor=%d response.cursor=%d, want 12", cursor, resp.Cursor)
		}
		if _, ok := resp.Resources["custom"]; !ok {
			t.Errorf("resources = %+v, want custom from injected source", resp.Resources)
		}
		if len(resp.Segments) != 1 || resp.Segments[0].BlockedBy != "waiting_for_check" ||
			resp.Segments[0].BlockedDetail == nil || *resp.Segments[0].BlockedDetail != "hook pending" {
			t.Errorf("segments = %+v, want injected waiting_for_check detail", resp.Segments)
		}
	})
}

func TestStatusWithCursorErrorParity(t *testing.T) {
	callBoth := func(t *testing.T, svc *Service, ctx context.Context, req StatusRequest) (statusCursorProblem, statusCursorProblem) {
		t.Helper()
		_, statusErr := svc.Status(ctx, req)
		_, cursor, cursorErr := svc.StatusWithCursor(ctx, req)
		if cursor != 0 {
			t.Errorf("error cursor = %d, want 0", cursor)
		}
		return statusCursorProblemOf(t, statusErr), statusCursorProblemOf(t, cursorErr)
	}

	t.Run("nil service", func(t *testing.T) {
		var svc *Service
		a, b := callBoth(t, svc, context.Background(), StatusRequest{Target: "main"})
		if !reflect.DeepEqual(a, b) {
			t.Errorf("errors differ: Status=%+v StatusWithCursor=%+v", a, b)
		}
		if a.Code != apperr.Internal || a.Status != http.StatusInternalServerError {
			t.Errorf("problem = %+v, want internal 500", a)
		}
	})

	t.Run("disallowed target", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		a, b := callBoth(t, env.svc, context.Background(), StatusRequest{Target: "feature/x"})
		if !reflect.DeepEqual(a, b) {
			t.Errorf("errors differ: Status=%+v StatusWithCursor=%+v", a, b)
		}
		if a.Code != apperr.InvalidArgument || a.Status != http.StatusBadRequest {
			t.Errorf("problem = %+v, want invalid-argument 400", a)
		}
		if a.Extensions["target"] != "feature/x" {
			t.Errorf("target extension = %v, want feature/x", a.Extensions["target"])
		}
	})

	t.Run("missing new target", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		a, b := callBoth(t, env.svc, context.Background(), StatusRequest{Target: "integ/missing"})
		if !reflect.DeepEqual(a, b) {
			t.Errorf("errors differ: Status=%+v StatusWithCursor=%+v", a, b)
		}
		if a.Code != apperr.NotFound || a.Status != http.StatusNotFound {
			t.Errorf("problem = %+v, want not-found 404", a)
		}
	})

	t.Run("invalid existing target", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, func(row *targetRow) {
			invalidAt := env.now
			row.InvalidAt = &invalidAt
		})
		a, b := callBoth(t, env.svc, context.Background(), StatusRequest{Target: "main"})
		if !reflect.DeepEqual(a, b) {
			t.Errorf("errors differ: Status=%+v StatusWithCursor=%+v", a, b)
		}
		if a.Code != apperr.NotFound || a.Status != http.StatusNotFound {
			t.Errorf("problem = %+v, want not-found 404", a)
		}
	})

	t.Run("max targets conflict", func(t *testing.T) {
		env := newStatusTestEnv(t, func(cfg *Config, gh *statusTestGitHub) {
			cfg.MaxTargets = 1
			gh.setBranch("integ/x", "head-x")
		})
		statusTestSeedTarget(t, env, nil)
		a, b := callBoth(t, env.svc, context.Background(), StatusRequest{Target: "integ/x"})
		if !reflect.DeepEqual(a, b) {
			t.Errorf("errors differ: Status=%+v StatusWithCursor=%+v", a, b)
		}
		if a.Code != apperr.Conflict || a.Status != http.StatusConflict || a.Extensions["max_targets"] != 1 {
			t.Errorf("problem = %+v, want conflict with max_targets 1", a)
		}
		if calls := env.gh.branchHeadCalls("integ/x"); calls != 0 {
			t.Errorf("BranchHead calls for rejected target = %d, want 0", calls)
		}
	})

	t.Run("unsupported target recovers same error", func(t *testing.T) {
		env := newStatusTestEnv(t, func(_ *Config, gh *statusTestGitHub) {
			gh.setBranchError("integ/slow", context.DeadlineExceeded)
		})
		a, b := callBoth(t, env.svc, context.Background(), StatusRequest{Target: "integ/slow"})
		if !reflect.DeepEqual(a, b) {
			t.Errorf("errors differ: Status=%+v StatusWithCursor=%+v", a, b)
		}
		if a.Code != apperr.GitHubError || a.Status != http.StatusBadGateway {
			t.Errorf("problem = %+v, want github-error 502", a)
		}
	})

	t.Run("canceled context", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, nil)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		a, b := callBoth(t, env.svc, ctx, StatusRequest{Target: "main"})
		if !reflect.DeepEqual(a, b) {
			t.Errorf("errors differ: Status=%+v StatusWithCursor=%+v", a, b)
		}
		if a.Status != http.StatusInternalServerError {
			t.Errorf("problem = %+v, want base internal problem", a)
		}
	})

	t.Run("project rows isolated", func(t *testing.T) {
		db := newStoreTestDB(t)
		gh := newStatusTestGitHub()
		clk := &statusTestClock{now: statusTestNow}
		envA := newStatusTestEnvOn(t, db, external.Project{ID: 101, Name: "acme/one", Target: "main"}, statusTestConfig(), gh, clk)
		envB := newStatusTestEnvOn(t, db, external.Project{ID: 102, Name: "acme/two", Target: "main"}, statusTestConfig(), gh, clk)
		statusTestSeedTarget(t, envA, func(row *targetRow) { row.LastCursor = 101 })
		statusTestSeedTarget(t, envB, func(row *targetRow) { row.LastCursor = 202 })

		respA, cursorA, err := envA.svc.StatusWithCursor(context.Background(), StatusRequest{Target: "main", Project: "acme/two"})
		if err != nil {
			t.Fatalf("project A StatusWithCursor: %v", err)
		}
		respB, cursorB, err := envB.svc.StatusWithCursor(context.Background(), StatusRequest{Target: "main", Project: "acme/one"})
		if err != nil {
			t.Fatalf("project B StatusWithCursor: %v", err)
		}
		if respA.TargetHead != "target-head" || cursorA != 101 || respA.Cursor != 101 {
			t.Errorf("project A = %+v cursor=%d, want target-head and cursor 101", respA, cursorA)
		}
		if respB.TargetHead != "target-head" || cursorB != 202 || respB.Cursor != 202 {
			t.Errorf("project B = %+v cursor=%d, want target-head and cursor 202", respB, cursorB)
		}
	})
}

func TestStatusWithCursorConcurrentReads(t *testing.T) {
	env := newStatusTestEnv(t, nil)
	statusTestSeedTarget(t, env, func(row *targetRow) {
		row.TargetHead = "concurrent-head"
		row.NextBase = "concurrent-head"
		row.LastLandedHead = "concurrent-head"
		row.LastCursor = 55
	})
	statusTestSeedSegment(t, env, "train/main/concurrent", func(row *segmentRow) {
		row.State = "passed"
	})

	const workers = 16
	var (
		wg   sync.WaitGroup
		errs = make(chan error, workers)
	)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), statusTestHang)
			defer cancel()
			resp, cursor, err := env.svc.StatusWithCursor(ctx, StatusRequest{Target: "main"})
			if err != nil {
				errs <- fmt.Errorf("worker %d: %w", i, err)
				return
			}
			if cursor != 55 || resp.Cursor != 55 || resp.TargetHead != "concurrent-head" {
				errs <- fmt.Errorf("worker %d: snapshot=%+v cursor=%d", i, resp, cursor)
				return
			}
			if len(resp.Segments) != 1 || resp.Segments[0].Branch != "train/main/concurrent" {
				errs <- fmt.Errorf("worker %d: segments=%+v", i, resp.Segments)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}
