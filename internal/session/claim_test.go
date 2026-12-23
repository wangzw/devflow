package session

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

// TestClaimNoteCallAtCommit checks when registration records and forgets call times around commit.
func TestClaimNoteCallAtCommit(t *testing.T) {
	t.Parallel()

	t.Run("new key is online before commit", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		var insideAt time.Time
		var insideOnline bool
		res, err := f.svc.commitClaim(context.Background(), func(tx *gorm.DB) (claimed, error) {
			r, err := f.svc.register(tx, "engineer-1", claim{Key: "new-key"})
			if err != nil {
				return claimed{}, err
			}
			insideAt, insideOnline = f.svc.lastCall("new-key")
			return r, nil
		})
		if err != nil {
			t.Fatalf("commitClaim: %v", err)
		}
		if !insideAt.Equal(claimTestStart) || !insideOnline {
			t.Fatalf("inside lastCall = (%v, %v), want (%v, true)", insideAt, insideOnline, claimTestStart)
		}
		if res.Noted != "new-key" || res.Displaced != "" {
			t.Fatalf("claimed = %+v", res)
		}
		assertLastCall(t, f.svc, "new-key", claimTestStart, true)
	})

	t.Run("do error after register rolls back and forgets new call", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "old-key", registeredAt: claimSeedAt})
		f.svc.noteCall("old-key")
		f.clock.Advance(10 * time.Minute)
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "old-key", "new-key")
		sentinel := errors.New("stop after write")
		var inside claimed
		res, err := f.svc.commitClaim(context.Background(), func(tx *gorm.DB) (claimed, error) {
			r, err := f.svc.register(tx, "engineer-1", claim{Key: "new-key", Takeover: true})
			if err != nil {
				return claimed{}, err
			}
			inside = r
			return r, sentinel
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("commitClaim error = %v, want sentinel", err)
		}
		if res != (claimed{}) {
			t.Fatalf("returned claimed = %+v, want zero", res)
		}
		if inside.Noted != "new-key" || inside.Displaced != "old-key" {
			t.Fatalf("inside claimed = %+v", inside)
		}
		if after := dbtest.Dump(t, f.db); after != beforeDump {
			t.Fatalf("database changed after do error")
		}
		assertLastCall(t, f.svc, "new-key", time.Time{}, false)
		assertLastCall(t, f.svc, "old-key", claimTestStart, true)
		assertCallSnapshot(t, f.svc, beforeCalls)
	})

	t.Run("commit failure forgets new call and keeps original key online", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "old-key", registeredAt: claimSeedAt})
		f.svc.noteCall("old-key")
		f.clock.Advance(10 * time.Minute)
		beforeDump := dbtest.Dump(t, f.db)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var inside claimed
		res, err := f.svc.commitClaim(ctx, func(tx *gorm.DB) (claimed, error) {
			r, err := f.svc.register(tx, "engineer-1", claim{Key: "new-key", Takeover: true})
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
		if inside.Noted != "new-key" || inside.Displaced != "old-key" {
			t.Fatalf("inside claimed = %+v", inside)
		}
		if after := dbtest.Dump(t, f.db); after != beforeDump {
			t.Fatalf("database changed after commit failure")
		}
		assertLastCall(t, f.svc, "new-key", time.Time{}, false)
		assertLastCall(t, f.svc, "old-key", claimTestStart, true)
	})

	t.Run("failed current re-register keeps existing call time", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		project := f.ext.addProject("acme/app")
		insertSession(t, f.db, sessionSeed{
			name: "engineer-1", key: "cur-key", project: project.ID, directory: "/old", registeredAt: claimSeedAt,
		})
		f.svc.noteCall("cur-key")
		f.clock.Advance(10 * time.Minute)
		sentinel := errors.New("clone failed")
		f.ext.setAddCloneErr(sentinel)
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "cur-key")
		_, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{
			Key: "cur-key", Project: project.Name, Directory: "/new", Clone: "/clone/new",
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("register error = %v, want clone sentinel", err)
		}
		if after := dbtest.Dump(t, f.db); after != beforeDump {
			t.Fatalf("database changed after AddClone error")
		}
		assertCallSnapshot(t, f.svc, beforeCalls)
		assertLastCall(t, f.svc, "cur-key", claimTestStart, true)
	})

	t.Run("takeover commit forgets displaced call and notes new key", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "old-key", registeredAt: claimSeedAt})
		f.svc.noteCall("old-key")
		f.clock.Advance(10 * time.Minute)
		now := claimTestStart.Add(10 * time.Minute)
		res, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{Key: "new-key", Takeover: true})
		if err != nil {
			t.Fatalf("register: %v", err)
		}
		if res.Noted != "new-key" || res.Displaced != "old-key" {
			t.Fatalf("claimed = %+v", res)
		}
		assertLastCall(t, f.svc, "old-key", time.Time{}, false)
		assertLastCall(t, f.svc, "new-key", now, true)
	})

	t.Run("old key noted after takeover does not mark current session online", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "old-key", registeredAt: claimSeedAt})
		f.svc.noteCall("old-key")
		f.clock.Advance(10 * time.Minute)
		if _, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{Key: "new-key", Takeover: true}); err != nil {
			t.Fatalf("first takeover: %v", err)
		}
		f.clock.Advance(20 * time.Minute)
		f.svc.noteCall("old-key")
		f.clock.Advance(11 * time.Minute)
		now := claimTestStart.Add(41 * time.Minute)
		res, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{Key: "third-key"})
		if err != nil {
			t.Fatalf("third register: %v", err)
		}
		if res.Noted != "third-key" || res.Displaced != "new-key" || !res.Session.RegisteredAt.Equal(now) {
			t.Fatalf("claimed = %+v", res)
		}
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "third-key", RegisteredAt: now,
		})
		assertDisplacedRows(t, f.db,
			displacedDBRow{Key: "new-key", SessionID: 1, At: now},
			displacedDBRow{Key: "old-key", SessionID: 1, At: claimTestStart.Add(10 * time.Minute)},
		)
		assertLastCall(t, f.svc, "new-key", time.Time{}, false)
		assertLastCall(t, f.svc, "third-key", now, true)
		assertLastCall(t, f.svc, "old-key", claimTestStart.Add(30*time.Minute), true)
	})

	t.Run("call between decision and commit still allows takeover", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		project := f.ext.addProject("acme/app")
		insertSession(t, f.db, sessionSeed{
			name: "engineer-1", key: "old-key", project: project.ID, registeredAt: claimSeedAt,
		})
		f.ext.setAddCloneFn(func(*gorm.DB, external.ProjectID, string) error {
			f.svc.noteCall("old-key")
			return nil
		})
		res, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{
			Key: "new-key", Project: project.Name, Directory: "/new", Clone: "/clone/new",
		})
		if err != nil {
			t.Fatalf("register: %v", err)
		}
		if res.Noted != "new-key" || res.Displaced != "old-key" {
			t.Fatalf("claimed = %+v", res)
		}
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "new-key", Project: project.ID, Directory: "/new", RegisteredAt: claimTestStart,
		})
		assertDisplacedRows(t, f.db, displacedDBRow{Key: "old-key", SessionID: 1, At: claimTestStart})
		assertLastCall(t, f.svc, "old-key", time.Time{}, false)
		assertLastCall(t, f.svc, "new-key", claimTestStart, true)
	})
}

