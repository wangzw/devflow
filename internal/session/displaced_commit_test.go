package session

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"
)

func displacedCallCtx(key string) context.Context {
	ctx, _ := withCall(context.Background(), key)
	return ctx
}

// TestSessionDisplacedCommitRegisterPaths checks that successful register paths close old keys and set the request key.
func TestSessionDisplacedCommitRegisterPaths(t *testing.T) {
	t.Parallel()

	t.Run("fresh registration creates no entry", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		res, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{Key: "new-key"})
		if err != nil {
			t.Fatalf("register: %v", err)
		}
		if res.RequestKey != "new-key" || res.Displaced != "" {
			t.Fatalf("claimed = %+v", res)
		}
		if displacedTableSize(f.svc) != 0 {
			t.Fatalf("table size = %d, want 0", displacedTableSize(f.svc))
		}
	})

	t.Run("current re-register keeps open channel", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "cur-key", registeredAt: claimSeedAt})
		ch, release := f.svc.Displaced(displacedCallCtx("cur-key"))
		defer release()
		res, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{Key: "cur-key"})
		if err != nil {
			t.Fatalf("register: %v", err)
		}
		if res.RequestKey != "cur-key" || res.Displaced != "" {
			t.Fatalf("claimed = %+v", res)
		}
		view, ok := displacedViewOf(f.svc, "cur-key")
		if !ok || view.ch != ch || view.holders != 1 || view.closed {
			t.Fatalf("entry after re-register = %+v (found %v)", view, ok)
		}
		assertChannelOpen(t, ch)
		release()
		if displacedTableSize(f.svc) != 0 {
			t.Fatal("table not empty after release")
		}
	})

	t.Run("explicit takeover closes old key", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "old-key", registeredAt: claimSeedAt})
		oldCh, oldRelease := f.svc.Displaced(displacedCallCtx("old-key"))
		res, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{Key: "new-key", Takeover: true})
		if err != nil {
			t.Fatalf("register: %v", err)
		}
		if res.RequestKey != "new-key" || res.Displaced != "old-key" {
			t.Fatalf("claimed = %+v", res)
		}
		assertChannelClosed(t, oldCh)
		view, ok := displacedViewOf(f.svc, "old-key")
		if !ok || view.ch != oldCh || view.holders != 1 || !view.closed {
			t.Fatalf("old entry after commit = %+v (found %v)", view, ok)
		}
		if _, ok := displacedViewOf(f.svc, "new-key"); ok {
			t.Fatal("request key created a table entry")
		}
		oldRelease()
		if displacedTableSize(f.svc) != 0 {
			t.Fatal("old entry remains after release")
		}
	})

	t.Run("offline reconnect without takeover closes old key", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "old-key", registeredAt: claimSeedAt})
		oldCh, oldRelease := f.svc.Displaced(displacedCallCtx("old-key"))
		res, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{Key: "new-key"})
		if err != nil {
			t.Fatalf("register: %v", err)
		}
		if res.RequestKey != "new-key" || res.Displaced != "old-key" {
			t.Fatalf("claimed = %+v", res)
		}
		assertChannelClosed(t, oldCh)
		view, ok := displacedViewOf(f.svc, "old-key")
		if !ok || view.ch != oldCh || view.holders != 1 || !view.closed {
			t.Fatalf("old entry after commit = %+v (found %v)", view, ok)
		}
		if _, ok := displacedViewOf(f.svc, "new-key"); ok {
			t.Fatal("request key created a table entry")
		}
		oldRelease()
		if displacedTableSize(f.svc) != 0 {
			t.Fatal("old entry remains after release")
		}
	})

	t.Run("displaced key registers with fresh name", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "old-key", registeredAt: claimSeedAt})
		oldCtx := displacedCallCtx("old-key")
		oldCh, oldRelease := f.svc.Displaced(oldCtx)
		if _, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{Key: "new-key", Takeover: true}); err != nil {
			t.Fatalf("takeover register: %v", err)
		}
		assertChannelClosed(t, oldCh)

		res, err := commitRegister(context.Background(), f.svc, "fresh-name", claim{Key: "old-key"})
		if err != nil {
			t.Fatalf("register with displaced key: %v", err)
		}
		if res.RequestKey != "old-key" || res.Displaced != "" {
			t.Fatalf("claimed = %+v", res)
		}
		if _, ok := displacedViewOf(f.svc, "old-key"); ok {
			t.Fatal("closed entry for re-registered displaced key was not removed")
		}
		assertChannelClosed(t, oldCh)
		newCh, newRelease := f.svc.Displaced(oldCtx)
		assertChannelOpen(t, newCh)
		if newCh == oldCh {
			t.Fatal("re-registered displaced key reused the closed channel")
		}
		oldRelease()
		oldRelease()
		view, ok := displacedViewOf(f.svc, "old-key")
		if !ok || view.ch != newCh || view.holders != 1 || view.closed {
			t.Fatalf("new entry after old release = %+v (found %v)", view, ok)
		}
		newRelease()
		if displacedTableSize(f.svc) != 0 {
			t.Fatal("table not empty after release")
		}
	})
}

