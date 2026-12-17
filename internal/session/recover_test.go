package session

import (
	"context"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

// TestRecoverRetryAfterLostResponse checks that retrying a completed reconnect succeeds without changes.
func TestRecoverRetryAfterLostResponse(t *testing.T) {
	t.Parallel()
	for _, takeover := range []bool{false, true} {
		t.Run("takeover="+boolName(takeover), func(t *testing.T) {
			f := newClaimFixture(t, claimTestStart)
			project := f.ext.addProject("acme/app")
			id := insertSession(t, f.db, sessionSeed{
				name: "engineer-5", key: "new-key", project: project.ID, directory: "/work", registeredAt: claimSeedAt,
			})
			insertDisplacedKey(t, f.db, "old-key", id, claimSeedAt)
			f.svc.noteCall("new-key")
			f.clock.Advance(10 * time.Minute)
			beforeDump := dbtest.Dump(t, f.db)
			beforeCalls := snapshotCalls(f.svc, "new-key")
			res, err := commitRename(context.Background(), f.svc, "engineer-5", "engineer-1", claim{
				Key: "new-key", Takeover: takeover,
			})
			if err != nil {
				t.Fatalf("retry rename: %v", err)
			}
			if res.Session != (Session{ID: 1, Name: "engineer-5", Project: project.ID, Directory: "/work", RegisteredAt: claimSeedAt}) {
				t.Fatalf("session = %+v", res.Session)
			}
			if res.Project != project || res.Noted != "" || res.Displaced != "" {
				t.Fatalf("claimed = %+v", res)
			}
			if after := dbtest.Dump(t, f.db); after != beforeDump {
				t.Fatalf("database changed on retry")
			}
			assertCallSnapshot(t, f.svc, beforeCalls)
			if clones := f.ext.addCloneCalls(); len(clones) != 0 {
				t.Fatalf("AddClone calls = %+v, want none", clones)
			}
		})
	}
}

// TestRecoverMiscreatedSession checks recovery after a new name was registered before reconnecting.
func TestRecoverMiscreatedSession(t *testing.T) {
	t.Parallel()
	f := newClaimFixture(t, claimTestStart)
	insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "orig-key", registeredAt: claimSeedAt})

	if _, err := commitRegister(context.Background(), f.svc, "engineer-5", claim{Key: "mis-key"}); err != nil {
		t.Fatalf("miscreated register: %v", err)
	}
	assertStoredSessions(t, f.db,
		wantSessionRow{ID: 1, Name: "engineer-1", Key: "orig-key", RegisteredAt: claimSeedAt},
		wantSessionRow{ID: 2, Name: "engineer-5", Key: "mis-key", RegisteredAt: claimTestStart},
	)

	beforeDump := dbtest.Dump(t, f.db)
	beforeCalls := snapshotCalls(f.svc, "mis-key", "orig-key")
	_, err := commitRename(context.Background(), f.svc, "engineer-5", "engineer-1", claim{Key: "mis-key"})
	assertRejected(t, f, beforeDump, beforeCalls, err, apperr.AlreadyRegistered,
		[]string{"engineer-5", "engineer-1", "is still another session", "was not recovered"}, nil)

	if _, err = commitRename(context.Background(), f.svc, "engineer-temp", "", claim{Key: "mis-key"}); err != nil {
		t.Fatalf("rename miscreated away: %v", err)
	}
	assertStoredSessions(t, f.db,
		wantSessionRow{ID: 1, Name: "engineer-1", Key: "orig-key", RegisteredAt: claimSeedAt},
		wantSessionRow{ID: 2, Name: "engineer-temp", Key: "mis-key", RegisteredAt: claimTestStart},
	)

	f.svc.noteCall("orig-key")
	f.clock.Advance(10 * time.Minute)
	now := claimTestStart.Add(10 * time.Minute)
	when := clock.Local(claimTestStart).Format(time.RFC3339)

	beforeDump = dbtest.Dump(t, f.db)
	beforeCalls = snapshotCalls(f.svc, "new-key", "orig-key", "mis-key")
	_, err = commitRename(context.Background(), f.svc, "engineer-5", "engineer-1", claim{Key: "new-key"})
	assertRejected(t, f, beforeDump, beforeCalls, err, apperr.NameInUse,
		[]string{"engineer-1", when, "takeover"}, nil)

	res, err := commitRename(context.Background(), f.svc, "engineer-5", "engineer-1", claim{
		Key: "new-key", Takeover: true,
	})
	if err != nil {
		t.Fatalf("final rename: %v", err)
	}
	if res.Session.ID != 1 || res.Session.Name != "engineer-5" || !res.Session.RegisteredAt.Equal(now) {
		t.Fatalf("session = %+v", res.Session)
	}
	if res.Noted != "new-key" || res.Displaced != "orig-key" {
		t.Fatalf("claimed = %+v", res)
	}
	assertStoredSessions(t, f.db,
		wantSessionRow{ID: 1, Name: "engineer-5", Key: "new-key", RegisteredAt: now},
		wantSessionRow{ID: 2, Name: "engineer-temp", Key: "mis-key", RegisteredAt: claimTestStart},
	)
	assertDisplacedRows(t, f.db, displacedDBRow{Key: "orig-key", SessionID: 1, At: now})
	assertLastCall(t, f.svc, "orig-key", time.Time{}, false)
	assertLastCall(t, f.svc, "new-key", now, true)
}

