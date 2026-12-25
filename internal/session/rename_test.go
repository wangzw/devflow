package session

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

// TestRenameCases checks every row of the rename table for fresh, displaced and current keys.
func TestRenameCases(t *testing.T) {
	t.Parallel()

	t.Run("rename without from on fresh key", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		insertSession(t, f.db, sessionSeed{name: "existing", key: "existing-key", registeredAt: claimSeedAt})
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "fresh-key", "existing-key")
		_, err := commitRename(context.Background(), f.svc, "existing", "", claim{Key: "fresh-key"})
		assertRejected(t, f, beforeDump, beforeCalls, err, apperr.NotRegistered, []string{"register first"}, nil)
	})

	t.Run("rename without from on displaced key", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		id := insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "current-key", registeredAt: claimSeedAt})
		insertDisplacedKey(t, f.db, "old-key", id, claimSeedAt)
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "old-key", "current-key")
		_, err := commitRename(context.Background(), f.svc, "anything", "", claim{Key: "old-key"})
		assertRejected(t, f, beforeDump, beforeCalls, err, apperr.TakenOver,
			[]string{
				"engineer-1",
				"shut it down first without renaming it",
				"explicitly take over",
				"takeover true",
				"register again",
				"session.rename using from and takeover",
				"with from set to this name",
			}, nil)
	})

	t.Run("rename without from on displaced key with existing target", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		id := insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "current-key", registeredAt: claimSeedAt})
		insertSession(t, f.db, sessionSeed{name: "engineer-9", key: "t-key", registeredAt: claimSeedAt})
		insertDisplacedKey(t, f.db, "old-key", id, claimSeedAt)
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "old-key", "current-key", "t-key")
		_, err := commitRename(context.Background(), f.svc, "engineer-9", "", claim{Key: "old-key"})
		assertRejected(t, f, beforeDump, beforeCalls, err, apperr.TakenOver,
			[]string{
				"engineer-1",
				"shut it down first without renaming it",
				"explicitly take over",
				"takeover true",
				"register again",
				"session.rename using from and takeover",
				"with from set to this name",
			}, nil)
	})

	t.Run("rename from missing name on fresh key", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		insertSession(t, f.db, sessionSeed{name: "existing-a", key: "a-key", registeredAt: claimSeedAt})
		insertSession(t, f.db, sessionSeed{name: "existing-b", key: "b-key", registeredAt: claimSeedAt})
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "fresh-key", "a-key", "b-key")
		_, err := commitRename(context.Background(), f.svc, "existing-a", "missing-from", claim{Key: "fresh-key"})
		assertRejected(t, f, beforeDump, beforeCalls, err, apperr.UnknownSession,
			[]string{"existing-a", "existing-b"}, nil)
	})

	t.Run("rename from missing name on displaced key ignores target name", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		id := insertSession(t, f.db, sessionSeed{name: "existing", key: "current-key", registeredAt: claimSeedAt})
		insertDisplacedKey(t, f.db, "old-key", id, claimSeedAt)
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "old-key", "current-key")
		_, err := commitRename(context.Background(), f.svc, "existing", "missing-from", claim{
			Key: "old-key", Takeover: true,
		})
		assertRejected(t, f, beforeDump, beforeCalls, err, apperr.UnknownSession, []string{"existing"}, nil)
	})

	for _, tc := range []struct {
		name      string
		displaced bool
	}{
		{name: "fresh key without takeover", displaced: false},
		{name: "displaced key without takeover", displaced: true},
	} {
		t.Run("rename source online rejected for "+tc.name, func(t *testing.T) {
			f := newClaimFixture(t, claimTestStart)
			id := insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "f-key", registeredAt: claimSeedAt})
			if tc.displaced {
				insertDisplacedKey(t, f.db, "new-key", id, claimSeedAt)
			}
			f.svc.noteCall("f-key")
			f.clock.Advance(10 * time.Minute)
			beforeDump := dbtest.Dump(t, f.db)
			beforeCalls := snapshotCalls(f.svc, "f-key", "new-key")
			res, err := commitRename(context.Background(), f.svc, "engineer-9", "engineer-1", claim{
				Key: "new-key",
			})
			if res != (claimed{}) {
				t.Fatalf("claimed = %+v, want zero", res)
			}
			when := clock.Local(claimTestStart).Format(time.RFC3339)
			assertRejected(t, f, beforeDump, beforeCalls, err, apperr.NameInUse,
				[]string{"engineer-1", when, "takeover"}, nil)
			assertStoredSessions(t, f.db, wantSessionRow{
				ID: 1, Name: "engineer-1", Key: "f-key", RegisteredAt: claimSeedAt,
			})
			if tc.displaced {
				assertDisplacedRows(t, f.db, displacedDBRow{Key: "new-key", SessionID: 1, At: claimSeedAt})
			} else {
				assertDisplacedRows(t, f.db)
			}
			assertLastCall(t, f.svc, "f-key", claimTestStart, true)
			assertLastCall(t, f.svc, "new-key", time.Time{}, false)
		})
	}

	t.Run("rename from missing name with takeover true on fresh key", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		insertSession(t, f.db, sessionSeed{name: "existing-a", key: "a-key", registeredAt: claimSeedAt})
		insertSession(t, f.db, sessionSeed{name: "existing-b", key: "b-key", registeredAt: claimSeedAt})
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "fresh-key", "a-key", "b-key")
		_, err := commitRename(context.Background(), f.svc, "existing-a", "missing-from", claim{
			Key: "fresh-key", Takeover: true,
		})
		assertRejected(t, f, beforeDump, beforeCalls, err, apperr.UnknownSession,
			[]string{"existing-a", "existing-b"}, nil)
	})

	for _, displaced := range []bool{false, true} {
		t.Run("rename source online rejected before target conflict displaced="+boolName(displaced), func(t *testing.T) {
			f := newClaimFixture(t, claimTestStart)
			id := insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "f-key", registeredAt: claimSeedAt})
			insertSession(t, f.db, sessionSeed{name: "engineer-9", key: "t-key", registeredAt: claimSeedAt})
			if displaced {
				insertDisplacedKey(t, f.db, "new-key", id, claimSeedAt)
			}
			f.svc.noteCall("f-key")
			f.clock.Advance(10 * time.Minute)
			beforeDump := dbtest.Dump(t, f.db)
			beforeCalls := snapshotCalls(f.svc, "f-key", "new-key", "t-key")
			_, err := commitRename(context.Background(), f.svc, "engineer-9", "engineer-1", claim{Key: "new-key"})
			when := clock.Local(claimTestStart).Format(time.RFC3339)
			assertRejected(t, f, beforeDump, beforeCalls, err, apperr.NameInUse,
				[]string{"engineer-1", when, "takeover"}, []string{"engineer-9"})
		})
	}

	t.Run("rename target has record rejected after source can be taken over", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			displaced bool
			sourceAt  string
			targetOn  bool
			takeover  bool
		}{
			{name: "fresh expired source offline target offline", displaced: false, sourceAt: "expired"},
			{name: "displaced never source offline target online", displaced: true, sourceAt: "never", targetOn: true},
			{name: "fresh online source takeover true", displaced: false, sourceAt: "online", takeover: true},
			{name: "displaced online source takeover true", displaced: true, sourceAt: "online", takeover: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newClaimFixture(t, claimTestStart)
				id := insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "f-key", registeredAt: claimSeedAt})
				insertSession(t, f.db, sessionSeed{name: "engineer-9", key: "t-key", registeredAt: claimSeedAt})
				if tc.displaced {
					insertDisplacedKey(t, f.db, "new-key", id, claimSeedAt)
				}
				switch tc.sourceAt {
				case "expired":
					f.svc.noteCall("f-key")
					f.clock.Advance(30 * time.Minute)
				case "online":
					f.svc.noteCall("f-key")
					f.clock.Advance(10 * time.Minute)
				}
				if tc.targetOn {
					f.svc.noteCall("t-key")
				}
				beforeDump := dbtest.Dump(t, f.db)
				beforeCalls := snapshotCalls(f.svc, "f-key", "new-key", "t-key")
				_, err := commitRename(context.Background(), f.svc, "engineer-9", "engineer-1", claim{
					Key: "new-key", Takeover: tc.takeover,
				})
				e := requireAppError(t, err, apperr.NameInUse, "engineer-9", "already has a record")
				when := clock.Local(claimTestStart).Format(time.RFC3339)
				if strings.Contains(e.Detail, when) {
					t.Fatalf("target-record detail contains timestamp %q: %q", when, e.Detail)
				}
				if strings.Contains(e.Detail, "takeover") {
					t.Fatalf("target-record detail mentions takeover: %q", e.Detail)
				}
				if after := dbtest.Dump(t, f.db); after != beforeDump {
					t.Fatalf("database changed on rejected rename")
				}
				assertCallSnapshot(t, f.svc, beforeCalls)
				assertStoredSessions(t, f.db,
					wantSessionRow{ID: 1, Name: "engineer-1", Key: "f-key", RegisteredAt: claimSeedAt},
					wantSessionRow{ID: 2, Name: "engineer-9", Key: "t-key", RegisteredAt: claimSeedAt},
				)
			})
		}
	})

	for _, tc := range []struct {
		name      string
		displaced bool
		sourceAt  string
		takeover  bool
		toSame    bool
	}{
		{name: "fresh source online takeover same name", displaced: false, sourceAt: "online", takeover: true, toSame: true},
		{name: "fresh source online takeover new name", displaced: false, sourceAt: "online", takeover: true, toSame: false},
		{name: "displaced source online takeover same name", displaced: true, sourceAt: "online", takeover: true, toSame: true},
		{name: "displaced source online takeover new name", displaced: true, sourceAt: "online", takeover: true, toSame: false},
		{name: "fresh source expired same name", displaced: false, sourceAt: "expired", takeover: false, toSame: true},
		{name: "fresh source expired new name", displaced: false, sourceAt: "expired", takeover: false, toSame: false},
		{name: "displaced source expired same name", displaced: true, sourceAt: "expired", takeover: false, toSame: true},
		{name: "displaced source expired new name", displaced: true, sourceAt: "expired", takeover: false, toSame: false},
		{name: "displaced source never same name", displaced: true, sourceAt: "never", takeover: false, toSame: true},
		{name: "displaced source never new name", displaced: true, sourceAt: "never", takeover: false, toSame: false},
	} {
		t.Run("rename reconnects source for "+tc.name, func(t *testing.T) {
			f := newClaimFixture(t, claimTestStart)
			id := insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "f-key", registeredAt: claimSeedAt})
			if tc.displaced {
				insertDisplacedKey(t, f.db, "new-key", id, claimSeedAt)
			}
			var now time.Time
			switch tc.sourceAt {
			case "online":
				f.svc.noteCall("f-key")
				f.clock.Advance(10 * time.Minute)
				now = claimTestStart.Add(10 * time.Minute)
			case "expired":
				f.svc.noteCall("f-key")
				f.clock.Advance(30 * time.Minute)
				now = claimTestStart.Add(30 * time.Minute)
			default:
				now = claimTestStart
			}
			to := "engineer-9"
			if tc.toSame {
				to = "engineer-1"
			}
			res, err := commitRename(context.Background(), f.svc, to, "engineer-1", claim{
				Key: "new-key", Takeover: tc.takeover,
			})
			if err != nil {
				t.Fatalf("rename: %v", err)
			}
			if res.Session != (Session{ID: 1, Name: to, RegisteredAt: now}) {
				t.Fatalf("session = %+v", res.Session)
			}
			if res.Noted != "new-key" || res.Displaced != "f-key" {
				t.Fatalf("claimed = %+v", res)
			}
			assertStoredSessions(t, f.db, wantSessionRow{
				ID: 1, Name: to, Key: "new-key", RegisteredAt: now,
			})
			assertDisplacedRows(t, f.db, displacedDBRow{Key: "f-key", SessionID: 1, At: now})
			assertLastCall(t, f.svc, "f-key", time.Time{}, false)
			assertLastCall(t, f.svc, "new-key", now, true)
		})
	}

	t.Run("rename target has record with online source and takeover true", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "f-key", registeredAt: claimSeedAt})
		insertSession(t, f.db, sessionSeed{name: "engineer-9", key: "t-key", registeredAt: claimSeedAt})
		f.svc.noteCall("f-key")
		f.clock.Advance(10 * time.Minute)
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "f-key", "new-key", "t-key")
		_, err := commitRename(context.Background(), f.svc, "engineer-9", "engineer-1", claim{
			Key: "new-key", Takeover: true,
		})
		e := requireAppError(t, err, apperr.NameInUse, "engineer-9", "already has a record")
		when := clock.Local(claimTestStart).Format(time.RFC3339)
		if strings.Contains(e.Detail, when) || strings.Contains(e.Detail, "takeover") {
			t.Fatalf("target-record detail mentions time or takeover: %q", e.Detail)
		}
		if after := dbtest.Dump(t, f.db); after != beforeDump {
			t.Fatalf("database changed on rejected rename")
		}
		assertCallSnapshot(t, f.svc, beforeCalls)
		assertDisplacedRows(t, f.db)
	})

	t.Run("rename empty from current key cases", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			to   string
			from string
		}{
			{name: "no from own name", to: "engineer-1", from: ""},
			{name: "from same as to", to: "engineer-1", from: "engineer-1"},
			{name: "from missing name", to: "engineer-1", from: "missing-from"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newClaimFixture(t, claimTestStart)
				project := f.ext.addProject("acme/app")
				insertSession(t, f.db, sessionSeed{
					name: "engineer-1", key: "cur-key", project: project.ID, directory: "/old", registeredAt: claimSeedAt,
				})
				f.svc.noteCall("cur-key")
				f.clock.Advance(10 * time.Minute)
				beforeDump := dbtest.Dump(t, f.db)
				beforeCalls := snapshotCalls(f.svc, "cur-key")
				res, err := commitRename(context.Background(), f.svc, tc.to, tc.from, claim{Key: "cur-key"})
				if err != nil {
					t.Fatalf("rename: %v", err)
				}
				if res.Session != (Session{ID: 1, Name: "engineer-1", Project: project.ID, Directory: "/old", RegisteredAt: claimSeedAt}) {
					t.Fatalf("session = %+v", res.Session)
				}
				if res.Project != project || res.Noted != "" || res.Displaced != "" {
					t.Fatalf("claimed = %+v", res)
				}
				if after := dbtest.Dump(t, f.db); after != beforeDump {
					t.Fatalf("database changed on unchanged rename")
				}
				assertCallSnapshot(t, f.svc, beforeCalls)
				if clones := f.ext.addCloneCalls(); len(clones) != 0 {
					t.Fatalf("AddClone calls = %+v, want none", clones)
				}
			})
		}
	})

	t.Run("rename current own name already target but from is another session", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		insertSession(t, f.db, sessionSeed{name: "engineer-9", key: "cur-key", registeredAt: claimSeedAt})
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "f-key", registeredAt: claimSeedAt})
		f.svc.noteCall("f-key")
		f.clock.Advance(10 * time.Minute)
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "cur-key", "f-key")
		_, err := commitRename(context.Background(), f.svc, "engineer-9", "engineer-1", claim{
			Key: "cur-key", Takeover: true,
		})
		assertRejected(t, f, beforeDump, beforeCalls, err, apperr.AlreadyRegistered,
			[]string{"engineer-9", "engineer-1", "is still another session", "was not recovered"}, nil)
		assertStoredSessions(t, f.db,
			wantSessionRow{ID: 1, Name: "engineer-9", Key: "cur-key", RegisteredAt: claimSeedAt},
			wantSessionRow{ID: 2, Name: "engineer-1", Key: "f-key", RegisteredAt: claimSeedAt},
		)
		assertDisplacedRows(t, f.db)
		assertLastCall(t, f.svc, "f-key", claimTestStart, true)
	})

	t.Run("rename current key with from own name changes only the name", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		project := f.ext.addProject("acme/app")
		insertSession(t, f.db, sessionSeed{
			name: "engineer-1", key: "cur-key", project: project.ID, directory: "/old", registeredAt: claimSeedAt,
		})
		f.svc.noteCall("cur-key")
		f.clock.Advance(10 * time.Minute)
		res, err := commitRename(context.Background(), f.svc, "engineer-9", "engineer-1", claim{
			Key: "cur-key", Project: project.Name, Directory: "/new", Clone: "/clone/new",
		})
		if err != nil {
			t.Fatalf("rename: %v", err)
		}
		if res.Session != (Session{ID: 1, Name: "engineer-9", Project: project.ID, Directory: "/old", RegisteredAt: claimSeedAt}) {
			t.Fatalf("session = %+v", res.Session)
		}
		if res.Project != project || res.Noted != "" || res.Displaced != "" {
			t.Fatalf("claimed = %+v", res)
		}
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-9", Key: "cur-key", Project: project.ID, Directory: "/old", RegisteredAt: claimSeedAt,
		})
		assertDisplacedRows(t, f.db)
		if clones := f.ext.addCloneCalls(); len(clones) != 0 {
			t.Fatalf("AddClone calls = %+v, want none", clones)
		}
		assertLastCall(t, f.svc, "cur-key", claimTestStart, true)
	})

	t.Run("rename current key from own name rejects existing target", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "cur-key", registeredAt: claimSeedAt})
		insertSession(t, f.db, sessionSeed{name: "engineer-9", key: "t-key", registeredAt: claimSeedAt})
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "cur-key", "t-key")
		_, err := commitRename(context.Background(), f.svc, "engineer-9", "engineer-1", claim{Key: "cur-key"})
		e := requireAppError(t, err, apperr.NameInUse, "engineer-9", "already has a record")
		when := clock.Local(claimTestStart).Format(time.RFC3339)
		if strings.Contains(e.Detail, when) || strings.Contains(e.Detail, "takeover") {
			t.Fatalf("target-record detail mentions time or takeover: %q", e.Detail)
		}
		if after := dbtest.Dump(t, f.db); after != beforeDump {
			t.Fatalf("database changed on rejected rename")
		}
		assertCallSnapshot(t, f.svc, beforeCalls)
	})

	t.Run("rename without from current key changes only the name", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		project := f.ext.addProject("acme/app")
		insertSession(t, f.db, sessionSeed{
			name: "engineer-1", key: "cur-key", project: project.ID, directory: "/old", registeredAt: claimSeedAt,
		})
		res, err := commitRename(context.Background(), f.svc, "engineer-9", "", claim{Key: "cur-key"})
		if err != nil {
			t.Fatalf("rename: %v", err)
		}
		if res.Session != (Session{ID: 1, Name: "engineer-9", Project: project.ID, Directory: "/old", RegisteredAt: claimSeedAt}) {
			t.Fatalf("session = %+v", res.Session)
		}
		if res.Project != project || res.Noted != "" || res.Displaced != "" {
			t.Fatalf("claimed = %+v", res)
		}
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-9", Key: "cur-key", Project: project.ID, Directory: "/old", RegisteredAt: claimSeedAt,
		})
	})

	t.Run("rename current key from another name is already registered", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "cur-key", registeredAt: claimSeedAt})
		insertSession(t, f.db, sessionSeed{name: "engineer-2", key: "f-key", registeredAt: claimSeedAt})
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "cur-key", "f-key")
		_, err := commitRename(context.Background(), f.svc, "engineer-9", "engineer-2", claim{Key: "cur-key"})
		assertRejected(t, f, beforeDump, beforeCalls, err, apperr.AlreadyRegistered,
			[]string{"engineer-1", "engineer-2", "is still another session", "was not recovered"}, nil)
	})

	t.Run("rename current key from missing name omits reconnect wording", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "cur-key", registeredAt: claimSeedAt})
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "cur-key")
		_, err := commitRename(context.Background(), f.svc, "engineer-9", "missing-from", claim{Key: "cur-key"})
		assertRejected(t, f, beforeDump, beforeCalls, err, apperr.AlreadyRegistered,
			[]string{"engineer-1", "no session is currently named \"missing-from\""},
			[]string{"never been registered", "is still another session", "was not recovered"})
	})

	t.Run("rename current key from own earlier name says no session now", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "cur-key", registeredAt: claimSeedAt})
		if _, err := commitRename(context.Background(), f.svc, "engineer-9", "", claim{Key: "cur-key"}); err != nil {
			t.Fatalf("initial rename: %v", err)
		}
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "cur-key")
		_, err := commitRename(context.Background(), f.svc, "engineer-5", "engineer-1", claim{Key: "cur-key"})
		assertRejected(t, f, beforeDump, beforeCalls, err, apperr.AlreadyRegistered,
			[]string{"engineer-9", "engineer-1", "no session is currently named \"engineer-1\""},
			[]string{"never been registered", "is still another session", "was not recovered"})
	})

	t.Run("rename from differently cased missing name returns unknown-session", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "f-key", registeredAt: claimSeedAt})
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "fresh-key", "f-key")
		_, err := commitRename(context.Background(), f.svc, "engineer-9", "Engineer-1", claim{Key: "fresh-key"})
		assertRejected(t, f, beforeDump, beforeCalls, err, apperr.UnknownSession,
			[]string{"existing names: engineer-1"}, nil)
	})

	t.Run("rename current key to differently cased name succeeds", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "cur-key", registeredAt: claimSeedAt})
		res, err := commitRename(context.Background(), f.svc, "Engineer-1", "", claim{Key: "cur-key"})
		if err != nil {
			t.Fatalf("rename: %v", err)
		}
		if res.Session != (Session{ID: 1, Name: "Engineer-1", RegisteredAt: claimSeedAt}) {
			t.Fatalf("session = %+v", res.Session)
		}
		if res.Noted != "" || res.Displaced != "" {
			t.Fatalf("claimed = %+v", res)
		}
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "Engineer-1", Key: "cur-key", RegisteredAt: claimSeedAt,
		})
		assertDisplacedRows(t, f.db)
	})
}

