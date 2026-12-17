package session

import (
	"context"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

// TestWalkthrough checks the full registration, takeover and rename walkthrough step by step.
func TestWalkthrough(t *testing.T) {
	t.Parallel()
	f := newClaimFixture(t, claimTestStart)
	insertSession(t, f.db, sessionSeed{name: "architect-1", key: "arch-key", registeredAt: claimSeedAt})

	registerStep := func(key, name string, at time.Time, takeover bool) {
		t.Helper()
		res, err := commitRegister(context.Background(), f.svc, name, claim{Key: key, Takeover: takeover})
		if err != nil {
			t.Fatalf("register %s as %s: %v", key, name, err)
		}
		if res.Session.ID != 2 || res.Session.Name != name || !res.Session.RegisteredAt.Equal(at) {
			t.Fatalf("registered session = %+v, want id 2 name %s registered %v", res.Session, name, at)
		}
	}

	registerStep("7f3a", "engineer-1", claimTestStart, false)
	assertStoredSessions(t, f.db,
		wantSessionRow{ID: 1, Name: "architect-1", Key: "arch-key", RegisteredAt: claimSeedAt},
		wantSessionRow{ID: 2, Name: "engineer-1", Key: "7f3a", RegisteredAt: claimTestStart},
	)
	assertDisplacedRows(t, f.db)
	assertLastCall(t, f.svc, "7f3a", claimTestStart, true)
	assertLastCall(t, f.svc, "arch-key", time.Time{}, false)

	f.clock.Advance(5 * time.Minute)
	callAt := claimTestStart.Add(5 * time.Minute)
	f.svc.noteCall("7f3a")
	f.clock.Advance(5 * time.Minute)
	beforeDump := dbtest.Dump(t, f.db)
	beforeCalls := snapshotCalls(f.svc, "7f3a", "88b0")
	_, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{Key: "88b0"})
	when := clock.Local(callAt).Format(time.RFC3339)
	assertRejected(t, f, beforeDump, beforeCalls, err, apperr.NameInUse,
		[]string{"engineer-1", when, "takeover"},
		[]string{
			clock.Local(claimTestStart).Format(time.RFC3339),
			clock.Local(claimTestStart.Add(10 * time.Minute)).Format(time.RFC3339),
		})
	assertStoredSessions(t, f.db,
		wantSessionRow{ID: 1, Name: "architect-1", Key: "arch-key", RegisteredAt: claimSeedAt},
		wantSessionRow{ID: 2, Name: "engineer-1", Key: "7f3a", RegisteredAt: claimTestStart},
	)
	assertDisplacedRows(t, f.db)

	f.clock.Advance(5 * time.Minute)
	takeoverAt := claimTestStart.Add(15 * time.Minute)
	registerStep("c210", "engineer-1", takeoverAt, true)
	assertStoredSessions(t, f.db,
		wantSessionRow{ID: 1, Name: "architect-1", Key: "arch-key", RegisteredAt: claimSeedAt},
		wantSessionRow{ID: 2, Name: "engineer-1", Key: "c210", RegisteredAt: takeoverAt},
	)
	assertDisplacedRows(t, f.db, displacedDBRow{Key: "7f3a", SessionID: 2, At: takeoverAt})
	assertLastCall(t, f.svc, "7f3a", time.Time{}, false)
	assertLastCall(t, f.svc, "c210", takeoverAt, true)

	res, err := commitRename(context.Background(), f.svc, "engineer-9", "", claim{Key: "c210"})
	if err != nil {
		t.Fatalf("rename to engineer-9: %v", err)
	}
	if res.Session.ID != 2 || res.Session.Name != "engineer-9" || !res.Session.RegisteredAt.Equal(takeoverAt) {
		t.Fatalf("renamed session = %+v", res.Session)
	}
	assertStoredSessions(t, f.db,
		wantSessionRow{ID: 1, Name: "architect-1", Key: "arch-key", RegisteredAt: claimSeedAt},
		wantSessionRow{ID: 2, Name: "engineer-9", Key: "c210", RegisteredAt: takeoverAt},
	)
	assertDisplacedRows(t, f.db, displacedDBRow{Key: "7f3a", SessionID: 2, At: takeoverAt})
	assertLastCall(t, f.svc, "c210", takeoverAt, true)

	f.clock.Advance(5 * time.Minute)
	finalAt := claimTestStart.Add(20 * time.Minute)
	res, err = commitRename(context.Background(), f.svc, "engineer-5", "engineer-9", claim{
		Key: "e519", Takeover: true,
	})
	if err != nil {
		t.Fatalf("rename to engineer-5 from engineer-9: %v", err)
	}
	if res.Session.ID != 2 || res.Session.Name != "engineer-5" || !res.Session.RegisteredAt.Equal(finalAt) {
		t.Fatalf("final session = %+v", res.Session)
	}
	if res.Noted != "e519" || res.Displaced != "c210" {
		t.Fatalf("final claimed = %+v", res)
	}
	assertStoredSessions(t, f.db,
		wantSessionRow{ID: 1, Name: "architect-1", Key: "arch-key", RegisteredAt: claimSeedAt},
		wantSessionRow{ID: 2, Name: "engineer-5", Key: "e519", RegisteredAt: finalAt},
	)
	assertDisplacedRows(t, f.db,
		displacedDBRow{Key: "7f3a", SessionID: 2, At: takeoverAt},
		displacedDBRow{Key: "c210", SessionID: 2, At: finalAt},
	)
	assertLastCall(t, f.svc, "7f3a", time.Time{}, false)
	assertLastCall(t, f.svc, "c210", time.Time{}, false)
	assertLastCall(t, f.svc, "e519", finalAt, true)
}