// TestRecoverAfterClosingMisuser checks that the original key can register again after the misuser closes.
func TestRecoverAfterClosingMisuser(t *testing.T) {
	t.Parallel()
	f := newClaimFixture(t, claimTestStart)
	insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "orig-key", registeredAt: claimSeedAt})
	f.svc.noteCall("orig-key")
	f.clock.Advance(10 * time.Minute)
	now := claimTestStart.Add(10 * time.Minute)
	if _, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{
		Key: "mis-key", Takeover: true,
	}); err != nil {
		t.Fatalf("misuser takeover: %v", err)
	}
	assertDisplacedRows(t, f.db, displacedDBRow{Key: "orig-key", SessionID: 1, At: now})
	assertLastCall(t, f.svc, "mis-key", now, true)

	when := clock.Local(now).Format(time.RFC3339)
	beforeDump := dbtest.Dump(t, f.db)
	beforeCalls := snapshotCalls(f.svc, "orig-key", "mis-key")
	_, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{Key: "orig-key"})
	assertRejected(t, f, beforeDump, beforeCalls, err, apperr.NameInUse,
		[]string{"engineer-1", when, "takeover"}, nil)

	res, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{
		Key: "orig-key", Takeover: true,
	})
	if err != nil {
		t.Fatalf("original register: %v", err)
	}
	if res.Session.ID != 1 || res.Session.Name != "engineer-1" || !res.Session.RegisteredAt.Equal(now) {
		t.Fatalf("session = %+v", res.Session)
	}
	if res.Noted != "orig-key" || res.Displaced != "mis-key" {
		t.Fatalf("claimed = %+v", res)
	}
	assertStoredSessions(t, f.db, wantSessionRow{
		ID: 1, Name: "engineer-1", Key: "orig-key", RegisteredAt: now,
	})
	assertDisplacedRows(t, f.db, displacedDBRow{Key: "mis-key", SessionID: 1, At: now})
	assertLastCall(t, f.svc, "mis-key", time.Time{}, false)
	assertLastCall(t, f.svc, "orig-key", now, true)
}

// TestRecoverMisuserRenamed checks reconnecting with the new name of a misuser that renamed.
func TestRecoverMisuserRenamed(t *testing.T) {
	t.Parallel()
	f := newClaimFixture(t, claimTestStart)
	insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "orig-key", registeredAt: claimSeedAt})
	f.svc.noteCall("orig-key")
	if _, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{
		Key: "mis-key", Takeover: true,
	}); err != nil {
		t.Fatalf("misuser takeover: %v", err)
	}
	if _, err := commitRename(context.Background(), f.svc, "engineer-9", "", claim{Key: "mis-key"}); err != nil {
		t.Fatalf("misuser rename: %v", err)
	}
	assertStoredSessions(t, f.db, wantSessionRow{
		ID: 1, Name: "engineer-9", Key: "mis-key", RegisteredAt: claimTestStart,
	})
	assertDisplacedRows(t, f.db, displacedDBRow{Key: "orig-key", SessionID: 1, At: claimTestStart})

	when := clock.Local(claimTestStart).Format(time.RFC3339)
	beforeDump := dbtest.Dump(t, f.db)
	beforeCalls := snapshotCalls(f.svc, "orig-key", "mis-key")
	_, err := commitRename(context.Background(), f.svc, "engineer-1", "engineer-9", claim{Key: "orig-key"})
	assertRejected(t, f, beforeDump, beforeCalls, err, apperr.NameInUse,
		[]string{"engineer-9", when, "takeover"}, nil)

	res, err := commitRename(context.Background(), f.svc, "engineer-1", "engineer-9", claim{
		Key: "orig-key", Takeover: true,
	})
	if err != nil {
		t.Fatalf("original rename back: %v", err)
	}
	if res.Session.ID != 1 || res.Session.Name != "engineer-1" || !res.Session.RegisteredAt.Equal(claimTestStart) {
		t.Fatalf("session = %+v", res.Session)
	}
	if res.Noted != "orig-key" || res.Displaced != "mis-key" {
		t.Fatalf("claimed = %+v", res)
	}
	assertStoredSessions(t, f.db, wantSessionRow{
		ID: 1, Name: "engineer-1", Key: "orig-key", RegisteredAt: claimTestStart,
	})
	assertDisplacedRows(t, f.db, displacedDBRow{Key: "mis-key", SessionID: 1, At: claimTestStart})
	assertLastCall(t, f.svc, "mis-key", time.Time{}, false)
	assertLastCall(t, f.svc, "orig-key", claimTestStart, true)
}

