package notify

import (
	"testing"
	"time"
)

func TestSubscriptionRecheckChannelHandoff(t *testing.T) {
	t.Parallel()
	h := newSubscriptionHarness(t, nil)
	sub, _ := h.open(t, 7, "key-7")
	defer sub.Close()

	if sub.Recheck == nil {
		t.Fatal("Subscription.Recheck = nil, want non-nil")
	}
	ch := h.takeover.channel(t, 0)
	for i := range 3 {
		got := sub.Recheck()
		if got != ch {
			t.Fatalf("Recheck call %d returned channel %p, want %p", i+1, got, ch)
		}
		if channelClosed(got) {
			t.Fatalf("Recheck call %d returned a closed channel while takeover channel is open", i+1)
		}
	}

	h.takeover.closeChannel(t, 0)
	if got := sub.Recheck(); got != ch {
		t.Errorf("first Recheck after close = %p, want closed channel %p", got, ch)
	} else if !channelClosed(got) {
		t.Error("first Recheck after close returned an open channel")
	}
	if got := sub.Recheck(); got != nil {
		t.Errorf("second Recheck after close = %p, want nil", got)
	}
	if got := sub.Recheck(); got != nil {
		t.Errorf("third Recheck after close = %p, want nil", got)
	}
}

func TestSubscriptionDisplacedCleanup(t *testing.T) {
	t.Parallel()
	h := newSubscriptionHarness(t, nil)
	sub, tracked := h.open(t, 7, "key-7")
	st := h.state(t, 7)
	now := h.clock.Now().UTC()
	h.mod.recordWritten(st, tracked, 1, now, now.Add(-time.Second))

	if got := h.mod.countOpenSubscriptions(7); got != 1 {
		t.Fatalf("open count before takeover = %d, want 1", got)
	}
	if got := h.mod.sessionWritten(7, now); len(got) != 1 {
		t.Fatalf("union before takeover = %+v, want 1 entry", got)
	}

	h.takeover.closeChannel(t, 0)
	waitForDisplacedClosed(t, st, tracked)

	if got := h.mod.countOpenSubscriptions(7); got != 0 {
		t.Errorf("open count after takeover = %d, want 0", got)
	}
	if got := subscriptionTableLen(h.mod, 7); got != 1 {
		t.Errorf("table length after takeover = %d, want 1 before Close", got)
	}
	if got := h.mod.sessionWritten(7, now); len(got) != 0 {
		t.Errorf("union after takeover = %+v, want empty", got)
	}
	if records := h.mod.writtenRecords(st, tracked); len(records) != 1 {
		t.Errorf("displaced subscription records before Close = %+v, want 1 retained entry", records)
	}
	if tracked.closed.Load() {
		t.Error("displaced subscription marked closed before Close")
	}

	sub.Close()
	if got := h.takeover.releases.Load(); got != 1 {
		t.Errorf("release calls after Close = %d, want 1", got)
	}
	if got := subscriptionTableLen(h.mod, 7); got != 0 {
		t.Errorf("table length after Close = %d, want 0", got)
	}
	if got := h.mod.countOpenSubscriptions(7); got != 0 {
		t.Errorf("open count after Close = %d, want 0", got)
	}
	if records := h.mod.writtenRecords(st, tracked); len(records) != 0 {
		t.Errorf("written records after Close = %+v, want empty", records)
	}
	if got := h.mod.sessionWritten(7, now); len(got) != 0 {
		t.Errorf("union after Close = %+v, want empty", got)
	}
	sub.Close()
	if got := h.takeover.releases.Load(); got != 1 {
		t.Errorf("release calls after repeated Close = %d, want 1", got)
	}
}