// TestClaimSameClockNow checks that registration and displacement rows share one clock reading.
func TestClaimSameClockNow(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	newStepService := func(t *testing.T, seed sessionSeed) (*serviceFixture, time.Time) {
		t.Helper()
		clk := newStepClock(base)
		ext := newFakeExternal()
		handle := dbtest.Open(t, Module(Options{}))
		f := &serviceFixture{db: handle, ext: ext, svc: newService(handle, ext, clk)}
		insertSession(t, handle, seed)
		return f, base
	}

	t.Run("register reconnect uses one Now for both rows", func(t *testing.T) {
		f, expected := newStepService(t, sessionSeed{name: "engineer-1", key: "old-key", registeredAt: claimSeedAt})
		if _, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{Key: "new-key"}); err != nil {
			t.Fatalf("register: %v", err)
		}
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "new-key", RegisteredAt: expected,
		})
		assertDisplacedRows(t, f.db, displacedDBRow{Key: "old-key", SessionID: 1, At: expected})
		assertLastCall(t, f.svc, "new-key", expected.Add(time.Second), true)
	})

	t.Run("rename reconnect uses one Now for both rows", func(t *testing.T) {
		f, expected := newStepService(t, sessionSeed{name: "engineer-1", key: "old-key", registeredAt: claimSeedAt})
		if _, err := commitRename(context.Background(), f.svc, "engineer-9", "engineer-1", claim{Key: "new-key"}); err != nil {
			t.Fatalf("rename: %v", err)
		}
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-9", Key: "new-key", RegisteredAt: expected,
		})
		assertDisplacedRows(t, f.db, displacedDBRow{Key: "old-key", SessionID: 1, At: expected})
		assertLastCall(t, f.svc, "new-key", expected.Add(time.Second), true)
	})
}

