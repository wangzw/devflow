package train

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	github "github.com/wangzw/devflow/internal/external/github/rest"
)

// TestArbiterSelfHostedLabels checks label normalization, ordering, and copy isolation.
func TestArbiterSelfHostedLabels(t *testing.T) {
	empty := newArbiter(nil, nil)
	if got := empty.SelfHostedLabels(); got == nil || len(got) != 0 {
		t.Fatalf("SelfHostedLabels() for nil config = %#v; want non-nil empty slice", got)
	}
	a := newArbiter([]string{"linux", "", "gpu", "linux"}, nil)
	got := a.SelfHostedLabels()
	if !reflect.DeepEqual(got, []string{"linux", "gpu"}) {
		t.Fatalf("SelfHostedLabels() = %v; want [linux gpu]", got)
	}
	got[0] = "mutated"
	if again := a.SelfHostedLabels(); !reflect.DeepEqual(again, []string{"linux", "gpu"}) {
		t.Fatalf("SelfHostedLabels() after caller mutation = %v; want [linux gpu]", again)
	}
	var nilArbiter *arbiter
	if got := nilArbiter.SelfHostedLabels(); got != nil {
		t.Fatalf("nil arbiter SelfHostedLabels() = %v; want nil", got)
	}
}

// TestArbiterCapacitySnapshotFailurePreservesState checks fetch errors return no
// snapshot and leave the arbiter's previous snapshot intact.
func TestArbiterCapacitySnapshotFailurePreservesState(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	max := arbiterTestPtr(4)
	a := newArbiter([]string{"linux"}, max)
	a.UpdateSnapshot(arbiterTestSnapshot(map[string]runnerCapacity{"linux": {Online: 4, Busy: 1}}, 2, max))
	before := a.ResourceView()

	runnersErr := errors.New("runners unavailable")
	stub := &arbiterGitHubStub{runnersErr: runnersErr}
	if _, err := fetchCapacitySnapshot(context.Background(), stub, []string{"linux"}, max, now); !errors.Is(err, runnersErr) {
		t.Fatalf("fetchCapacitySnapshot() error = %v; want %v", err, runnersErr)
	}
	arbiterTestRequireResource(t, a.ResourceView()["linux"], before["linux"])
	arbiterTestRequireResource(t, a.ResourceView()[arbiterHostedPool], before[arbiterHostedPool])

	jobsErr := errors.New("jobs unavailable")
	stub = &arbiterGitHubStub{
		runnersStatus: github.RunnerStatus{
			Total:   2,
			ByLabel: map[string]github.LabelCount{"linux": {Online: 2, Busy: 0}},
		},
		inProgressErr: jobsErr,
	}
	if _, err := fetchCapacitySnapshot(context.Background(), stub, []string{"linux"}, max, now); !errors.Is(err, jobsErr) {
		t.Fatalf("fetchCapacitySnapshot() error = %v; want %v", err, jobsErr)
	}
	arbiterTestRequireResource(t, a.ResourceView()["linux"], before["linux"])
	arbiterTestRequireResource(t, a.ResourceView()[arbiterHostedPool], before[arbiterHostedPool])

	if _, err := fetchCapacitySnapshot(context.Background(), nil, []string{"linux"}, max, now); err == nil {
		t.Fatal("fetchCapacitySnapshot(nil client) error = nil; want error")
	}

	stub = &arbiterGitHubStub{
		runnersStatus: github.RunnerStatus{
			Total:   5,
			ByLabel: map[string]github.LabelCount{"linux": {Online: 5, Busy: 2}},
		},
		inProgress: 3,
	}
	snapshot, err := fetchCapacitySnapshot(context.Background(), stub, []string{"linux"}, max, now)
	if err != nil {
		t.Fatalf("fetchCapacitySnapshot() error = %v", err)
	}
	a.UpdateSnapshot(snapshot)
	view := a.ResourceView()
	arbiterTestRequireResource(t, view["linux"], ResourceSnapshot{Online: 5, Busy: 2, Pending: 0, Available: arbiterTestPtr(3)})
	arbiterTestRequireResource(t, view[arbiterHostedPool], ResourceSnapshot{Pending: 0, Available: arbiterTestPtr(1), MaxConcurrentJobs: arbiterTestPtr(4), InProgress: arbiterTestPtr(3)})

	snapshot.SelfHosted["linux"] = runnerCapacity{Online: 99, Busy: 99}
	snapshot.PoolConflicts["linux"] = true
	*snapshot.MaxConcurrentJobs = 99
	view = a.ResourceView()
	arbiterTestRequireResource(t, view["linux"], ResourceSnapshot{Online: 5, Busy: 2, Pending: 0, Available: arbiterTestPtr(3)})
	arbiterTestRequireResource(t, view[arbiterHostedPool], ResourceSnapshot{Pending: 0, Available: arbiterTestPtr(1), MaxConcurrentJobs: arbiterTestPtr(4), InProgress: arbiterTestPtr(3)})
}