// TestSessionDisplacedCommitRenamePaths checks that successful rename paths close replaced keys and reclaim closed entries.
func TestSessionDisplacedCommitRenamePaths(t *testing.T) {
	t.Parallel()

	t.Run("current rename keeps open channel", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "cur-key", registeredAt: claimSeedAt})
		ch, release := f.svc.Displaced(displacedCallCtx("cur-key"))
		defer release()
		res, err := commitRename(context.Background(), f.svc, "engineer-9", "", claim{Key: "cur-key"})
		if err != nil {
			t.Fatalf("rename: %v", err)
		}
		if res.RequestKey != "cur-key" || res.Displaced != "" {
			t.Fatalf("claimed = %+v", res)
		}
		view, ok := displacedViewOf(f.svc, "cur-key")
		if !ok || view.ch != ch || view.holders != 1 || view.closed {
			t.Fatalf("entry after rename = %+v (found %v)", view, ok)
		}
		assertChannelOpen(t, ch)
		release()
		if displacedTableSize(f.svc) != 0 {
			t.Fatal("table not empty after release")
		}
	})

	t.Run("unchanged name keeps open channel", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "cur-key", registeredAt: claimSeedAt})
		ch, release := f.svc.Displaced(displacedCallCtx("cur-key"))
		defer release()
		res, err := commitRename(context.Background(), f.svc, "engineer-1", "", claim{Key: "cur-key"})
		if err != nil {
			t.Fatalf("rename: %v", err)
		}
		if res.RequestKey != "cur-key" || res.Displaced != "" {
			t.Fatalf("claimed = %+v", res)
		}
		view, ok := displacedViewOf(f.svc, "cur-key")
		if !ok || view.ch != ch || view.holders != 1 || view.closed {
			t.Fatalf("entry after unchanged rename = %+v (found %v)", view, ok)
		}
		assertChannelOpen(t, ch)
		release()
		if displacedTableSize(f.svc) != 0 {
			t.Fatal("table not empty after release")
		}
	})

	t.Run("reconnect from fresh key closes old key", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "old-key", registeredAt: claimSeedAt})
		oldCh, oldRelease := f.svc.Displaced(displacedCallCtx("old-key"))
		res, err := commitRename(context.Background(), f.svc, "engineer-9", "engineer-1", claim{Key: "new-key"})
		if err != nil {
			t.Fatalf("rename: %v", err)
		}
		if res.RequestKey != "new-key" || res.Displaced != "old-key" {
			t.Fatalf("claimed = %+v", res)
		}
		assertChannelClosed(t, oldCh)
		view, ok := displacedViewOf(f.svc, "old-key")
		if !ok || view.ch != oldCh || view.holders != 1 || !view.closed {
			t.Fatalf("old entry after rename = %+v (found %v)", view, ok)
		}
		if _, ok := displacedViewOf(f.svc, "new-key"); ok {
			t.Fatal("request key created a table entry")
		}
		oldRelease()
		if displacedTableSize(f.svc) != 0 {
			t.Fatal("old entry remains after release")
		}
	})

	t.Run("reconnect from displaced key closes current and reclaims displaced", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "k1", registeredAt: claimSeedAt})
		ctx1 := displacedCallCtx("k1")
		ch1, release1 := f.svc.Displaced(ctx1)
		if _, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{Key: "k2", Takeover: true}); err != nil {
			t.Fatalf("takeover register: %v", err)
		}
		assertChannelClosed(t, ch1)

		ctx2 := displacedCallCtx("k2")
		ch2, release2 := f.svc.Displaced(ctx2)
		f.clock.Advance(31 * time.Minute)
		res, err := commitRename(context.Background(), f.svc, "engineer-9", "engineer-1", claim{Key: "k1"})
		if err != nil {
			t.Fatalf("rename from displaced key: %v", err)
		}
		if res.RequestKey != "k1" || res.Displaced != "k2" {
			t.Fatalf("claimed = %+v", res)
		}
		assertChannelClosed(t, ch2)
		view2, ok := displacedViewOf(f.svc, "k2")
		if !ok || view2.ch != ch2 || view2.holders != 1 || !view2.closed {
			t.Fatalf("k2 entry after rename = %+v (found %v)", view2, ok)
		}
		if _, exists := displacedViewOf(f.svc, "k1"); exists {
			t.Fatal("closed k1 entry was not reclaimed")
		}
		assertChannelClosed(t, ch1)

		newCh1, newRelease1 := f.svc.Displaced(ctx1)
		assertChannelOpen(t, newCh1)
		if newCh1 == ch1 {
			t.Fatal("k1 did not get a new open channel")
		}
		release1()
		release1()
		view1, ok := displacedViewOf(f.svc, "k1")
		if !ok || view1.ch != newCh1 || view1.holders != 1 || view1.closed {
			t.Fatalf("new k1 entry after old release = %+v (found %v)", view1, ok)
		}
		release2()
		if displacedTableSize(f.svc) != 1 {
			t.Fatalf("table size after k2 release = %d, want 1", displacedTableSize(f.svc))
		}
		newRelease1()
		if displacedTableSize(f.svc) != 0 {
			t.Fatal("table not empty after all releases")
		}
	})
}