// TestClaimRestart checks online state and takeover decisions on a restarted service.
func TestClaimRestart(t *testing.T) {
	t.Parallel()

	t.Run("restarted service allows takeover without online record", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		if _, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{Key: "k1"}); err != nil {
			t.Fatalf("first register: %v", err)
		}
		restarted := newService(f.db, f.ext, f.clock)
		if _, online := restarted.lastCall("k1"); online {
			t.Fatal("fresh service considers original key online")
		}
		res, err := commitRegister(context.Background(), restarted, "engineer-1", claim{Key: "k2"})
		if err != nil {
			t.Fatalf("register on restarted service: %v", err)
		}
		if res.Noted != "k2" || res.Displaced != "k1" {
			t.Fatalf("claimed = %+v", res)
		}
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "k2", RegisteredAt: claimTestStart,
		})
		assertDisplacedRows(t, f.db, displacedDBRow{Key: "k1", SessionID: 1, At: claimTestStart})
		assertLastCall(t, restarted, "k2", claimTestStart, true)
	})

	t.Run("restarted service blocks after original key is noted", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		if _, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{Key: "k1"}); err != nil {
			t.Fatalf("first register: %v", err)
		}
		restarted := newService(f.db, f.ext, f.clock)
		restarted.noteCall("k1")
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(restarted, "k1", "k2")
		_, err := commitRegister(context.Background(), restarted, "engineer-1", claim{Key: "k2"})
		when := clock.Local(claimTestStart).Format(time.RFC3339)
		assertRejected(t, &serviceFixture{db: f.db, ext: f.ext, clock: f.clock, svc: restarted},
			beforeDump, beforeCalls, err, apperr.NameInUse,
			[]string{"engineer-1", when, "takeover"}, nil)
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "k1", RegisteredAt: claimTestStart,
		})
		assertDisplacedRows(t, f.db)
	})
}

// TestClaimAddClone checks clone recording and rollback when AddClone fails.
func TestClaimAddClone(t *testing.T) {
	t.Parallel()

	t.Run("new session AddClone error rolls back", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		project := f.ext.addProject("acme/app")
		sentinel := errors.New("clone failed")
		f.ext.setAddCloneErr(sentinel)
		beforeDump := dbtest.Dump(t, f.db)
		_, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{
			Key: "new-key", Project: project.Name, Directory: "/work", Clone: "/clone",
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("register error = %v, want sentinel", err)
		}
		if after := dbtest.Dump(t, f.db); after != beforeDump {
			t.Fatalf("database changed after AddClone error")
		}
		assertLastCall(t, f.svc, "new-key", time.Time{}, false)
	})

	t.Run("reconnect AddClone error keeps original online", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		project := f.ext.addProject("acme/app")
		insertSession(t, f.db, sessionSeed{
			name: "engineer-1", key: "old-key", project: project.ID, registeredAt: claimSeedAt,
		})
		f.svc.noteCall("old-key")
		f.clock.Advance(10 * time.Minute)
		sentinel := errors.New("clone failed")
		f.ext.setAddCloneErr(sentinel)
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "old-key", "new-key")
		_, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{
			Key: "new-key", Project: project.Name, Directory: "/new", Clone: "/clone/new", Takeover: true,
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("register error = %v, want sentinel", err)
		}
		if after := dbtest.Dump(t, f.db); after != beforeDump {
			t.Fatalf("database changed after AddClone error")
		}
		assertCallSnapshot(t, f.svc, beforeCalls)
		assertLastCall(t, f.svc, "old-key", claimTestStart, true)
	})

	t.Run("rename reconnect AddClone error rolls back", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		project := f.ext.addProject("acme/app")
		insertSession(t, f.db, sessionSeed{
			name: "engineer-1", key: "f-key", project: project.ID, registeredAt: claimSeedAt,
		})
		f.svc.noteCall("f-key")
		f.clock.Advance(10 * time.Minute)
		sentinel := errors.New("clone failed")
		f.ext.setAddCloneErr(sentinel)
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "f-key", "new-key")
		_, err := commitRename(context.Background(), f.svc, "engineer-9", "engineer-1", claim{
			Key: "new-key", Project: project.Name, Directory: "/new", Clone: "/clone/new", Takeover: true,
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("rename error = %v, want sentinel", err)
		}
		if after := dbtest.Dump(t, f.db); after != beforeDump {
			t.Fatalf("database changed after AddClone error")
		}
		assertCallSnapshot(t, f.svc, beforeCalls)
		assertLastCall(t, f.svc, "f-key", claimTestStart, true)
	})

	t.Run("current pure rename with from never calls AddClone", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		project := f.ext.addProject("acme/app")
		insertSession(t, f.db, sessionSeed{
			name: "engineer-1", key: "cur-key", project: project.ID, directory: "/old", registeredAt: claimSeedAt,
		})
		sentinel := errors.New("clone failed")
		f.ext.setAddCloneErr(sentinel)
		res, err := commitRename(context.Background(), f.svc, "engineer-9", "engineer-1", claim{
			Key: "cur-key", Project: project.Name, Directory: "/new", Clone: "/clone/new",
		})
		if err != nil {
			t.Fatalf("rename: %v", err)
		}
		if res.Session.Name != "engineer-9" || res.Session.Project != project.ID || res.Session.Directory != "/old" {
			t.Fatalf("session = %+v", res.Session)
		}
		if clones := f.ext.addCloneCalls(); len(clones) != 0 {
			t.Fatalf("AddClone calls = %+v, want none", clones)
		}
	})
}