// TestRecoverAfterEmptySessionCreated checks recovery after the original key created an empty session.
func TestRecoverAfterEmptySessionCreated(t *testing.T) {
	t.Parallel()
	f := newClaimFixture(t, claimTestStart)
	insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "orig-key", registeredAt: claimSeedAt})
	f.svc.noteCall("orig-key")
	if _, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{
		Key: "mis-key", Takeover: true,
	}); err != nil {
		t.Fatalf("misuser takeover: %v", err)
	}
	if _, err := commitRename(context.Background(), f.svc, "engineer-9", "", claim{Key: "mis-key"}); err != nil {
		t.Fatalf("misuser rename: %v", err)
	}
	if _, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{Key: "orig-key"}); err != nil {
		t.Fatalf("register empty session: %v", err)
	}
	assertStoredSessions(t, f.db,
		wantSessionRow{ID: 1, Name: "engineer-9", Key: "mis-key", RegisteredAt: claimTestStart},
		wantSessionRow{ID: 2, Name: "engineer-1", Key: "orig-key", RegisteredAt: claimTestStart},
	)
	assertDisplacedRows(t, f.db)

	beforeDump := dbtest.Dump(t, f.db)
	beforeCalls := snapshotCalls(f.svc, "orig-key", "mis-key")
	_, err := commitRename(context.Background(), f.svc, "engineer-1", "engineer-9", claim{Key: "orig-key"})
	assertRejected(t, f, beforeDump, beforeCalls, err, apperr.AlreadyRegistered,
		[]string{"engineer-1", "engineer-9", "is still another session", "was not recovered"}, nil)

	if _, err = commitRename(context.Background(), f.svc, "engineer-temp", "", claim{Key: "orig-key"}); err != nil {
		t.Fatalf("rename empty session away: %v", err)
	}
	assertStoredSessions(t, f.db,
		wantSessionRow{ID: 1, Name: "engineer-9", Key: "mis-key", RegisteredAt: claimTestStart},
		wantSessionRow{ID: 2, Name: "engineer-temp", Key: "orig-key", RegisteredAt: claimTestStart},
	)
	assertDisplacedRows(t, f.db)

	f.clock.Advance(10 * time.Minute)
	now := claimTestStart.Add(10 * time.Minute)
	when := clock.Local(claimTestStart).Format(time.RFC3339)
	beforeDump = dbtest.Dump(t, f.db)
	beforeCalls = snapshotCalls(f.svc, "new-key", "orig-key", "mis-key")
	_, err = commitRename(context.Background(), f.svc, "engineer-1", "engineer-9", claim{Key: "new-key"})
	assertRejected(t, f, beforeDump, beforeCalls, err, apperr.NameInUse,
		[]string{"engineer-9", when, "takeover"}, nil)

	res, err := commitRename(context.Background(), f.svc, "engineer-1", "engineer-9", claim{
		Key: "new-key", Takeover: true,
	})
	if err != nil {
		t.Fatalf("final rename back: %v", err)
	}
	if res.Session.ID != 1 || res.Session.Name != "engineer-1" || !res.Session.RegisteredAt.Equal(now) {
		t.Fatalf("session = %+v", res.Session)
	}
	if res.Noted != "new-key" || res.Displaced != "mis-key" {
		t.Fatalf("claimed = %+v", res)
	}
	assertStoredSessions(t, f.db,
		wantSessionRow{ID: 1, Name: "engineer-1", Key: "new-key", RegisteredAt: now},
		wantSessionRow{ID: 2, Name: "engineer-temp", Key: "orig-key", RegisteredAt: claimTestStart},
	)
	assertDisplacedRows(t, f.db, displacedDBRow{Key: "mis-key", SessionID: 1, At: now})
	assertLastCall(t, f.svc, "mis-key", time.Time{}, false)
	assertLastCall(t, f.svc, "new-key", now, true)
}