// TestSessionDisplacedCurrentKeyReclaimed checks that a successful commit replaces a closed channel under the current identifier.
func TestSessionDisplacedCurrentKeyReclaimed(t *testing.T) {
	t.Parallel()

	t.Run("displaced key re-registers under fresh name", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "old-key", registeredAt: claimSeedAt})
		oldCtx := displacedCallCtx("old-key")
		oldCh, oldRelease := f.svc.Displaced(oldCtx)
		if _, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{Key: "new-key", Takeover: true}); err != nil {
			t.Fatalf("takeover register: %v", err)
		}
		assertChannelClosed(t, oldCh)
		if _, ok := displacedViewOf(f.svc, "old-key"); !ok {
			t.Fatal("old entry missing before re-register")
		}

		res, err := commitRegister(context.Background(), f.svc, "fresh-name", claim{Key: "old-key"})
		if err != nil {
			t.Fatalf("re-register under fresh name: %v", err)
		}
		if res.RequestKey != "old-key" {
			t.Fatalf("claimed = %+v", res)
		}
		if _, ok := displacedViewOf(f.svc, "old-key"); ok {
			t.Fatal("closed channel under current key was not reclaimed")
		}
		assertChannelClosed(t, oldCh)
		newCh, newRelease := f.svc.Displaced(oldCtx)
		assertChannelOpen(t, newCh)
		if newCh == oldCh {
			t.Fatal("current key did not get a fresh channel")
		}
		oldRelease()
		view, ok := displacedViewOf(f.svc, "old-key")
		if !ok || view.ch != newCh || view.holders != 1 || view.closed {
			t.Fatalf("fresh entry after old release = %+v (found %v)", view, ok)
		}
		newRelease()
		if displacedTableSize(f.svc) != 0 {
			t.Fatal("table not empty after release")
		}
	})

	t.Run("offline old key becomes current without takeover", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "k1", registeredAt: claimSeedAt})
		ctx1 := displacedCallCtx("k1")
		ch1, release1 := f.svc.Displaced(ctx1)
		if _, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{Key: "k2", Takeover: true}); err != nil {
			t.Fatalf("takeover register: %v", err)
		}
		assertChannelClosed(t, ch1)

		ctx2 := displacedCallCtx("k2")
		ch2, release2 := f.svc.Displaced(ctx2)
		f.clock.Advance(31 * time.Minute)
		res, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{Key: "k1"})
		if err != nil {
			t.Fatalf("reconnect to old key: %v", err)
		}
		if res.RequestKey != "k1" || res.Displaced != "k2" {
			t.Fatalf("claimed = %+v", res)
		}
		assertChannelClosed(t, ch2)
		view2, ok := displacedViewOf(f.svc, "k2")
		if !ok || view2.ch != ch2 || view2.holders != 1 || !view2.closed {
			t.Fatalf("k2 entry after reconnect = %+v (found %v)", view2, ok)
		}
		if _, ok := displacedViewOf(f.svc, "k1"); ok {
			t.Fatal("closed k1 entry was not reclaimed")
		}
		assertChannelClosed(t, ch1)
		newCh1, newRelease1 := f.svc.Displaced(ctx1)
		assertChannelOpen(t, newCh1)
		if newCh1 == ch1 {
			t.Fatal("current key did not get a fresh channel")
		}
		release1()
		release2()
		if displacedTableSize(f.svc) != 1 {
			t.Fatalf("table size = %d, want 1", displacedTableSize(f.svc))
		}
		newRelease1()
		if displacedTableSize(f.svc) != 0 {
			t.Fatal("table not empty after all releases")
		}
	})
}