// TestRenameProjectChecks checks previous-project comparisons and clone handling during rename.
func TestRenameProjectChecks(t *testing.T) {
	t.Parallel()

	t.Run("rename from another project rejects before source is taken over", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		first := f.ext.addProject("acme/app")
		second := f.ext.addProject("acme/other")
		insertSession(t, f.db, sessionSeed{
			name: "engineer-1", key: "f-key", project: second.ID, registeredAt: claimSeedAt,
		})
		f.svc.noteCall("f-key")
		f.clock.Advance(10 * time.Minute)
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "f-key", "new-key")
		_, err := commitRename(context.Background(), f.svc, "engineer-9", "engineer-1", claim{
			Key: "new-key", Project: first.Name, Directory: "/work", Clone: "/clone", Takeover: true,
		})
		assertRejected(t, f, beforeDump, beforeCalls, err, apperr.ProjectMismatch,
			[]string{"engineer-1", second.Name, first.Name}, nil)
		assertLastCall(t, f.svc, "f-key", claimTestStart, true)
	})

	t.Run("rename without project rejects source with project", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		project := f.ext.addProject("acme/app")
		insertSession(t, f.db, sessionSeed{
			name: "engineer-1", key: "f-key", project: project.ID, registeredAt: claimSeedAt,
		})
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "f-key", "new-key")
		_, err := commitRename(context.Background(), f.svc, "engineer-9", "engineer-1", claim{
			Key: "new-key", Takeover: true,
		})
		assertRejected(t, f, beforeDump, beforeCalls, err, apperr.ProjectMismatch,
			[]string{"engineer-1", project.Name, "no project was given this time"}, nil)
	})

	t.Run("rename source without project rejects a named project", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		project := f.ext.addProject("acme/app")
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "f-key", registeredAt: claimSeedAt})
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "f-key", "new-key")
		_, err := commitRename(context.Background(), f.svc, "engineer-9", "engineer-1", claim{
			Key: "new-key", Project: project.Name, Directory: "/work", Clone: "/clone", Takeover: true,
		})
		assertRejected(t, f, beforeDump, beforeCalls, err, apperr.ProjectMismatch,
			[]string{"engineer-1", "no project", project.Name}, nil)
	})

	t.Run("rename current key from own name skips project check and keeps profile", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		first := f.ext.addProject("acme/app")
		second := f.ext.addProject("acme/other")
		insertSession(t, f.db, sessionSeed{
			name: "engineer-1", key: "cur-key", project: first.ID, directory: "/old", registeredAt: claimSeedAt,
		})
		res, err := commitRename(context.Background(), f.svc, "engineer-9", "engineer-1", claim{
			Key: "cur-key", Project: second.Name, Directory: "/new", Clone: "/clone/new",
		})
		if err != nil {
			t.Fatalf("rename: %v", err)
		}
		if res.Session.Project != first.ID || res.Session.Directory != "/old" || !res.Session.RegisteredAt.Equal(claimSeedAt) {
			t.Fatalf("session = %+v", res.Session)
		}
		if res.Project != first {
			t.Fatalf("project = %+v, want %+v", res.Project, first)
		}
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-9", Key: "cur-key", Project: first.ID, Directory: "/old", RegisteredAt: claimSeedAt,
		})
		if clones := f.ext.addCloneCalls(); len(clones) != 0 {
			t.Fatalf("AddClone calls = %+v, want none", clones)
		}
	})

	t.Run("current rename from another project rejects before already registered", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		first := f.ext.addProject("acme/app")
		second := f.ext.addProject("acme/other")
		insertSession(t, f.db, sessionSeed{
			name: "engineer-1", key: "cur-key", project: first.ID, registeredAt: claimSeedAt,
		})
		insertSession(t, f.db, sessionSeed{
			name: "engineer-2", key: "f-key", project: second.ID, registeredAt: claimSeedAt,
		})
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "cur-key", "f-key")
		_, err := commitRename(context.Background(), f.svc, "engineer-9", "engineer-2", claim{
			Key: "cur-key", Project: first.Name, Directory: "/work", Clone: "/clone",
		})
		assertRejected(t, f, beforeDump, beforeCalls, err, apperr.ProjectMismatch,
			[]string{"engineer-2", second.Name, first.Name}, nil)
	})

	t.Run("rename Find error is returned unchanged", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "f-key", registeredAt: claimSeedAt})
		sentinel := apperr.New(apperr.UnknownProject, "project is not registered")
		f.ext.setFindErr(sentinel)
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "f-key", "new-key")
		_, err := commitRename(context.Background(), f.svc, "engineer-9", "engineer-1", claim{
			Key: "new-key", Project: "acme/missing", Directory: "/work", Clone: "/clone",
		})
		if err != sentinel { //nolint:errorlint // The contract requires the original error object unchanged.
			t.Fatalf("rename error = %v, want sentinel unchanged", err)
		}
		if after := dbtest.Dump(t, f.db); after != beforeDump {
			t.Fatalf("database changed on Find error")
		}
		assertCallSnapshot(t, f.svc, beforeCalls)
	})

	t.Run("rename reconnect writes project and adds clone", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		project := f.ext.addProject("acme/app")
		insertSession(t, f.db, sessionSeed{
			name: "engineer-1", key: "f-key", project: project.ID, directory: "/old", registeredAt: claimSeedAt,
		})
		f.svc.noteCall("f-key")
		f.clock.Advance(30 * time.Minute)
		now := claimTestStart.Add(30 * time.Minute)
		res, err := commitRename(context.Background(), f.svc, "engineer-9", "engineer-1", claim{
			Key: "new-key", Project: project.Name, Directory: "/new", Clone: "/clone/new",
		})
		if err != nil {
			t.Fatalf("rename: %v", err)
		}
		if res.Session != (Session{ID: 1, Name: "engineer-9", Project: project.ID, Directory: "/new", RegisteredAt: now}) {
			t.Fatalf("session = %+v", res.Session)
		}
		if res.Project != project || res.Noted != "new-key" || res.Displaced != "f-key" {
			t.Fatalf("claimed = %+v", res)
		}
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-9", Key: "new-key", Project: project.ID, Directory: "/new", RegisteredAt: now,
		})
		assertDisplacedRows(t, f.db, displacedDBRow{Key: "f-key", SessionID: 1, At: now})
		if clones := f.ext.addCloneCalls(); len(clones) != 1 || clones[0].ID != project.ID || clones[0].Clone != "/clone/new" {
			t.Fatalf("AddClone calls = %+v", clones)
		}
	})

	t.Run("rename without from ignores project mismatch for target", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		first := f.ext.addProject("acme/app")
		second := f.ext.addProject("acme/other")
		insertSession(t, f.db, sessionSeed{
			name: "engineer-1", key: "cur-key", project: first.ID, registeredAt: claimSeedAt,
		})
		insertSession(t, f.db, sessionSeed{
			name: "engineer-9", key: "t-key", project: second.ID, registeredAt: claimSeedAt,
		})
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "cur-key", "t-key")
		_, err := commitRename(context.Background(), f.svc, "engineer-9", "", claim{Key: "cur-key"})
		assertRejected(t, f, beforeDump, beforeCalls, err, apperr.NameInUse,
			[]string{"engineer-9", "already has a record"}, []string{"takeover"})
	})
}