// TestClaimAddCloneInTransaction checks that AddClone writes through the claim
// transaction and rolls back with it when do or the commit fails.
func TestClaimAddCloneInTransaction(t *testing.T) {
	t.Parallel()

	newFixture := func(t *testing.T) (*serviceFixture, external.Project) {
		t.Helper()
		f := newClaimFixture(t, claimTestStart, dbtest.Migrations(t, map[string]string{
			"0001_test_clones.sql": `CREATE TABLE test_clones (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id INTEGER NOT NULL,
    clone TEXT NOT NULL
);`,
		}))
		project := f.ext.addProject("acme/app")
		f.ext.setAddCloneFn(func(tx *gorm.DB, id external.ProjectID, clone string) error {
			if tx == f.db {
				return errors.New("AddClone received the database handle instead of the transaction")
			}
			return tx.Exec(`INSERT INTO test_clones (project_id, clone) VALUES (?, ?)`, int64(id), clone).Error
		})
		return f, project
	}
	cloneCount := func(t *testing.T, f *serviceFixture) int64 {
		t.Helper()
		var count int64
		if err := f.db.Raw(`SELECT COUNT(*) FROM test_clones`).Scan(&count).Error; err != nil {
			t.Fatalf("count test_clones: %v", err)
		}
		return count
	}
	assertCloneRow := func(t *testing.T, f *serviceFixture, project external.Project, clone string) {
		t.Helper()
		if count := cloneCount(t, f); count != 1 {
			t.Fatalf("test_clones rows = %d, want 1", count)
		}
		var row struct {
			ProjectID int64
			Clone     string
		}
		if err := f.db.Raw(`SELECT project_id, clone FROM test_clones`).Scan(&row).Error; err != nil {
			t.Fatalf("read test_clones: %v", err)
		}
		if row.ProjectID != int64(project.ID) || row.Clone != clone {
			t.Fatalf("test_clones row = %+v, want project %d clone %q", row, project.ID, clone)
		}
	}

	t.Run("register commits clone", func(t *testing.T) {
		f, project := newFixture(t)
		if _, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{
			Key: "new-key", Project: project.Name, Directory: "/work", Clone: "/clone",
		}); err != nil {
			t.Fatalf("register: %v", err)
		}
		assertCloneRow(t, f, project, "/clone")
	})

	t.Run("rename with from commits clone", func(t *testing.T) {
		f, project := newFixture(t)
		insertSession(t, f.db, sessionSeed{
			name: "engineer-1", key: "f-key", project: project.ID, registeredAt: claimSeedAt,
		})
		if _, err := commitRename(context.Background(), f.svc, "engineer-9", "engineer-1", claim{
			Key: "new-key", Project: project.Name, Directory: "/new", Clone: "/clone/new",
		}); err != nil {
			t.Fatalf("rename: %v", err)
		}
		assertCloneRow(t, f, project, "/clone/new")
	})

	t.Run("register do error rolls back clone", func(t *testing.T) {
		f, project := newFixture(t)
		sentinel := errors.New("stop after register")
		_, err := f.svc.commitClaim(context.Background(), func(tx *gorm.DB) (claimed, error) {
			res, err := f.svc.register(tx, "engineer-1", claim{
				Key: "new-key", Project: project.Name, Directory: "/work", Clone: "/clone",
			})
			if err != nil {
				return claimed{}, err
			}
			return res, sentinel
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("commitClaim error = %v, want sentinel", err)
		}
		if count := cloneCount(t, f); count != 0 {
			t.Fatalf("test_clones rows = %d, want 0", count)
		}
	})

	t.Run("rename do error rolls back clone", func(t *testing.T) {
		f, project := newFixture(t)
		insertSession(t, f.db, sessionSeed{
			name: "engineer-1", key: "f-key", project: project.ID, registeredAt: claimSeedAt,
		})
		sentinel := errors.New("stop after rename")
		_, err := f.svc.commitClaim(context.Background(), func(tx *gorm.DB) (claimed, error) {
			res, err := f.svc.rename(tx, "engineer-9", "engineer-1", claim{
				Key: "new-key", Project: project.Name, Directory: "/new", Clone: "/clone/new",
			})
			if err != nil {
				return claimed{}, err
			}
			return res, sentinel
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("commitClaim error = %v, want sentinel", err)
		}
		if count := cloneCount(t, f); count != 0 {
			t.Fatalf("test_clones rows = %d, want 0", count)
		}
	})

	t.Run("register commit failure rolls back clone", func(t *testing.T) {
		f, project := newFixture(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		_, err := f.svc.commitClaim(ctx, func(tx *gorm.DB) (claimed, error) {
			res, err := f.svc.register(tx, "engineer-1", claim{
				Key: "new-key", Project: project.Name, Directory: "/work", Clone: "/clone",
			})
			if err != nil {
				return claimed{}, err
			}
			cancel()
			return res, nil
		})
		if err == nil {
			t.Fatal("commitClaim succeeded after context cancellation")
		}
		if count := cloneCount(t, f); count != 0 {
			t.Fatalf("test_clones rows = %d, want 0", count)
		}
	})

	t.Run("rename commit failure rolls back clone", func(t *testing.T) {
		f, project := newFixture(t)
		insertSession(t, f.db, sessionSeed{
			name: "engineer-1", key: "f-key", project: project.ID, registeredAt: claimSeedAt,
		})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		_, err := f.svc.commitClaim(ctx, func(tx *gorm.DB) (claimed, error) {
			res, err := f.svc.rename(tx, "engineer-9", "engineer-1", claim{
				Key: "new-key", Project: project.Name, Directory: "/new", Clone: "/clone/new",
			})
			if err != nil {
				return claimed{}, err
			}
			cancel()
			return res, nil
		})
		if err == nil {
			t.Fatal("commitClaim succeeded after context cancellation")
		}
		if count := cloneCount(t, f); count != 0 {
			t.Fatalf("test_clones rows = %d, want 0", count)
		}
	})
}

// TestClaimFailEachWrite checks registration and rename rollback under each injected write failure.
func TestClaimFailEachWrite(t *testing.T) {
	t.Parallel()

	t.Run("create", func(t *testing.T) {
		f, fault := newFaultFixture(t, claimTestStart)
		project := f.ext.addProject("acme/app")
		dbtest.FailEachWrite(t, f.db, fault, func() error {
			_, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{
				Key: "new-key", Project: project.Name, Directory: "/work", Clone: "/clone", PeersAddress: "addr-create",
			})
			return err
		})
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "new-key", Project: project.ID, Directory: "/work", RegisteredAt: claimTestStart, PeersAddress: "addr-create",
		})
		if clones := f.ext.addCloneCalls(); len(clones) != 1 {
			t.Fatalf("AddClone calls = %+v, want one", clones)
		}
	})

	t.Run("reconnect", func(t *testing.T) {
		f, fault := newFaultFixture(t, claimTestStart)
		project := f.ext.addProject("acme/app")
		id := insertSession(t, f.db, sessionSeed{
			name: "engineer-1", key: "old-key", project: project.ID, registeredAt: claimSeedAt,
		})
		updateSessionPeersAddress(t, f.db, id, "addr-old")
		f.svc.noteCall("old-key")
		f.clock.Advance(10 * time.Minute)
		now := claimTestStart.Add(10 * time.Minute)
		dbtest.FailEachWrite(t, f.db, fault, func() error {
			_, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{
				Key: "new-key", Project: project.Name, Directory: "/new", Clone: "/clone/new", Takeover: true, PeersAddress: "addr-reconnect",
			})
			if err != nil {
				assertLastCall(t, f.svc, "old-key", claimTestStart, true)
				assertLastCall(t, f.svc, "new-key", time.Time{}, false)
			}
			return err
		})
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "new-key", Project: project.ID, Directory: "/new", RegisteredAt: now, PeersAddress: "addr-reconnect",
		})
		assertDisplacedRows(t, f.db, displacedDBRow{Key: "old-key", SessionID: 1, At: now})
		assertLastCall(t, f.svc, "old-key", time.Time{}, false)
		assertLastCall(t, f.svc, "new-key", now, true)
	})

	t.Run("re-register", func(t *testing.T) {
		f, fault := newFaultFixture(t, claimTestStart)
		project := f.ext.addProject("acme/app")
		id := insertSession(t, f.db, sessionSeed{
			name: "engineer-1", key: "cur-key", project: project.ID, directory: "/old", registeredAt: claimSeedAt,
		})
		updateSessionPeersAddress(t, f.db, id, "addr-old")
		f.svc.noteCall("cur-key")
		f.clock.Advance(10 * time.Minute)
		now := claimTestStart.Add(10 * time.Minute)
		dbtest.FailEachWrite(t, f.db, fault, func() error {
			_, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{
				Key: "cur-key", Project: project.Name, Directory: "/new", Clone: "/clone/new", PeersAddress: "addr-reregister",
			})
			return err
		})
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "cur-key", Project: project.ID, Directory: "/new", RegisteredAt: now, PeersAddress: "addr-reregister",
		})
		assertLastCall(t, f.svc, "cur-key", claimTestStart, true)
	})

	t.Run("rename with from", func(t *testing.T) {
		f, fault := newFaultFixture(t, claimTestStart)
		project := f.ext.addProject("acme/app")
		id := insertSession(t, f.db, sessionSeed{
			name: "engineer-1", key: "f-key", project: project.ID, registeredAt: claimSeedAt,
		})
		updateSessionPeersAddress(t, f.db, id, "addr-old")
		f.svc.noteCall("f-key")
		f.clock.Advance(10 * time.Minute)
		now := claimTestStart.Add(10 * time.Minute)
		dbtest.FailEachWrite(t, f.db, fault, func() error {
			_, err := commitRename(context.Background(), f.svc, "engineer-9", "engineer-1", claim{
				Key: "new-key", Project: project.Name, Directory: "/new", Clone: "/clone/new", Takeover: true, PeersAddress: "addr-rename-from",
			})
			if err != nil {
				assertLastCall(t, f.svc, "f-key", claimTestStart, true)
				assertLastCall(t, f.svc, "new-key", time.Time{}, false)
			}
			return err
		})
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-9", Key: "new-key", Project: project.ID, Directory: "/new", RegisteredAt: now, PeersAddress: "addr-rename-from",
		})
		assertDisplacedRows(t, f.db, displacedDBRow{Key: "f-key", SessionID: 1, At: now})
		assertLastCall(t, f.svc, "f-key", time.Time{}, false)
		assertLastCall(t, f.svc, "new-key", now, true)
	})

	t.Run("rename without from", func(t *testing.T) {
		f, fault := newFaultFixture(t, claimTestStart)
		project := f.ext.addProject("acme/app")
		id := insertSession(t, f.db, sessionSeed{
			name: "engineer-1", key: "cur-key", project: project.ID, directory: "/old", registeredAt: claimSeedAt,
		})
		updateSessionPeersAddress(t, f.db, id, "addr-old")
		f.svc.noteCall("cur-key")
		f.clock.Advance(10 * time.Minute)
		dbtest.FailEachWrite(t, f.db, fault, func() error {
			_, err := commitRename(context.Background(), f.svc, "engineer-9", "", claim{
				Key: "cur-key", PeersAddress: "addr-rename",
			})
			return err
		})
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-9", Key: "cur-key", Project: project.ID, Directory: "/old", RegisteredAt: claimSeedAt, PeersAddress: "addr-rename",
		})
		assertLastCall(t, f.svc, "cur-key", claimTestStart, true)
	})

	t.Run("unchanged rename with address", func(t *testing.T) {
		f, fault := newFaultFixture(t, claimTestStart)
		id := insertSession(t, f.db, sessionSeed{
			name: "engineer-1", key: "cur-key", registeredAt: claimSeedAt,
		})
		updateSessionPeersAddress(t, f.db, id, "addr-old")
		dbtest.FailEachWrite(t, f.db, fault, func() error {
			_, err := commitRename(context.Background(), f.svc, "engineer-1", "", claim{
				Key: "cur-key", PeersAddress: "addr-unchanged",
			})
			return err
		})
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "cur-key", RegisteredAt: claimSeedAt, PeersAddress: "addr-unchanged",
		})
	})

	t.Run("create removes caller displaced key", func(t *testing.T) {
		f, fault := newFaultFixture(t, claimTestStart)
		project := f.ext.addProject("acme/app")
		other := insertSession(t, f.db, sessionSeed{name: "other", key: "other-key", registeredAt: claimSeedAt})
		insertDisplacedKey(t, f.db, "new-key", other, claimSeedAt)
		dbtest.FailEachWrite(t, f.db, fault, func() error {
			_, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{
				Key: "new-key", Project: project.Name, Directory: "/work", Clone: "/clone", PeersAddress: "addr-created-displaced",
			})
			if err != nil {
				assertLastCall(t, f.svc, "new-key", time.Time{}, false)
				assertDisplacedRows(t, f.db, displacedDBRow{Key: "new-key", SessionID: other, At: claimSeedAt})
			}
			return err
		})
		assertStoredSessions(t, f.db,
			wantSessionRow{ID: 1, Name: "other", Key: "other-key", RegisteredAt: claimSeedAt},
			wantSessionRow{ID: 2, Name: "engineer-1", Key: "new-key", Project: project.ID, Directory: "/work", RegisteredAt: claimTestStart, PeersAddress: "addr-created-displaced"},
		)
		assertDisplacedRows(t, f.db)
		assertLastCall(t, f.svc, "new-key", claimTestStart, true)
	})

	t.Run("reconnect removes caller displaced key", func(t *testing.T) {
		f, fault := newFaultFixture(t, claimTestStart)
		project := f.ext.addProject("acme/app")
		id := insertSession(t, f.db, sessionSeed{
			name: "engineer-1", key: "old-key", project: project.ID, registeredAt: claimSeedAt,
		})
		updateSessionPeersAddress(t, f.db, id, "addr-old")
		insertDisplacedKey(t, f.db, "new-key", id, claimSeedAt)
		f.svc.noteCall("old-key")
		f.clock.Advance(10 * time.Minute)
		now := claimTestStart.Add(10 * time.Minute)
		dbtest.FailEachWrite(t, f.db, fault, func() error {
			_, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{
				Key: "new-key", Project: project.Name, Directory: "/new", Clone: "/clone/new", Takeover: true, PeersAddress: "addr-reconnected-displaced",
			})
			if err != nil {
				assertLastCall(t, f.svc, "old-key", claimTestStart, true)
				assertLastCall(t, f.svc, "new-key", time.Time{}, false)
				assertDisplacedRows(t, f.db, displacedDBRow{Key: "new-key", SessionID: id, At: claimSeedAt})
			}
			return err
		})
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "new-key", Project: project.ID, Directory: "/new", RegisteredAt: now, PeersAddress: "addr-reconnected-displaced",
		})
		assertDisplacedRows(t, f.db, displacedDBRow{Key: "old-key", SessionID: 1, At: now})
		assertLastCall(t, f.svc, "old-key", time.Time{}, false)
		assertLastCall(t, f.svc, "new-key", now, true)
	})

	t.Run("rename with from removes caller displaced key", func(t *testing.T) {
		f, fault := newFaultFixture(t, claimTestStart)
		project := f.ext.addProject("acme/app")
		id := insertSession(t, f.db, sessionSeed{
			name: "engineer-1", key: "f-key", project: project.ID, registeredAt: claimSeedAt,
		})
		updateSessionPeersAddress(t, f.db, id, "addr-old")
		insertDisplacedKey(t, f.db, "new-key", id, claimSeedAt)
		f.svc.noteCall("f-key")
		f.clock.Advance(10 * time.Minute)
		now := claimTestStart.Add(10 * time.Minute)
		dbtest.FailEachWrite(t, f.db, fault, func() error {
			_, err := commitRename(context.Background(), f.svc, "engineer-9", "engineer-1", claim{
				Key: "new-key", Project: project.Name, Directory: "/new", Clone: "/clone/new", Takeover: true, PeersAddress: "addr-renamed-displaced",
			})
			if err != nil {
				assertLastCall(t, f.svc, "f-key", claimTestStart, true)
				assertLastCall(t, f.svc, "new-key", time.Time{}, false)
				assertDisplacedRows(t, f.db, displacedDBRow{Key: "new-key", SessionID: id, At: claimSeedAt})
			}
			return err
		})
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-9", Key: "new-key", Project: project.ID, Directory: "/new", RegisteredAt: now, PeersAddress: "addr-renamed-displaced",
		})
		assertDisplacedRows(t, f.db, displacedDBRow{Key: "f-key", SessionID: 1, At: now})
		assertLastCall(t, f.svc, "f-key", time.Time{}, false)
		assertLastCall(t, f.svc, "new-key", now, true)
	})
}