// TestSessionDisplacedNoAccumulation checks that repeated commits without subscriptions and repeated acquire/release leave no entries.
func TestSessionDisplacedNoAccumulation(t *testing.T) {
	t.Parallel()
	f := newClaimFixture(t, claimTestStart)
	currentName := "engineer-1"
	if _, err := commitRegister(context.Background(), f.svc, currentName, claim{Key: "k-0"}); err != nil {
		t.Fatalf("initial register: %v", err)
	}
	if displacedTableSize(f.svc) != 0 {
		t.Fatalf("table size after initial register = %d, want 0", displacedTableSize(f.svc))
	}

	for i := 1; i <= 20; i++ {
		key := fmt.Sprintf("k-%d", i)
		if _, err := commitRegister(context.Background(), f.svc, currentName, claim{Key: key, Takeover: true}); err != nil {
			t.Fatalf("register %d: %v", i, err)
		}
		if displacedTableSize(f.svc) != 0 {
			t.Fatalf("table size after register %d = %d, want 0", i, displacedTableSize(f.svc))
		}
		nextName := fmt.Sprintf("renamed-%d", i)
		if _, err := commitRename(context.Background(), f.svc, nextName, "", claim{Key: key}); err != nil {
			t.Fatalf("rename %d: %v", i, err)
		}
		currentName = nextName
		if displacedTableSize(f.svc) != 0 {
			t.Fatalf("table size after rename %d = %d, want 0", i, displacedTableSize(f.svc))
		}
	}

	ctx := displacedCallCtx("steady-key")
	for i := 0; i < 100; i++ {
		ch, release := f.svc.Displaced(ctx)
		assertChannelOpen(t, ch)
		release()
		if displacedTableSize(f.svc) != 0 {
			t.Fatalf("table size after acquire/release %d = %d, want 0", i, displacedTableSize(f.svc))
		}
	}
}