// TestRenameRegisteredAt checks which rename calls update the registration time.
func TestRenameRegisteredAt(t *testing.T) {
	t.Parallel()

	t.Run("plain rename keeps registration time", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		project := f.ext.addProject("acme/app")
		insertSession(t, f.db, sessionSeed{
			name: "engineer-1", key: "cur-key", project: project.ID, directory: "/old", registeredAt: claimSeedAt,
		})
		f.clock.Advance(15 * time.Minute)
		if _, err := commitRename(context.Background(), f.svc, "engineer-9", "", claim{Key: "cur-key"}); err != nil {
			t.Fatalf("rename: %v", err)
		}
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-9", Key: "cur-key", Project: project.ID, Directory: "/old", RegisteredAt: claimSeedAt,
		})
	})

	t.Run("rename with from by current key keeps registration time", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		project := f.ext.addProject("acme/app")
		insertSession(t, f.db, sessionSeed{
			name: "engineer-1", key: "cur-key", project: project.ID, directory: "/old", registeredAt: claimSeedAt,
		})
		f.clock.Advance(15 * time.Minute)
		if _, err := commitRename(context.Background(), f.svc, "engineer-9", "engineer-1", claim{
			Key: "cur-key", Project: project.Name, Directory: "/new", Clone: "/clone/new",
		}); err != nil {
			t.Fatalf("rename: %v", err)
		}
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-9", Key: "cur-key", Project: project.ID, Directory: "/old", RegisteredAt: claimSeedAt,
		})
	})

	t.Run("rename with from on reconnecting key updates registration time", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		id := insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "f-key", registeredAt: claimSeedAt})
		insertDisplacedKey(t, f.db, "new-key", id, claimSeedAt)
		f.svc.noteCall("f-key")
		f.clock.Advance(30 * time.Minute)
		now := claimTestStart.Add(30 * time.Minute)
		if _, err := commitRename(context.Background(), f.svc, "engineer-9", "engineer-1", claim{Key: "new-key"}); err != nil {
			t.Fatalf("rename: %v", err)
		}
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-9", Key: "new-key", RegisteredAt: now,
		})
		assertDisplacedRows(t, f.db, displacedDBRow{Key: "f-key", SessionID: 1, At: now})
	})

	t.Run("rename unchanged keeps registration time", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "cur-key", registeredAt: claimSeedAt})
		f.clock.Advance(15 * time.Minute)
		if _, err := commitRename(context.Background(), f.svc, "engineer-1", "missing-from", claim{Key: "cur-key"}); err != nil {
			t.Fatalf("rename: %v", err)
		}
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "cur-key", RegisteredAt: claimSeedAt,
		})
	})
}

