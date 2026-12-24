package session

import (
	"context"
	"errors"
	"sync"
	"testing"
)

type displacedView struct {
	ch      <-chan struct{}
	holders int
	closed  bool
}

func displacedTableSize(svc *service) int {
	svc.displacedMu.Lock()
	defer svc.displacedMu.Unlock()
	return len(svc.displaced)
}

func displacedViewOf(svc *service, key string) (displacedView, bool) {
	svc.displacedMu.Lock()
	defer svc.displacedMu.Unlock()
	entry, ok := svc.displaced[key]
	if !ok {
		return displacedView{}, false
	}
	return displacedView{ch: entry.ch, holders: entry.holders, closed: entry.closed}, true
}

func assertChannelOpen(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
		t.Fatal("channel is closed, want open")
	default:
	}
}

func assertChannelClosed(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	default:
		t.Fatal("channel is open, want closed")
	}
}

// TestSessionDisplacedSameKeyAndHolders checks channel sharing, holder counting and removal per key.
func TestSessionDisplacedSameKeyAndHolders(t *testing.T) {
	t.Parallel()
	svc := newService(nil, nil, nil)

	ctx, _ := withCall(context.Background(), "key-a")
	ch1, release1 := svc.Displaced(ctx)
	assertChannelOpen(t, ch1)
	view, ok := displacedViewOf(svc, "key-a")
	if !ok || view.ch != ch1 || view.holders != 1 || view.closed {
		t.Fatalf("entry after first call = %+v (found %v)", view, ok)
	}

	ch2, release2 := svc.Displaced(ctx)
	if ch2 != ch1 {
		t.Fatal("second call returned a different channel for the same key")
	}
	view, _ = displacedViewOf(svc, "key-a")
	if view.holders != 2 {
		t.Fatalf("holders = %d, want 2", view.holders)
	}

	release1()
	if displacedTableSize(svc) != 1 {
		t.Fatal("entry removed while one holder remains")
	}
	view, _ = displacedViewOf(svc, "key-a")
	if view.holders != 1 || view.ch != ch1 {
		t.Fatalf("entry after first release = %+v", view)
	}
	assertChannelOpen(t, ch1)

	release2()
	if displacedTableSize(svc) != 0 {
		t.Fatal("entry remains after last holder released")
	}

	otherCtx, _ := withCall(context.Background(), "key-b")
	chB, releaseB := svc.Displaced(otherCtx)
	assertChannelOpen(t, chB)
	if chB == ch1 {
		t.Fatal("different keys share a channel")
	}
	releaseB()

	unknownCtx, _ := withCall(context.Background(), "never-registered")
	chU, releaseU := svc.Displaced(unknownCtx)
	assertChannelOpen(t, chU)
	if chU == ch1 || chU == chB {
		t.Fatal("unknown key reused another key's channel")
	}
	releaseU()
	if displacedTableSize(svc) != 0 {
		t.Fatal("table not empty after releasing all keys")
	}

	chAgain, releaseAgain := svc.Displaced(ctx)
	assertChannelOpen(t, chAgain)
	if chAgain == ch1 {
		t.Fatal("new entry reused the released channel")
	}
	releaseAgain()
	if displacedTableSize(svc) != 0 {
		t.Fatal("table not empty after releasing the new entry")
	}
}