// TestSessionDisplacedRollbackLeavesTable checks that failed transactions leave the takeover table unchanged.
func TestSessionDisplacedRollbackLeavesTable(t *testing.T) {
	t.Parallel()

	setup := func(t *testing.T) (*serviceFixture, <-chan struct{}, func(), <-chan struct{}, func()) {
		t.Helper()
		f := newClaimFixture(t, claimTestStart)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "old-key", registeredAt: claimSeedAt})
		oldCh, oldRelease := f.svc.Displaced(displacedCallCtx("old-key"))
		newCh, newRelease := f.svc.Displaced(displacedCallCtx("new-key"))
		f.svc.applyDisplacedCommit("new-key", "")
		assertChannelClosed(t, newCh)
		return f, oldCh, oldRelease, newCh, newRelease
	}

	assertUnchanged := func(t *testing.T, f *serviceFixture, oldCh, newCh <-chan struct{}) {
		t.Helper()
		assertChannelOpen(t, oldCh)
		oldView, ok := displacedViewOf(f.svc, "old-key")
		if !ok || oldView.ch != oldCh || oldView.holders != 1 || oldView.closed {
			t.Fatalf("old entry after failure = %+v (found %v)", oldView, ok)
		}
		assertChannelClosed(t, newCh)
		newView, ok := displacedViewOf(f.svc, "new-key")
		if !ok || newView.ch != newCh || newView.holders != 1 || !newView.closed {
			t.Fatalf("new entry after failure = %+v (found %v)", newView, ok)
		}
		if displacedTableSize(f.svc) != 2 {
			t.Fatalf("table size = %d, want 2", displacedTableSize(f.svc))
		}
	}

	t.Run("do error rolls back", func(t *testing.T) {
		f, oldCh, oldRelease, newCh, newRelease := setup(t)
		sentinel := errors.New("stop after write")
		var inside claimed
		_, err := f.svc.commitClaim(context.Background(), func(tx *gorm.DB) (claimed, error) {
			r, err := f.svc.register(tx, "engineer-1", claim{Key: "new-key"})
			if err != nil {
				return claimed{}, err
			}
			inside = r
			return r, sentinel
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("commitClaim error = %v, want sentinel", err)
		}
		if inside.RequestKey != "new-key" || inside.Displaced != "old-key" {
			t.Fatalf("inside claimed = %+v", inside)
		}
		assertUnchanged(t, f, oldCh, newCh)
		oldRelease()
		newRelease()
		if displacedTableSize(f.svc) != 0 {
			t.Fatal("table not empty after release")
		}
	})

	t.Run("commit failure leaves table", func(t *testing.T) {
		f, oldCh, oldRelease, newCh, newRelease := setup(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var inside claimed
		res, err := f.svc.commitClaim(ctx, func(tx *gorm.DB) (claimed, error) {
			r, err := f.svc.register(tx, "engineer-1", claim{Key: "new-key"})
			if err != nil {
				return claimed{}, err
			}
			inside = r
			cancel()
			return r, nil
		})
		if err == nil {
			t.Fatal("commitClaim succeeded after context cancellation")
		}
		if res != (claimed{}) {
			t.Fatalf("returned claimed = %+v, want zero", res)
		}
		if inside.RequestKey != "new-key" || inside.Displaced != "old-key" {
			t.Fatalf("inside claimed = %+v", inside)
		}
		assertUnchanged(t, f, oldCh, newCh)
		oldRelease()
		newRelease()
		if displacedTableSize(f.svc) != 0 {
			t.Fatal("table not empty after release")
		}
	})
}

// TestSessionDisplacedCommitLeavesUnrelatedKey checks that a successful commit only changes the displaced and request keys, leaving an unrelated key open.
func TestSessionDisplacedCommitLeavesUnrelatedKey(t *testing.T) {
	t.Parallel()

	assertUnrelatedUntouched := func(t *testing.T, f *serviceFixture, ch <-chan struct{}) {
		t.Helper()
		assertChannelOpen(t, ch)
		view, ok := displacedViewOf(f.svc, "unrelated-key")
		if !ok || view.ch != ch || view.holders != 1 || view.closed {
			t.Fatalf("unrelated entry after commit = %+v (found %v)", view, ok)
		}
	}

	t.Run("fresh registration keeps unrelated key open", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		unrelatedCh, unrelatedRelease := f.svc.Displaced(displacedCallCtx("unrelated-key"))
		res, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{Key: "new-key"})
		if err != nil {
			t.Fatalf("register: %v", err)
		}
		if res.RequestKey != "new-key" || res.Displaced != "" {
			t.Fatalf("claimed = %+v", res)
		}
		assertUnrelatedUntouched(t, f, unrelatedCh)
		unrelatedRelease()
		if displacedTableSize(f.svc) != 0 {
			t.Fatal("table not empty after releasing unrelated key")
		}
	})

	t.Run("takeover register keeps unrelated key open", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "old-key", registeredAt: claimSeedAt})
		oldCh, oldRelease := f.svc.Displaced(displacedCallCtx("old-key"))
		unrelatedCh, unrelatedRelease := f.svc.Displaced(displacedCallCtx("unrelated-key"))
		res, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{Key: "new-key", Takeover: true})
		if err != nil {
			t.Fatalf("register: %v", err)
		}
		if res.RequestKey != "new-key" || res.Displaced != "old-key" {
			t.Fatalf("claimed = %+v", res)
		}
		assertChannelClosed(t, oldCh)
		assertUnrelatedUntouched(t, f, unrelatedCh)
		if _, ok := displacedViewOf(f.svc, "new-key"); ok {
			t.Fatal("request key created a table entry")
		}
		oldRelease()
		assertUnrelatedUntouched(t, f, unrelatedCh)
		unrelatedRelease()
		if displacedTableSize(f.svc) != 0 {
			t.Fatal("table not empty after releasing all keys")
		}
	})

	t.Run("rename reconnect keeps unrelated key open", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "old-key", registeredAt: claimSeedAt})
		oldCh, oldRelease := f.svc.Displaced(displacedCallCtx("old-key"))
		unrelatedCh, unrelatedRelease := f.svc.Displaced(displacedCallCtx("unrelated-key"))
		res, err := commitRename(context.Background(), f.svc, "engineer-9", "engineer-1", claim{Key: "new-key"})
		if err != nil {
			t.Fatalf("rename: %v", err)
		}
		if res.RequestKey != "new-key" || res.Displaced != "old-key" {
			t.Fatalf("claimed = %+v", res)
		}
		assertChannelClosed(t, oldCh)
		assertUnrelatedUntouched(t, f, unrelatedCh)
		if _, ok := displacedViewOf(f.svc, "new-key"); ok {
			t.Fatal("request key created a table entry")
		}
		oldRelease()
		assertUnrelatedUntouched(t, f, unrelatedCh)
		unrelatedRelease()
		if displacedTableSize(f.svc) != 0 {
			t.Fatal("table not empty after releasing all keys")
		}
	})
}