// TestPeersAddressWriteRenameRules checks peers_address writes and preservation
// across every successful rename path and failure path.
func TestPeersAddressWriteRenameRules(t *testing.T) {
	t.Parallel()

	const (
		oldAddress = "old@alias#old"
		newAddress = "new@alias#new"
	)

	t.Run("normal rename overwrites reported address", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		project := f.ext.addProject("acme/app")
		id := insertSession(t, f.db, sessionSeed{
			name: "engineer-1", key: "cur-key", project: project.ID, directory: "/old", registeredAt: claimSeedAt,
		})
		updateSessionPeersAddress(t, f.db, id, oldAddress)
		res, err := commitRename(context.Background(), f.svc, "engineer-9", "", claim{
			Key: "cur-key", PeersAddress: newAddress,
		})
		if err != nil {
			t.Fatalf("rename: %v", err)
		}
		if res.Session != (Session{
			ID: 1, Name: "engineer-9", Project: project.ID, Directory: "/old", RegisteredAt: claimSeedAt, PeersAddress: newAddress,
		}) {
			t.Fatalf("session = %+v", res.Session)
		}
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-9", Key: "cur-key", Project: project.ID, Directory: "/old", RegisteredAt: claimSeedAt, PeersAddress: newAddress,
		})
	})

	t.Run("normal rename without address preserves address", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		project := f.ext.addProject("acme/app")
		id := insertSession(t, f.db, sessionSeed{
			name: "engineer-1", key: "cur-key", project: project.ID, directory: "/old", registeredAt: claimSeedAt,
		})
		updateSessionPeersAddress(t, f.db, id, oldAddress)
		res, err := commitRename(context.Background(), f.svc, "engineer-9", "", claim{Key: "cur-key"})
		if err != nil {
			t.Fatalf("rename: %v", err)
		}
		if res.Session != (Session{
			ID: 1, Name: "engineer-9", Project: project.ID, Directory: "/old", RegisteredAt: claimSeedAt, PeersAddress: oldAddress,
		}) {
			t.Fatalf("session = %+v", res.Session)
		}
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-9", Key: "cur-key", Project: project.ID, Directory: "/old", RegisteredAt: claimSeedAt, PeersAddress: oldAddress,
		})
	})

	for _, noop := range []struct {
		name string
		from string
	}{
		{name: "no from", from: ""},
		{name: "from current name", from: "engineer-1"},
		{name: "from missing name", from: "missing-from"},
	} {
		for _, addressCase := range []struct {
			name     string
			reported string
			want     string
		}{
			{name: "overwrites reported address", reported: newAddress, want: newAddress},
			{name: "without address leaves database unchanged", reported: "", want: oldAddress},
		} {
			t.Run("no-op rename "+noop.name+" "+addressCase.name, func(t *testing.T) {
				f := newClaimFixture(t, claimTestStart)
				project := f.ext.addProject("acme/app")
				id := insertSession(t, f.db, sessionSeed{
					name: "engineer-1", key: "cur-key", project: project.ID, directory: "/old", registeredAt: claimSeedAt,
				})
				updateSessionPeersAddress(t, f.db, id, oldAddress)
				f.svc.noteCall("cur-key")
				f.clock.Advance(10 * time.Minute)
				beforeDump := dbtest.Dump(t, f.db)
				beforeCalls := snapshotCalls(f.svc, "cur-key")
				res, err := commitRename(context.Background(), f.svc, "engineer-1", noop.from, claim{
					Key: "cur-key", PeersAddress: addressCase.reported,
				})
				if err != nil {
					t.Fatalf("rename: %v", err)
				}
				if res.Session != (Session{
					ID: 1, Name: "engineer-1", Project: project.ID, Directory: "/old", RegisteredAt: claimSeedAt, PeersAddress: addressCase.want,
				}) {
					t.Fatalf("session = %+v", res.Session)
				}
				if res.Project != project || res.Noted != "" || res.Displaced != "" {
					t.Fatalf("claimed = %+v", res)
				}
				assertStoredSessions(t, f.db, wantSessionRow{
					ID: 1, Name: "engineer-1", Key: "cur-key", Project: project.ID, Directory: "/old", RegisteredAt: claimSeedAt, PeersAddress: addressCase.want,
				})
				if addressCase.reported == "" {
					if after := dbtest.Dump(t, f.db); after != beforeDump {
						t.Fatalf("database changed on unchanged rename without address")
					}
				}
				assertCallSnapshot(t, f.svc, beforeCalls)
				if clones := f.ext.addCloneCalls(); len(clones) != 0 {
					t.Fatalf("AddClone calls = %+v, want none", clones)
				}
			})
		}
	}

	for _, tc := range []struct {
		name      string
		displaced bool
		reported  string
		want      string
	}{
		{name: "fresh key saves reported address", displaced: false, reported: newAddress, want: newAddress},
		{name: "fresh key without address clears stored address", displaced: false, reported: "", want: ""},
		{name: "displaced key saves reported address", displaced: true, reported: newAddress, want: newAddress},
		{name: "displaced key without address clears stored address", displaced: true, reported: "", want: ""},
	} {
		t.Run("rename with from reconnect "+tc.name, func(t *testing.T) {
			f := newClaimFixture(t, claimTestStart)
			id := insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "f-key", registeredAt: claimSeedAt})
			updateSessionPeersAddress(t, f.db, id, oldAddress)
			if tc.displaced {
				insertDisplacedKey(t, f.db, "new-key", id, claimSeedAt)
			}
			res, err := commitRename(context.Background(), f.svc, "engineer-9", "engineer-1", claim{
				Key: "new-key", PeersAddress: tc.reported,
			})
			if err != nil {
				t.Fatalf("rename: %v", err)
			}
			if res.Session.PeersAddress != tc.want {
				t.Fatalf("session peers address = %q, want %q", res.Session.PeersAddress, tc.want)
			}
			assertStoredSessions(t, f.db, wantSessionRow{
				ID: 1, Name: "engineer-9", Key: "new-key", RegisteredAt: claimTestStart, PeersAddress: tc.want,
			})
			assertDisplacedRows(t, f.db, displacedDBRow{Key: "f-key", SessionID: 1, At: claimTestStart})
		})
	}

	t.Run("rename with from reconnect to same name saves reported address", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		id := insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "f-key", registeredAt: claimSeedAt})
		updateSessionPeersAddress(t, f.db, id, oldAddress)
		res, err := commitRename(context.Background(), f.svc, "engineer-1", "engineer-1", claim{
			Key: "new-key", PeersAddress: newAddress,
		})
		if err != nil {
			t.Fatalf("rename: %v", err)
		}
		if res.Session.PeersAddress != newAddress {
			t.Fatalf("session peers address = %q, want %q", res.Session.PeersAddress, newAddress)
		}
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "new-key", RegisteredAt: claimTestStart, PeersAddress: newAddress,
		})
		assertDisplacedRows(t, f.db, displacedDBRow{Key: "f-key", SessionID: 1, At: claimTestStart})
	})

	t.Run("rename with from reconnect to same name without address clears stored address", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		id := insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "f-key", registeredAt: claimSeedAt})
		updateSessionPeersAddress(t, f.db, id, oldAddress)
		res, err := commitRename(context.Background(), f.svc, "engineer-1", "engineer-1", claim{Key: "new-key"})
		if err != nil {
			t.Fatalf("rename: %v", err)
		}
		if res.Session.PeersAddress != "" {
			t.Fatalf("session peers address = %q, want empty", res.Session.PeersAddress)
		}
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "new-key", RegisteredAt: claimTestStart,
		})
		assertDisplacedRows(t, f.db, displacedDBRow{Key: "f-key", SessionID: 1, At: claimTestStart})
	})

	t.Run("invalid argument preserves address", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		id := insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "cur-key", registeredAt: claimSeedAt})
		updateSessionPeersAddress(t, f.db, id, oldAddress)
		ctx, _ := withCall(context.Background(), "cur-key")
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "cur-key")
		_, err := f.svc.handleRename(ctx, sessionRenameRequest{To: "engineer-9", PeersAddress: "secret\naddress"})
		assertRejected(t, f, beforeDump, beforeCalls, err, apperr.InvalidArgument,
			[]string{"peers_address"}, []string{"secret"})
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "cur-key", RegisteredAt: claimSeedAt, PeersAddress: oldAddress,
		})
	})

	t.Run("name in use preserves address", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		id := insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "cur-key", registeredAt: claimSeedAt})
		updateSessionPeersAddress(t, f.db, id, oldAddress)
		insertSession(t, f.db, sessionSeed{name: "engineer-9", key: "t-key", registeredAt: claimSeedAt})
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "cur-key", "t-key")
		_, err := commitRename(context.Background(), f.svc, "engineer-9", "", claim{
			Key: "cur-key", PeersAddress: newAddress,
		})
		assertRejected(t, f, beforeDump, beforeCalls, err, apperr.NameInUse,
			[]string{"engineer-9", "already has a record"}, nil)
		assertStoredSessions(t, f.db,
			wantSessionRow{ID: 1, Name: "engineer-1", Key: "cur-key", RegisteredAt: claimSeedAt, PeersAddress: oldAddress},
			wantSessionRow{ID: 2, Name: "engineer-9", Key: "t-key", RegisteredAt: claimSeedAt},
		)
	})

	t.Run("already registered preserves address", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		id := insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "cur-key", registeredAt: claimSeedAt})
		updateSessionPeersAddress(t, f.db, id, oldAddress)
		insertSession(t, f.db, sessionSeed{name: "engineer-2", key: "f-key", registeredAt: claimSeedAt})
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "cur-key", "f-key")
		_, err := commitRename(context.Background(), f.svc, "engineer-9", "engineer-2", claim{
			Key: "cur-key", PeersAddress: newAddress,
		})
		assertRejected(t, f, beforeDump, beforeCalls, err, apperr.AlreadyRegistered,
			[]string{"engineer-1", "engineer-2"}, nil)
		assertStoredSessions(t, f.db,
			wantSessionRow{ID: 1, Name: "engineer-1", Key: "cur-key", RegisteredAt: claimSeedAt, PeersAddress: oldAddress},
			wantSessionRow{ID: 2, Name: "engineer-2", Key: "f-key", RegisteredAt: claimSeedAt},
		)
	})

	t.Run("unknown session preserves address and creates no session", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		id := insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "a-key", registeredAt: claimSeedAt})
		updateSessionPeersAddress(t, f.db, id, oldAddress)
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "fresh-key", "a-key")
		_, err := commitRename(context.Background(), f.svc, "engineer-9", "missing-from", claim{
			Key: "fresh-key", PeersAddress: newAddress,
		})
		assertRejected(t, f, beforeDump, beforeCalls, err, apperr.UnknownSession,
			[]string{"engineer-1"}, nil)
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "a-key", RegisteredAt: claimSeedAt, PeersAddress: oldAddress,
		})
		assertDisplacedRows(t, f.db)
	})

	t.Run("project mismatch preserves address", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		first := f.ext.addProject("acme/app")
		second := f.ext.addProject("acme/other")
		id := insertSession(t, f.db, sessionSeed{
			name: "engineer-1", key: "f-key", project: second.ID, registeredAt: claimSeedAt,
		})
		updateSessionPeersAddress(t, f.db, id, oldAddress)
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "f-key", "new-key")
		_, err := commitRename(context.Background(), f.svc, "engineer-9", "engineer-1", claim{
			Key: "new-key", Project: first.Name, Directory: "/work", Clone: "/clone", PeersAddress: newAddress,
		})
		assertRejected(t, f, beforeDump, beforeCalls, err, apperr.ProjectMismatch,
			[]string{"engineer-1", second.Name, first.Name}, nil)
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "f-key", Project: second.ID, RegisteredAt: claimSeedAt, PeersAddress: oldAddress,
		})
	})

	t.Run("unknown project preserves address", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		id := insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "f-key", registeredAt: claimSeedAt})
		updateSessionPeersAddress(t, f.db, id, oldAddress)
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "f-key", "new-key")
		_, err := commitRename(context.Background(), f.svc, "engineer-9", "engineer-1", claim{
			Key: "new-key", Project: "acme/missing", Directory: "/work", Clone: "/clone", PeersAddress: newAddress,
		})
		assertRejected(t, f, beforeDump, beforeCalls, err, apperr.UnknownProject,
			[]string{"not registered"}, nil)
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "f-key", RegisteredAt: claimSeedAt, PeersAddress: oldAddress,
		})
	})

	t.Run("taken over key preserves address", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		id := insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "current-key", registeredAt: claimSeedAt})
		updateSessionPeersAddress(t, f.db, id, oldAddress)
		insertDisplacedKey(t, f.db, "old-key", id, claimSeedAt)
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "old-key", "current-key")
		_, err := commitRename(context.Background(), f.svc, "engineer-9", "", claim{
			Key: "old-key", PeersAddress: newAddress,
		})
		assertRejected(t, f, beforeDump, beforeCalls, err, apperr.TakenOver,
			[]string{"engineer-1"}, nil)
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "current-key", RegisteredAt: claimSeedAt, PeersAddress: oldAddress,
		})
		assertDisplacedRows(t, f.db, displacedDBRow{Key: "old-key", SessionID: 1, At: claimSeedAt})
	})

	t.Run("not registered preserves address and creates no session", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		id := insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "existing-key", registeredAt: claimSeedAt})
		updateSessionPeersAddress(t, f.db, id, oldAddress)
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "fresh-key", "existing-key")
		_, err := commitRename(context.Background(), f.svc, "engineer-9", "", claim{
			Key: "fresh-key", PeersAddress: newAddress,
		})
		assertRejected(t, f, beforeDump, beforeCalls, err, apperr.NotRegistered,
			[]string{"register first"}, nil)
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "existing-key", RegisteredAt: claimSeedAt, PeersAddress: oldAddress,
		})
		assertDisplacedRows(t, f.db)
	})
}