// TestArbiterResourceBlocked checks runtime blocking details for conflicts,
// active reservations, and insufficient capacity.
func TestArbiterResourceBlocked(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

	t.Run("fits and conflict details", func(t *testing.T) {
		a := newArbiter([]string{"linux"}, nil)
		snapshot := arbiterTestSnapshot(map[string]runnerCapacity{"linux": {Online: 2, Busy: 0}}, 0, nil)
		a.UpdateSnapshot(snapshot)
		seg := segmentRow{ID: 1, Target: "main", Kind: "segment", AcceptedAt: now}
		if blocked, detail := a.resourceBlocked(seg); blocked || detail != "" {
			t.Fatalf("resourceBlocked(fitting) = (%v, %q); want (false, \"\")", blocked, detail)
		}

		a.UpdateSnapshot(arbiterTestSnapshot(map[string]runnerCapacity{"linux": {Online: 0, Busy: 0}}, 0, nil))
		if blocked, detail := a.resourceBlocked(seg); !blocked || detail != "pool=linux demand=1 available=0" {
			t.Fatalf("resourceBlocked(no capacity) = (%v, %q); want (true, pool=linux demand=1 available=0)", blocked, detail)
		}

		conflictSnapshot := arbiterTestSnapshot(map[string]runnerCapacity{"linux": {Online: 2, Busy: 0}}, 0, nil)
		conflictSnapshot.PoolConflicts["linux"] = true
		a.UpdateSnapshot(conflictSnapshot)
		if blocked, detail := a.resourceBlocked(seg); !blocked || detail != arbiterPoolConflictDetail {
			t.Fatalf("resourceBlocked(conflict pool) = (%v, %q); want (true, %q)", blocked, detail, arbiterPoolConflictDetail)
		}
	})

	t.Run("hosted limit detail", func(t *testing.T) {
		a := newArbiter(nil, arbiterTestPtr(1))
		a.UpdateSnapshot(arbiterTestSnapshot(nil, 1, arbiterTestPtr(1)))
		seg := segmentRow{ID: 4, Target: "main", Kind: "segment", AcceptedAt: now}
		if blocked, detail := a.resourceBlocked(seg); !blocked || detail != "pool=hosted demand=1 available=0" {
			t.Fatalf("resourceBlocked(hosted full) = (%v, %q); want (true, pool=hosted demand=1 available=0)", blocked, detail)
		}
	})

	t.Run("job conflict and reservation precedence", func(t *testing.T) {
		a := newArbiter([]string{"linux", "gpu"}, nil)
		snapshot := arbiterTestSnapshot(map[string]runnerCapacity{
			"linux": {Online: 2, Busy: 0},
			"gpu":   {Online: 2, Busy: 0},
		}, 0, nil)
		a.UpdateSnapshot(snapshot)
		a.ObserveJobs("main", 1, 10, []github.Job{{ID: 1, Status: "in_progress", Labels: []string{"self-hosted", "linux", "gpu"}}}, now)
		conflicted := segmentRow{ID: 1, Target: "main", Kind: "segment", AcceptedAt: now}
		if blocked, detail := a.resourceBlocked(conflicted); !blocked || detail != arbiterPoolConflictDetail {
			t.Fatalf("resourceBlocked(conflicted segment) = (%v, %q); want (true, %q)", blocked, detail, arbiterPoolConflictDetail)
		}
		healthy := segmentRow{ID: 2, Target: "main", Kind: "segment", AcceptedAt: now.Add(time.Second)}
		if blocked, detail := a.resourceBlocked(healthy); blocked || detail != "" {
			t.Fatalf("resourceBlocked(healthy segment) = (%v, %q); want (false, \"\")", blocked, detail)
		}

		a.Submit(segmentCandidate{Target: "main", SegmentID: 3, Kind: "segment", AcceptedAt: now, Pools: map[string]int{"linux": 1}})
		results := a.Admit(now)
		if len(results) != 1 || !results[0].Granted {
			t.Fatalf("Admit() = %+v; want granted", results)
		}
		a.UpdateSnapshot(arbiterTestSnapshot(map[string]runnerCapacity{
			"linux": {Online: 0, Busy: 0},
			"gpu":   {Online: 0, Busy: 0},
		}, 0, nil))
		reserved := segmentRow{ID: 3, Target: "main", Kind: "segment", AcceptedAt: now}
		if blocked, detail := a.resourceBlocked(reserved); blocked || detail != "" {
			t.Fatalf("resourceBlocked(reserved segment) = (%v, %q); want (false, \"\")", blocked, detail)
		}
	})

	t.Run("nil arbiter", func(t *testing.T) {
		var a *arbiter
		if blocked, detail := a.resourceBlocked(segmentRow{ID: 1, Target: "main"}); blocked || detail != "" {
			t.Fatalf("nil resourceBlocked() = (%v, %q); want (false, \"\")", blocked, detail)
		}
	})
}