// TestSessionDisplacedCommitConcurrent checks concurrent commits, acquires and releases under the race detector.
func TestSessionDisplacedCommitConcurrent(t *testing.T) {
	t.Parallel()
	f := newClaimFixture(t, claimTestStart)
	insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "k-a", registeredAt: claimSeedAt})

	stop := make(chan struct{})
	errs := make(chan error, 16)
	keys := []string{"k-a", "k-b", "k-other"}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for n := 0; ; n++ {
				select {
				case <-stop:
					return
				default:
				}
				ch, release := f.svc.Displaced(displacedCallCtx(keys[(id+n)%len(keys)]))
				if ch == nil {
					errs <- errors.New("nil takeover channel")
					return
				}
				select {
				case <-ch:
				default:
				}
				release()
				if n%2 == 0 {
					release()
				}
			}
		}(i)
	}

	for round := 0; round < 200; round++ {
		nextKey := "k-a"
		oldKey := "k-b"
		if round%2 == 0 {
			nextKey, oldKey = "k-b", "k-a"
		}
		res, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{Key: nextKey, Takeover: true})
		if err != nil {
			close(stop)
			wg.Wait()
			t.Fatalf("round %d register: %v", round, err)
		}
		if res.RequestKey != nextKey || res.Displaced != oldKey {
			close(stop)
			wg.Wait()
			t.Fatalf("round %d claimed = %+v, want request %q displaced %q", round, res, nextKey, oldKey)
		}
	}
	close(stop)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("worker: %v", err)
	}
	if displacedTableSize(f.svc) != 0 {
		t.Fatalf("table size = %d, want 0", displacedTableSize(f.svc))
	}
}