// TestRegisterConcurrentNoTakeover checks that only one concurrent registration succeeds without takeover.
func TestRegisterConcurrentNoTakeover(t *testing.T) {
	t.Parallel()
	f := newClaimFixture(t, claimTestStart)
	const workers = 6
	start := make(chan struct{})
	type outcome struct {
		key string
		res claimed
		err error
	}
	results := make(chan outcome, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		key := fmt.Sprintf("key-%d", i)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			res, err := commitRegister(context.Background(), f.svc, "shared", claim{Key: key})
			results <- outcome{key: key, res: res, err: err}
		}()
	}
	close(start)
	wg.Wait()
	close(results)

	successes := 0
	winner := ""
	for result := range results {
		if result.err != nil {
			code, ok := apperr.CodeOf(result.err)
			if !ok || code != apperr.NameInUse {
				t.Fatalf("worker %s error = %v, want name-in-use", result.key, result.err)
			}
			continue
		}
		successes++
		winner = result.key
		if result.res.Noted != result.key {
			t.Fatalf("winner %s noted %q", result.key, result.res.Noted)
		}
	}
	if successes != 1 {
		t.Fatalf("successes = %d, want 1", successes)
	}
	assertStoredSessions(t, f.db, wantSessionRow{
		ID: 1, Name: "shared", Key: winner, RegisteredAt: claimTestStart,
	})
	assertDisplacedRows(t, f.db)
	for i := 0; i < workers; i++ {
		key := fmt.Sprintf("key-%d", i)
		if key == winner {
			assertLastCall(t, f.svc, key, claimTestStart, true)
		} else {
			assertLastCall(t, f.svc, key, time.Time{}, false)
		}
	}
}