// TestArbiterCleanupTarget checks cleanupTarget removes only the named target's state.
func TestArbiterCleanupTarget(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	a := newArbiter([]string{"linux", "gpu"}, nil)
	a.UpdateSnapshot(arbiterTestSnapshot(map[string]runnerCapacity{
		"linux": {Online: 4, Busy: 0},
		"gpu":   {Online: 4, Busy: 0},
	}, 0, nil))

	a.ObserveJobs("main", 1, 10, []github.Job{{ID: 1, Status: "in_progress", Labels: []string{"self-hosted", "linux"}}}, now)
	a.Submit(segmentCandidate{Target: "main", SegmentID: 1, Kind: "segment", AcceptedAt: now, Pools: map[string]int{"linux": 1}})
	if results := a.Admit(now); len(results) != 1 || !results[0].Granted {
		t.Fatalf("main Admit() = %+v; want granted", results)
	}
	a.ObserveJobs("main", 2, 11, []github.Job{{ID: 2, Status: "in_progress", Labels: []string{"self-hosted", "linux", "gpu"}}}, now)

	a.ObserveJobs("integ", 1, 20, []github.Job{{ID: 3, Status: "in_progress", Labels: []string{"self-hosted", "linux"}}}, now)
	a.Submit(segmentCandidate{Target: "integ", SegmentID: 1, Kind: "segment", AcceptedAt: now, Pools: map[string]int{"linux": 1}})
	if results := a.Admit(now); len(results) != 1 || !results[0].Granted {
		t.Fatalf("integ Admit() = %+v; want granted", results)
	}
	a.Submit(segmentCandidate{Target: "main", SegmentID: 3, Kind: "segment", AcceptedAt: now, Pools: map[string]int{"linux": 1}})

	if !a.TracksSegment("main", 1) || !a.TracksSegment("main", 2) || a.queuedCount() != 1 {
		t.Fatalf("pre-cleanup state main tracked=(%v,%v) queued=%d; want true,true,1",
			a.TracksSegment("main", 1), a.TracksSegment("main", 2), a.queuedCount())
	}

	a.cleanupTarget("main")
	if a.TracksSegment("main", 1) || a.TracksSegment("main", 2) || a.TracksSegment("main", 3) {
		t.Fatal("cleanupTarget left main segment state tracked")
	}
	if a.queuedCount() != 0 {
		t.Fatalf("queuedCount() after cleanupTarget = %d; want 0", a.queuedCount())
	}
	if !a.TracksSegment("integ", 1) {
		t.Fatal("cleanupTarget removed integ reservation")
	}
	arbiterTestRequireResource(t, a.ResourceView()["linux"], ResourceSnapshot{Online: 4, Busy: 0, Pending: 1, Available: arbiterTestPtr(3)})

	a.Submit(segmentCandidate{Target: "main", SegmentID: 4, Kind: "segment", AcceptedAt: now, Pools: map[string]int{"linux": 1}})
	results := a.Admit(now)
	if len(results) != 1 || !results[0].Granted {
		t.Fatalf("Admit() after cleanup = %+v; want granted", results)
	}

	a.cleanupTarget("")
	if !a.TracksSegment("integ", 1) {
		t.Fatal("cleanupTarget(\"\") changed state")
	}
}