// TestSessionDisplacedReleaseIdempotentAndOwned checks idempotent release and that an old release never touches a newer entry.
func TestSessionDisplacedReleaseIdempotentAndOwned(t *testing.T) {
	t.Parallel()

	t.Run("double release counts once", func(t *testing.T) {
		svc := newService(nil, nil, nil)
		ctx, _ := withCall(context.Background(), "key-a")
		ch, release := svc.Displaced(ctx)
		assertChannelOpen(t, ch)
		entry := svc.displaced["key-a"]
		release()
		release()
		if displacedTableSize(svc) != 0 {
			t.Fatal("table not empty after release")
		}
		if entry.holders != 0 {
			t.Fatalf("holders = %d, want 0", entry.holders)
		}
	})

	t.Run("double release with two holders removes only one", func(t *testing.T) {
		svc := newService(nil, nil, nil)
		ctx, _ := withCall(context.Background(), "key-a")
		ch1, release1 := svc.Displaced(ctx)
		ch2, release2 := svc.Displaced(ctx)
		if ch1 != ch2 {
			t.Fatal("second call returned a different channel for the same key")
		}
		assertChannelOpen(t, ch1)

		release1()
		release1()
		if displacedTableSize(svc) != 1 {
			t.Fatal("entry removed after releasing one of two holders")
		}
		view, ok := displacedViewOf(svc, "key-a")
		if !ok || view.ch != ch1 || view.holders != 1 || view.closed {
			t.Fatalf("entry after double release = %+v (found %v)", view, ok)
		}
		assertChannelOpen(t, ch1)

		release2()
		if displacedTableSize(svc) != 0 {
			t.Fatal("table not empty after last holder released")
		}
	})

	t.Run("old release leaves replacement entry intact", func(t *testing.T) {
		svc := newService(nil, nil, nil)
		ctx, _ := withCall(context.Background(), "key-a")
		oldCh, oldRelease := svc.Displaced(ctx)
		oldEntry := svc.displaced["key-a"]
		svc.applyDisplacedCommit("key-a", "key-a")
		assertChannelClosed(t, oldCh)
		if displacedTableSize(svc) != 0 {
			t.Fatal("closed entry was not removed from the table")
		}

		newCh, newRelease := svc.Displaced(ctx)
		assertChannelOpen(t, newCh)
		if newCh == oldCh {
			t.Fatal("new entry reused the closed channel")
		}
		view, ok := displacedViewOf(svc, "key-a")
		if !ok || view.ch != newCh || view.holders != 1 || view.closed {
			t.Fatalf("new entry = %+v (found %v)", view, ok)
		}

		oldRelease()
		oldRelease()
		view, ok = displacedViewOf(svc, "key-a")
		if !ok || view.ch != newCh || view.holders != 1 || view.closed {
			t.Fatalf("new entry after old release = %+v (found %v)", view, ok)
		}
		if oldEntry.holders != 0 {
			t.Fatalf("old holders = %d, want 0", oldEntry.holders)
		}
		assertChannelOpen(t, newCh)

		newRelease()
		if displacedTableSize(svc) != 0 {
			t.Fatal("table not empty after releasing new entry")
		}
	})

	t.Run("closed entry keeps holders until last release", func(t *testing.T) {
		svc := newService(nil, nil, nil)
		ctx, _ := withCall(context.Background(), "key-a")
		ch1, release1 := svc.Displaced(ctx)
		ch2, release2 := svc.Displaced(ctx)
		svc.applyDisplacedCommit("key-a", "")
		assertChannelClosed(t, ch1)
		assertChannelClosed(t, ch2)

		ch3, release3 := svc.Displaced(ctx)
		if ch3 != ch1 {
			t.Fatal("closed entry returned a different channel")
		}
		assertChannelClosed(t, ch3)
		view, _ := displacedViewOf(svc, "key-a")
		if view.holders != 3 || !view.closed {
			t.Fatalf("entry after closed reacquire = %+v", view)
		}

		release1()
		view, ok := displacedViewOf(svc, "key-a")
		if !ok || view.holders != 2 || !view.closed {
			t.Fatalf("entry after first release = %+v (found %v)", view, ok)
		}
		release2()
		view, ok = displacedViewOf(svc, "key-a")
		if !ok || view.holders != 1 || !view.closed {
			t.Fatalf("entry after second release = %+v (found %v)", view, ok)
		}
		release3()
		if displacedTableSize(svc) != 0 {
			t.Fatal("closed entry remains after last holder released")
		}
	})
}

// TestSessionDisplacedNoKeyAndRestart checks no-key results and that a new service starts with an empty table.
func TestSessionDisplacedNoKeyAndRestart(t *testing.T) {
	t.Parallel()
	svc := newService(nil, nil, nil)
	emptyCtx, _ := withCall(context.Background(), "")

	for name, ctx := range map[string]context.Context{
		"nil context": nil,
		"background":  context.Background(),
		"empty key":   emptyCtx,
	} {
		ch, release := svc.Displaced(ctx)
		if ch == nil {
			t.Fatalf("%s: channel is nil", name)
		}
		assertChannelClosed(t, ch)
		release()
		release()
		if displacedTableSize(svc) != 0 {
			t.Fatalf("%s: no-key call created a table entry", name)
		}
	}

	ctx, _ := withCall(context.Background(), "key-a")
	ch1, release1 := svc.Displaced(ctx)
	assertChannelOpen(t, ch1)

	restarted := newService(nil, nil, nil)
	if displacedTableSize(restarted) != 0 {
		t.Fatal("new service table is not empty")
	}
	ch2, release2 := restarted.Displaced(ctx)
	assertChannelOpen(t, ch2)
	if ch2 == ch1 {
		t.Fatal("restarted service reused the old channel")
	}
	if displacedTableSize(svc) != 1 || displacedTableSize(restarted) != 1 {
		t.Fatal("services do not keep separate tables")
	}

	release1()
	if displacedTableSize(svc) != 0 {
		t.Fatal("old service table not empty after release")
	}
	if displacedTableSize(restarted) != 1 {
		t.Fatal("releasing in the old service changed the new service table")
	}
	assertChannelOpen(t, ch2)
	release2()
	if displacedTableSize(restarted) != 0 {
		t.Fatal("restarted service table not empty after release")
	}
}

// TestSessionDisplacedConcurrentAccess checks concurrent acquire and release of one key leaves no entry or race.
func TestSessionDisplacedConcurrentAccess(t *testing.T) {
	t.Parallel()
	svc := newService(nil, nil, nil)
	ctx, _ := withCall(context.Background(), "shared-key")

	const workers = 16
	const iterations = 200
	start := make(chan struct{})
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			<-start
			for j := 0; j < iterations; j++ {
				ch, release := svc.Displaced(ctx)
				if ch == nil {
					errs <- errors.New("nil channel")
					return
				}
				select {
				case <-ch:
					errs <- errors.New("channel unexpectedly closed")
					return
				default:
				}
				release()
				if (id+j)%3 == 0 {
					release()
				}
			}
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent access: %v", err)
	}
	if displacedTableSize(svc) != 0 {
		t.Fatalf("table size = %d, want 0", displacedTableSize(svc))
	}
}