// TestRegisterConcurrentTakeover checks that concurrent takeover registrations leave one session and current key.
func TestRegisterConcurrentTakeover(t *testing.T) {
	t.Parallel()
	f := newClaimFixture(t, claimTestStart)
	const workers = 6
	keys := make([]string, workers)
	for i := range keys {
		keys[i] = fmt.Sprintf("key-%d", i)
	}
	start := make(chan struct{})
	type outcome struct {
		key string
		res claimed
		err error
	}
	results := make(chan outcome, workers)
	var wg sync.WaitGroup
	for _, key := range keys {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			res, err := commitRegister(context.Background(), f.svc, "shared", claim{Key: key, Takeover: true})
			results <- outcome{key: key, res: res, err: err}
		}()
	}
	close(start)
	wg.Wait()
	close(results)

	for result := range results {
		if result.err != nil {
			t.Fatalf("worker %s error = %v", result.key, result.err)
		}
		if result.res.Noted != result.key {
			t.Fatalf("worker %s noted %q", result.key, result.res.Noted)
		}
	}

	rows := make([]sessionRow, 0, 1)
	if err := f.db.Table("sessions").Find(&rows).Error; err != nil {
		t.Fatalf("read sessions: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("sessions = %+v, want one", rows)
	}
	current := rows[0].Key
	assertStoredSessions(t, f.db, wantSessionRow{
		ID: 1, Name: "shared", Key: current, RegisteredAt: claimTestStart,
	})
	losers := make([]string, 0, workers-1)
	for _, key := range keys {
		if key != current {
			losers = append(losers, key)
		}
	}
	sort.Strings(losers)
	expectedDisplaced := make([]displacedDBRow, 0, len(losers))
	for _, key := range losers {
		expectedDisplaced = append(expectedDisplaced, displacedDBRow{Key: key, SessionID: 1, At: claimTestStart})
	}
	assertDisplacedRows(t, f.db, expectedDisplaced...)
	for _, key := range keys {
		if key == current {
			assertLastCall(t, f.svc, key, claimTestStart, true)
		} else {
			assertLastCall(t, f.svc, key, time.Time{}, false)
		}
	}
}