// TestArbiterDuplicateSubmit checks duplicate submission replaces queued
// candidates and ignores submissions for already reserved segments.
func TestArbiterDuplicateSubmit(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	a := newArbiter([]string{"linux"}, nil)
	a.UpdateSnapshot(arbiterTestSnapshot(map[string]runnerCapacity{"linux": {Online: 3, Busy: 0}}, 0, nil))
	a.Submit(segmentCandidate{Target: "main", SegmentID: 1, Kind: "segment", AcceptedAt: now, Pools: map[string]int{"linux": 1}})
	a.Submit(segmentCandidate{Target: "main", SegmentID: 1, Kind: "urgent", AcceptedAt: now.Add(time.Second), Pools: map[string]int{"linux": 2}})
	if got := a.queuedCount(); got != 1 {
		t.Fatalf("queuedCount() after duplicate submit = %d; want 1", got)
	}
	results := a.Admit(now)
	if len(results) != 1 || results[0].SegmentID != 1 || !results[0].Granted || !reflect.DeepEqual(results[0].Pools, map[string]int{"linux": 2}) {
		t.Fatalf("Admit() = %+v; want one granted decision with linux demand 2", results)
	}
	a.Submit(segmentCandidate{Target: "main", SegmentID: 1, Kind: "segment", AcceptedAt: now, Pools: map[string]int{"linux": 1}})
	if got := a.queuedCount(); got != 0 {
		t.Fatalf("queuedCount() after reserved submit = %d; want 0", got)
	}
	arbiterTestRequireResource(t, a.ResourceView()["linux"], ResourceSnapshot{Online: 3, Busy: 0, Pending: 2, Available: arbiterTestPtr(1)})
	if reservation, ok := arbiterTestReservation(a, "main", 1, "linux"); !ok || reservation.Demand != 2 {
		t.Fatalf("reservation after duplicate submit = %+v ok=%v; want demand 2", reservation, ok)
	}
}