func TestSubscriptionTakeoverCleanupBeforeClose(t *testing.T) {
	t.Parallel()
	h := newSubscriptionHarness(t, nil)
	subA, trackedA := h.open(t, 7, "key-7")
	st := h.state(t, 7)
	now := h.clock.Now().UTC()
	h.mod.recordWritten(st, trackedA, 1, now, now.Add(-time.Second))

	h.takeover.closeChannel(t, 0)
	waitForDisplacedClosed(t, st, trackedA)
	if got := h.mod.countOpenSubscriptions(7); got != 0 {
		t.Fatalf("open count after takeover = %d, want 0", got)
	}
	if got := h.mod.sessionWritten(7, now); len(got) != 0 {
		t.Fatalf("union after takeover = %+v, want empty", got)
	}

	subB, trackedB := h.open(t, 7, "key-7")
	if got := h.mod.countOpenSubscriptions(7); got != 1 {
		t.Errorf("open count with new subscription on new channel = %d, want 1", got)
	}
	if got := subscriptionTableLen(h.mod, 7); got != 2 {
		t.Errorf("table length with old and new subscriptions = %d, want 2", got)
	}
	h.mod.recordWritten(st, trackedB, 2, now, now.Add(-2*time.Second))
	union := h.mod.sessionWritten(7, now)
	if len(union) != 1 {
		t.Fatalf("union with displaced A and active B = %+v, want only B entry", union)
	}
	if _, ok := union[2]; !ok {
		t.Errorf("union missing active B number 2: %+v", union)
	}
	if _, ok := union[1]; ok {
		t.Errorf("union includes displaced A number 1: %+v", union)
	}
	if records := h.mod.writtenRecords(st, trackedA); len(records) != 1 {
		t.Errorf("displaced A records before Close = %+v, want number 1 retained", records)
	}

	subA.Close()
	if got := h.takeover.releases.Load(); got != 1 {
		t.Errorf("release calls after closing A = %d, want 1", got)
	}
	if got := subscriptionTableLen(h.mod, 7); got != 1 {
		t.Errorf("table length after closing A = %d, want 1", got)
	}
	if got := h.mod.countOpenSubscriptions(7); got != 1 {
		t.Errorf("open count after closing A = %d, want 1", got)
	}
	if records := h.mod.writtenRecords(st, trackedA); len(records) != 0 {
		t.Errorf("closed A records = %+v, want empty", records)
	}
	if afterClosingA := h.mod.sessionWritten(7, now); len(afterClosingA) != 1 {
		t.Errorf("union after closing A = %+v, want only B entry", afterClosingA)
	}

	h.mod.recordWritten(st, trackedB, 3, now, now.Add(-3*time.Second))
	union = h.mod.sessionWritten(7, now)
	if len(union) != 2 {
		t.Errorf("union after recording on B = %+v, want 2 entries", union)
	}
	subB.Close()
	if got := h.takeover.releases.Load(); got != 2 {
		t.Errorf("release calls after closing B = %d, want 2", got)
	}
	if got := subscriptionTableLen(h.mod, 7); got != 0 {
		t.Errorf("table length after closing B = %d, want 0", got)
	}
	if got := h.mod.countOpenSubscriptions(7); got != 0 {
		t.Errorf("open count after closing B = %d, want 0", got)
	}
	if records := h.mod.writtenRecords(st, trackedB); len(records) != 0 {
		t.Errorf("closed B records = %+v, want empty", records)
	}
	if afterClosingB := h.mod.sessionWritten(7, now); len(afterClosingB) != 0 {
		t.Errorf("union after closing B = %+v, want empty", afterClosingB)
	}

	h.takeover.closeChannel(t, 1)
	subB.Close()
	if got := h.takeover.releases.Load(); got != 2 {
		t.Errorf("release calls after channel close and repeated Close = %d, want 2", got)
	}
}

func TestSubscriptionCloseDiscardsWrittenAndReleases(t *testing.T) {
	t.Parallel()
	h := newSubscriptionHarness(t, nil)
	sub, tracked := h.open(t, 7, "key-7")
	st := h.state(t, 7)
	now := h.clock.Now().UTC()
	h.mod.recordWritten(st, tracked, 1, now, now.Add(-time.Second))
	h.mod.recordWritten(st, tracked, 2, now, now.Add(-2*time.Second))

	if got := subscriptionTableLen(h.mod, 7); got != 1 {
		t.Fatalf("table length before Close = %d, want 1", got)
	}
	if got := h.mod.countOpenSubscriptions(7); got != 1 {
		t.Fatalf("open count before Close = %d, want 1", got)
	}
	if got := h.mod.writtenRecords(st, tracked); len(got) != 2 {
		t.Fatalf("written records before Close = %+v, want 2", got)
	}
	if got := h.mod.sessionWritten(7, now); len(got) != 2 {
		t.Fatalf("union before Close = %+v, want 2", got)
	}
	if got := h.takeover.releases.Load(); got != 0 {
		t.Fatalf("release calls before Close = %d, want 0", got)
	}

	sub.Close()
	if !tracked.closed.Load() {
		t.Error("subscription closed flag = false after Close")
	}
	if got := h.takeover.releases.Load(); got != 1 {
		t.Errorf("release calls after Close = %d, want 1", got)
	}
	if got := subscriptionTableLen(h.mod, 7); got != 0 {
		t.Errorf("table length after Close = %d, want 0", got)
	}
	if got := h.mod.countOpenSubscriptions(7); got != 0 {
		t.Errorf("open count after Close = %d, want 0", got)
	}
	if got := h.mod.writtenRecords(st, tracked); len(got) != 0 {
		t.Errorf("written records after Close = %+v, want empty", got)
	}
	if got := h.mod.sessionWritten(7, now); len(got) != 0 {
		t.Errorf("union after Close = %+v, want empty", got)
	}

	for i := range 3 {
		sub.Close()
		if got := h.takeover.releases.Load(); got != 1 {
			t.Fatalf("release calls after repeated Close %d = %d, want 1", i+1, got)
		}
		if got := subscriptionTableLen(h.mod, 7); got != 0 {
			t.Fatalf("table length after repeated Close %d = %d, want 0", i+1, got)
		}
		if got := h.mod.writtenRecords(st, tracked); len(got) != 0 {
			t.Fatalf("written records after repeated Close %d = %+v, want empty", i+1, got)
		}
	}
	h.takeover.closeChannel(t, 0)
	if got := h.takeover.releases.Load(); got != 1 {
		t.Errorf("release calls after closing takeover channel after Close = %d, want 1", got)
	}
}