// TestRenameRetiredName checks that a retired record's name cannot be taken back with from, that renaming
// to it is refused like renaming to any name with a record, and that no key of a retired record can rename
// with from.
func TestRenameRetiredName(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		to       string
		takeover bool
	}{
		{name: "fresh key without takeover", to: "engineer-5"},
		{name: "fresh key with takeover", to: "engineer-5", takeover: true},
		{name: "fresh key back to the same name", to: "engineer-1", takeover: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newRetiredClaimFixture(t)
			beforeDump := dbtest.Dump(t, f.db)
			beforeCalls := snapshotCalls(f.svc, retiredClaimKeys...)
			_, err := commitRename(context.Background(), f.svc, tc.to, "engineer-1", claim{Key: "k-new", Takeover: tc.takeover})
			assertRejected(t, f, beforeDump, beforeCalls, err, apperr.NameInUse, retiredNameParts,
				[]string{"last made a successful call"})
		})
	}

	t.Run("rename to the retired name", func(t *testing.T) {
		t.Parallel()
		f := newRetiredClaimFixture(t)
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, retiredClaimKeys...)
		_, err := commitRename(context.Background(), f.svc, "engineer-1", "", claim{Key: "key-2"})
		assertRejected(t, f, beforeDump, beforeCalls, err, apperr.NameInUse,
			[]string{`"engineer-1"`, "already has a record"}, []string{"retired"})
	})

	for _, tc := range []struct {
		name string
		from string
		key  string
	}{
		{name: "retired record's own former key with takeover", from: "engineer-1", key: "key-1"},
		{name: "retired record's former key", from: "engineer-2", key: "key-1"},
		{name: "retired record's older key", from: "engineer-2", key: "older-key-1"},
		{name: "placeholder key with from", from: "engineer-2", key: "retired:1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newRetiredClaimFixture(t)
			beforeDump := dbtest.Dump(t, f.db)
			beforeCalls := snapshotCalls(f.svc, retiredClaimKeys...)
			_, err := commitRename(context.Background(), f.svc, "engineer-5", tc.from, claim{Key: tc.key, Takeover: true})
			assertRejected(t, f, beforeDump, beforeCalls, err, apperr.TakenOver, retiredKeyParts,
				[]string{"has been retired"})
		})
	}
}