// TestArbiterInstanceIsolation checks two arbiter instances with identical
// target names do not share state.
func TestArbiterInstanceIsolation(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	a := newArbiter([]string{"linux"}, nil)
	b := newArbiter([]string{"linux"}, nil)
	a.UpdateSnapshot(arbiterTestSnapshot(map[string]runnerCapacity{"linux": {Online: 2, Busy: 0}}, 0, nil))
	b.UpdateSnapshot(arbiterTestSnapshot(map[string]runnerCapacity{"linux": {Online: 1, Busy: 0}}, 0, nil))

	a.ObserveJobs("main", 1, 10, []github.Job{{ID: 1, Status: "in_progress", Labels: []string{"self-hosted", "linux"}}}, now)
	a.Submit(segmentCandidate{Target: "main", SegmentID: 1, AcceptedAt: now, Pools: map[string]int{"linux": 1}})
	b.Submit(segmentCandidate{Target: "main", SegmentID: 1, AcceptedAt: now, Pools: map[string]int{"linux": 1}})
	if results := a.Admit(now); len(results) != 1 || !results[0].Granted {
		t.Fatalf("a.Admit() = %+v; want granted", results)
	}
	if results := b.Admit(now); len(results) != 1 || !results[0].Granted {
		t.Fatalf("b.Admit() = %+v; want granted", results)
	}
	a.UpdateSnapshot(arbiterTestSnapshot(map[string]runnerCapacity{"linux": {Online: 2, Busy: 1}}, 0, nil))
	a.ObserveJobs("main", 1, 10, []github.Job{{ID: 1, Status: "in_progress", Labels: []string{"self-hosted", "linux"}}}, now)
	b.Release("main", 1)
	if !a.TracksSegment("main", 1) || b.TracksSegment("main", 1) {
		t.Fatalf("isolation after b.Release: a tracked=%v b tracked=%v; want true,false", a.TracksSegment("main", 1), b.TracksSegment("main", 1))
	}
	arbiterTestRequireResource(t, a.ResourceView()["linux"], ResourceSnapshot{Online: 2, Busy: 1, Pending: 0, Available: arbiterTestPtr(1)})
	arbiterTestRequireResource(t, b.ResourceView()["linux"], ResourceSnapshot{Online: 1, Busy: 0, Pending: 0, Available: arbiterTestPtr(1)})

	a.UpdateSnapshot(arbiterTestSnapshot(map[string]runnerCapacity{"linux": {Online: 3, Busy: 1}}, 0, nil))
	arbiterTestRequireResource(t, b.ResourceView()["linux"], ResourceSnapshot{Online: 1, Busy: 0, Pending: 0, Available: arbiterTestPtr(1)})
}

// TestArbiterRestoreReservation checks restore replacement, demand-history
// fallback, and timestamp normalization.
func TestArbiterRestoreReservation(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	a := newArbiter([]string{"linux"}, nil)
	a.UpdateSnapshot(arbiterTestSnapshot(map[string]runnerCapacity{"linux": {Online: 3, Busy: 0}}, 0, nil))

	a.RestoreReservation("main", 1, "segment", now, nil, now)
	if a.TracksSegment("main", 1) {
		t.Fatal("RestoreReservation with no pools or history created reservations")
	}

	a.ObserveJobs("main", 99, 5, []github.Job{{ID: 1, Status: "in_progress", Labels: []string{"self-hosted", "linux"}}}, now)
	restoredAt := now.Add(time.Minute)
	a.RestoreReservation("main", 1, "segment", now, nil, restoredAt)
	reservation, ok := arbiterTestReservation(a, "main", 1, "linux")
	if !ok || reservation.State != arbiterPendingState || reservation.Demand != 1 || !reservation.CreatedAt.Equal(restoredAt) {
		t.Fatalf("restored reservation = %+v ok=%v; want pending demand 1 at %v", reservation, ok, restoredAt)
	}

	a.RestoreReservation("main", 1, "urgent", now.Add(time.Hour), map[string]int{"linux": 2}, restoredAt.Add(time.Minute))
	if got := arbiterTestReservationCount(a); got != 1 {
		t.Fatalf("reservation count after replacement = %d; want 1", got)
	}
	reservation, ok = arbiterTestReservation(a, "main", 1, "linux")
	if !ok || reservation.Demand != 2 || !reservation.CreatedAt.Equal(restoredAt.Add(time.Minute)) {
		t.Fatalf("replaced reservation = %+v ok=%v; want demand 2 at %v", reservation, ok, restoredAt.Add(time.Minute))
	}
	arbiterTestRequireResource(t, a.ResourceView()["linux"], ResourceSnapshot{Online: 3, Busy: 0, Pending: 2, Available: arbiterTestPtr(1)})
	if blocked, detail := a.resourceBlocked(segmentRow{ID: 1, Target: "main", Kind: "segment", AcceptedAt: now}); blocked || detail != "" {
		t.Fatalf("resourceBlocked(restored reservation) = (%v, %q); want (false, \"\")", blocked, detail)
	}
}