// TestRegisterConcurrentRepeatedTakeover checks repeated takeover between two keys leaves only the current key online.
func TestRegisterConcurrentRepeatedTakeover(t *testing.T) {
	t.Parallel()
	f := newClaimFixture(t, claimTestStart)
	keys := []string{"key-a", "key-b"}
	const rounds = 8
	start := make(chan struct{})
	errs := make(chan error, len(keys))
	var wg sync.WaitGroup
	for _, key := range keys {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for round := 0; round < rounds; round++ {
				if _, err := commitRegister(context.Background(), f.svc, "shared", claim{Key: key, Takeover: true}); err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent register: %v", err)
	}

	rows := make([]sessionRow, 0, 1)
	if err := f.db.Table("sessions").Find(&rows).Error; err != nil {
		t.Fatalf("read sessions: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("sessions = %+v, want one", rows)
	}
	current := rows[0].Key
	other := keys[0]
	if current == other {
		other = keys[1]
	}
	assertStoredSessions(t, f.db, wantSessionRow{
		ID: 1, Name: "shared", Key: current, RegisteredAt: claimTestStart,
	})
	assertDisplacedRows(t, f.db, displacedDBRow{Key: other, SessionID: 1, At: claimTestStart})
	assertLastCall(t, f.svc, current, claimTestStart, true)
	assertLastCall(t, f.svc, other, time.Time{}, false)
}

// TestClaimConcurrentSerialized checks that a delayed post-commit forgetCall
// blocks the next claim until it returns and cannot clear the newer call time.
func TestClaimConcurrentSerialized(t *testing.T) {
	t.Parallel()
	f := newClaimFixture(t, claimTestStart)
	insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "old-key", registeredAt: claimSeedAt})

	muHeld := make(chan struct{})
	firstDone := make(chan error, 1)
	go func() {
		_, err := f.svc.commitClaim(context.Background(), func(tx *gorm.DB) (claimed, error) {
			res, err := f.svc.register(tx, "engineer-1", claim{Key: "new-key", Takeover: true})
			if err != nil {
				return claimed{}, err
			}
			f.svc.mu.Lock()
			close(muHeld)
			return res, nil
		})
		firstDone <- err
	}()
	select {
	case <-muHeld:
	case err := <-firstDone:
		t.Fatalf("first commit finished before locking mu: %v", err)
	}
	unlocked := false
	defer func() {
		if !unlocked {
			f.svc.mu.Unlock()
		}
	}()

	deadline := time.Now().Add(5 * time.Second)
	for {
		var key string
		if err := f.db.Raw(`SELECT "key" FROM sessions WHERE id = 1`).Scan(&key).Error; err != nil {
			t.Fatalf("read current key: %v", err)
		}
		if key == "new-key" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("session key = %q, want new-key committed before deadline", key)
		}
		time.Sleep(5 * time.Millisecond)
	}

	secondEntered := make(chan struct{})
	secondDone := make(chan error, 1)
	go func() {
		_, err := f.svc.commitClaim(context.Background(), func(tx *gorm.DB) (claimed, error) {
			close(secondEntered)
			return f.svc.register(tx, "engineer-1", claim{Key: "old-key", Takeover: true})
		})
		secondDone <- err
	}()
	select {
	case <-secondEntered:
		t.Fatal("second commit entered its transaction while the first commit still held the lock")
	case <-time.After(100 * time.Millisecond):
	}

	f.svc.mu.Unlock()
	unlocked = true
	if err := <-firstDone; err != nil {
		t.Fatalf("first commit: %v", err)
	}
	if err := <-secondDone; err != nil {
		t.Fatalf("second commit: %v", err)
	}
	assertStoredSessions(t, f.db, wantSessionRow{
		ID: 1, Name: "engineer-1", Key: "old-key", RegisteredAt: claimTestStart,
	})
	assertDisplacedRows(t, f.db, displacedDBRow{Key: "new-key", SessionID: 1, At: claimTestStart})
	assertLastCall(t, f.svc, "old-key", claimTestStart, true)
	assertLastCall(t, f.svc, "new-key", time.Time{}, false)
}

type stepClock struct {
	mu   sync.Mutex
	now  time.Time
	step time.Duration
}

func newStepClock(start time.Time) *stepClock {
	return &stepClock{now: start.UTC(), step: time.Second}
}

func (c *stepClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now
	c.now = c.now.Add(c.step)
	return now
}

func (c *stepClock) After(time.Duration) <-chan time.Time {
	return make(chan time.Time)
}