// TestArbiterHostedConcurrencyLimit checks hosted admission stops at the configured limit.
func TestArbiterHostedConcurrencyLimit(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	a := newArbiter(nil, arbiterTestPtr(2))
	a.UpdateSnapshot(arbiterTestSnapshot(nil, 1, arbiterTestPtr(2)))
	for i := 1; i <= 3; i++ {
		a.Submit(segmentCandidate{Target: "main", SegmentID: i, AcceptedAt: now.Add(time.Duration(i) * time.Second), Pools: map[string]int{"hosted": 1}})
	}
	results := a.Admit(now)
	if len(results) != 3 {
		t.Fatalf("Admit() returned %d decisions; want 3", len(results))
	}
	if !results[0].Granted || results[1].Granted || results[2].Granted {
		t.Fatalf("Admit() decisions = %+v; want only first granted", results)
	}
	if results[1].BlockedDetail != "pool=hosted demand=1 available=0" || results[2].BlockedDetail != "pool=hosted demand=1 available=0" {
		t.Fatalf("blocked details = %q, %q; want pool=hosted demand=1 available=0", results[1].BlockedDetail, results[2].BlockedDetail)
	}
	arbiterTestRequireResource(t, a.ResourceView()["hosted"], ResourceSnapshot{Pending: 1, Available: arbiterTestPtr(0), MaxConcurrentJobs: arbiterTestPtr(2), InProgress: arbiterTestPtr(1)})

	a.Release("main", 1)
	a.Submit(segmentCandidate{Target: "main", SegmentID: 2, AcceptedAt: now.Add(time.Minute), Pools: map[string]int{"hosted": 1}})
	again := a.Admit(now.Add(time.Minute))
	if len(again) != 1 || !again[0].Granted || again[0].SegmentID != 2 {
		t.Fatalf("Admit() after release = %+v; want segment 2 granted", again)
	}
}

// TestArbiterNilSafety checks nil-receiver methods return zero values without panicking.
func TestArbiterNilSafety(t *testing.T) {
	var a *arbiter
	now := time.Now()
	a.UpdateSnapshot(capacitySnapshot{})
	a.Submit(segmentCandidate{Target: "main", SegmentID: 1})
	if got := a.Admit(now); got != nil {
		t.Fatalf("nil Admit() = %+v; want nil", got)
	}
	a.ObserveJobs("main", 1, 1, []github.Job{{ID: 1}}, now)
	a.RestoreReservation("main", 1, "segment", now, nil, now)
	if err := a.ReconcileExpired("main", []segmentCandidate{{Target: "main", SegmentID: 1}}, nil, func(int) (bool, error) { return true, nil }); err != nil {
		t.Fatalf("nil ReconcileExpired() error = %v", err)
	}
	if got := a.ExpiredCandidates("main"); got != nil {
		t.Fatalf("nil ExpiredCandidates() = %+v; want nil", got)
	}
	a.Release("main", 1)
	if got := a.ExpirePending(now, time.Second); got != nil {
		t.Fatalf("nil ExpirePending() = %+v; want nil", got)
	}
	a.Rebuild(nil, capacitySnapshot{})
	if got := a.ResourceView(); got != nil {
		t.Fatalf("nil ResourceView() = %+v; want nil", got)
	}
	a.cleanupTarget("main")
	if got := a.queuedCount(); got != 0 {
		t.Fatalf("nil queuedCount() = %d; want 0", got)
	}
	if a.TracksSegment("main", 1) {
		t.Fatal("nil TracksSegment() = true; want false")
	}
}
