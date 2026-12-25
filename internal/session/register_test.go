package session

import (
	"context"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/vislake/speed/pkg/core"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

var (
	claimTestStart = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	claimSeedAt    = time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
)

func newClaimFixture(t *testing.T, start time.Time, extra ...core.Module) *serviceFixture {
	t.Helper()
	clk := testclock.New(start)
	ext := newFakeExternal()
	modules := make([]core.Module, 0, 1+len(extra))
	modules = append(modules, Module(Options{Clock: clk}))
	modules = append(modules, extra...)
	handle := dbtest.Open(t, modules...)
	return &serviceFixture{
		db:    handle,
		ext:   ext,
		clock: clk,
		svc:   newService(handle, ext, clk),
	}
}

func newFaultFixture(t *testing.T, start time.Time) (*serviceFixture, *dbtest.WriteFault) {
	t.Helper()
	fault := dbtest.NewWriteFault()
	faultModule := core.Module{
		Name:      "test-write-fault",
		Resources: []any{fault.Plugin()},
	}
	clk := testclock.New(start)
	ext := newFakeExternal()
	handle := dbtest.Open(t, Module(Options{}), faultModule)
	return &serviceFixture{
		db:    handle,
		ext:   ext,
		clock: clk,
		svc:   newService(handle, ext, clk),
	}, fault
}

func commitRegister(ctx context.Context, svc *service, name string, c claim) (claimed, error) {
	return svc.commitClaim(ctx, func(tx *gorm.DB) (claimed, error) {
		return svc.register(tx, name, c)
	})
}

func commitRename(ctx context.Context, svc *service, to, from string, c claim) (claimed, error) {
	return svc.commitClaim(ctx, func(tx *gorm.DB) (claimed, error) {
		return svc.rename(tx, to, from, c)
	})
}

type wantSessionRow struct {
	ID           SessionID
	Name         string
	Key          string
	Project      external.ProjectID
	Directory    string
	RegisteredAt time.Time
	PeersAddress string
}

type displacedDBRow struct {
	Key       string    `gorm:"column:key"`
	SessionID SessionID `gorm:"column:session_id"`
	At        time.Time `gorm:"column:at"`
}

func assertStoredSessions(t *testing.T, handle *gorm.DB, want ...wantSessionRow) {
	t.Helper()
	rows := make([]sessionRow, 0)
	if err := handle.Table("sessions").Order("id").Find(&rows).Error; err != nil {
		t.Fatalf("read sessions: %v", err)
	}
	if len(rows) != len(want) {
		t.Fatalf("sessions count = %d, want %d (%+v)", len(rows), len(want), rows)
	}
	for i, row := range rows {
		w := want[i]
		var project external.ProjectID
		if row.ProjectID != nil {
			project = external.ProjectID(*row.ProjectID)
		}
		directory := ""
		if row.Directory != nil {
			directory = *row.Directory
		}
		peersAddress := ""
		if row.PeersAddress != nil {
			peersAddress = *row.PeersAddress
		}
		peersNull := row.PeersAddress == nil
		if row.ID != w.ID || row.Name != w.Name || row.Key != w.Key ||
			project != w.Project || directory != w.Directory || !row.RegisteredAt.Equal(w.RegisteredAt) ||
			peersAddress != w.PeersAddress || (w.PeersAddress == "" && !peersNull) {
			t.Fatalf("session[%d] = {ID:%d Name:%q Key:%q Project:%d Dir:%q At:%v PeersAddress:%q NULL:%v}, want %+v",
				i, row.ID, row.Name, row.Key, project, directory, row.RegisteredAt, peersAddress, peersNull, w)
		}
	}
}

func assertDisplacedRows(t *testing.T, handle *gorm.DB, want ...displacedDBRow) {
	t.Helper()
	rows := make([]displacedDBRow, 0)
	if err := handle.Table("displaced_keys").Order(`"key"`).Find(&rows).Error; err != nil {
		t.Fatalf("read displaced_keys: %v", err)
	}
	if len(rows) != len(want) {
		t.Fatalf("displaced_keys count = %d, want %d (%+v)", len(rows), len(want), rows)
	}
	for i, row := range rows {
		w := want[i]
		if row.Key != w.Key || row.SessionID != w.SessionID || !row.At.Equal(w.At) {
			t.Fatalf("displaced[%d] = %+v, want %+v", i, row, w)
		}
	}
}

type callState struct {
	At     time.Time
	Online bool
}

func snapshotCalls(svc *service, keys ...string) map[string]callState {
	out := make(map[string]callState, len(keys))
	for _, key := range keys {
		at, online := svc.lastCall(key)
		out[key] = callState{At: at, Online: online}
	}
	return out
}

func assertCallSnapshot(t *testing.T, svc *service, before map[string]callState) {
	t.Helper()
	for key, want := range before {
		at, online := svc.lastCall(key)
		if !at.Equal(want.At) || online != want.Online {
			t.Fatalf("lastCall(%q) = (%v, %v), want (%v, %v)", key, at, online, want.At, want.Online)
		}
	}
}

func assertLastCall(t *testing.T, svc *service, key string, wantAt time.Time, wantOnline bool) {
	t.Helper()
	at, online := svc.lastCall(key)
	if !at.Equal(wantAt) || online != wantOnline {
		t.Fatalf("lastCall(%q) = (%v, %v), want (%v, %v)", key, at, online, wantAt, wantOnline)
	}
}

func assertRejected(
	t *testing.T,
	f *serviceFixture,
	beforeDump string,
	beforeCalls map[string]callState,
	err error,
	wantCode apperr.Code,
	parts []string,
	absent []string,
) {
	t.Helper()
	e := requireAppError(t, err, wantCode, parts...)
	for _, part := range absent {
		if strings.Contains(e.Detail, part) {
			t.Fatalf("detail %q unexpectedly contains %q", e.Detail, part)
		}
	}
	if after := dbtest.Dump(t, f.db); after != beforeDump {
		t.Fatalf("database changed on rejected call\nbefore:\n%s\nafter:\n%s", beforeDump, after)
	}
	assertCallSnapshot(t, f.svc, beforeCalls)
}

// TestRegisterCases checks every row of the registration table, including fresh and displaced keys.
func TestRegisterCases(t *testing.T) {
	t.Parallel()

	t.Run("create fresh session with project", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		project := f.ext.addProject("acme/app")
		res, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{
			Key: "k-new", Directory: "/work/app", Clone: "/clone/app", Project: project.Name,
		})
		if err != nil {
			t.Fatalf("register: %v", err)
		}
		if res.Session != (Session{ID: 1, Name: "engineer-1", Project: 1, Directory: "/work/app", RegisteredAt: claimTestStart}) {
			t.Fatalf("session = %+v", res.Session)
		}
		if res.Project != project {
			t.Fatalf("project = %+v, want %+v", res.Project, project)
		}
		if res.Noted != "k-new" || res.Displaced != "" {
			t.Fatalf("claimed = %+v", res)
		}
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "k-new", Project: 1, Directory: "/work/app", RegisteredAt: claimTestStart,
		})
		assertDisplacedRows(t, f.db)
		if clones := f.ext.addCloneCalls(); len(clones) != 1 || clones[0].ID != 1 || clones[0].Clone != "/clone/app" || clones[0].Tx == nil {
			t.Fatalf("AddClone calls = %+v", clones)
		}
		if finds := f.ext.findCalls(); len(finds) != 1 || finds[0].Name != "acme/app" || finds[0].Tx == nil {
			t.Fatalf("Find calls = %+v", finds)
		}
		assertLastCall(t, f.svc, "k-new", claimTestStart, true)
	})

	t.Run("create fresh session without project", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		res, err := commitRegister(context.Background(), f.svc, "plain", claim{Key: "k-plain"})
		if err != nil {
			t.Fatalf("register: %v", err)
		}
		if res.Session != (Session{ID: 1, Name: "plain", RegisteredAt: claimTestStart}) {
			t.Fatalf("session = %+v", res.Session)
		}
		if res.Project != (external.Project{}) {
			t.Fatalf("project = %+v, want zero", res.Project)
		}
		if res.Noted != "k-plain" || res.Displaced != "" {
			t.Fatalf("claimed = %+v", res)
		}
		assertStoredSessions(t, f.db, wantSessionRow{ID: 1, Name: "plain", Key: "k-plain", RegisteredAt: claimTestStart})
		assertDisplacedRows(t, f.db)
		if len(f.ext.findCalls()) != 0 || len(f.ext.addCloneCalls()) != 0 {
			t.Fatalf("external calls = finds %+v clones %+v, want none", f.ext.findCalls(), f.ext.addCloneCalls())
		}
		assertLastCall(t, f.svc, "k-plain", claimTestStart, true)
	})

	t.Run("create fresh session with takeover when name free", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		res, err := commitRegister(context.Background(), f.svc, "free", claim{Key: "k-free", Takeover: true})
		if err != nil {
			t.Fatalf("register: %v", err)
		}
		if res.Session != (Session{ID: 1, Name: "free", RegisteredAt: claimTestStart}) || res.Noted != "k-free" {
			t.Fatalf("claimed = %+v", res)
		}
		assertStoredSessions(t, f.db, wantSessionRow{ID: 1, Name: "free", Key: "k-free", RegisteredAt: claimTestStart})
		assertLastCall(t, f.svc, "k-free", claimTestStart, true)
	})

	t.Run("create displaced session removes old displaced key", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		other := insertSession(t, f.db, sessionSeed{name: "other", key: "other-key", registeredAt: claimSeedAt})
		insertDisplacedKey(t, f.db, "k-new", other, claimSeedAt)
		res, err := commitRegister(context.Background(), f.svc, "fresh-name", claim{Key: "k-new", Takeover: true})
		if err != nil {
			t.Fatalf("register: %v", err)
		}
		if res.Session != (Session{ID: 2, Name: "fresh-name", RegisteredAt: claimTestStart}) {
			t.Fatalf("session = %+v", res.Session)
		}
		if res.Noted != "k-new" || res.Displaced != "" {
			t.Fatalf("claimed = %+v", res)
		}
		assertStoredSessions(t, f.db,
			wantSessionRow{ID: 1, Name: "other", Key: "other-key", RegisteredAt: claimSeedAt},
			wantSessionRow{ID: 2, Name: "fresh-name", Key: "k-new", RegisteredAt: claimTestStart},
		)
		assertDisplacedRows(t, f.db)
		assertLastCall(t, f.svc, "k-new", claimTestStart, true)
	})

	t.Run("reconnect fresh key after 30 minutes offline", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		project := f.ext.addProject("acme/app")
		insertSession(t, f.db, sessionSeed{
			name: "engineer-1", key: "old-key", project: project.ID, directory: "/old/clone", registeredAt: claimSeedAt,
		})
		f.svc.noteCall("old-key")
		f.clock.Advance(30 * time.Minute)
		now := claimTestStart.Add(30 * time.Minute)
		res, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{
			Key: "new-key", Project: project.Name, Directory: "/work/new", Clone: "/clone/new",
		})
		if err != nil {
			t.Fatalf("register: %v", err)
		}
		if res.Session != (Session{ID: 1, Name: "engineer-1", Project: 1, Directory: "/work/new", RegisteredAt: now}) {
			t.Fatalf("session = %+v", res.Session)
		}
		if res.Project != project || res.Noted != "new-key" || res.Displaced != "old-key" {
			t.Fatalf("claimed = %+v", res)
		}
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "new-key", Project: 1, Directory: "/work/new", RegisteredAt: now,
		})
		assertDisplacedRows(t, f.db, displacedDBRow{Key: "old-key", SessionID: 1, At: now})
		assertLastCall(t, f.svc, "old-key", time.Time{}, false)
		assertLastCall(t, f.svc, "new-key", now, true)
		if clones := f.ext.addCloneCalls(); len(clones) != 1 || clones[0].ID != 1 || clones[0].Clone != "/clone/new" {
			t.Fatalf("AddClone calls = %+v", clones)
		}
	})

	t.Run("reconnect fresh key with no call record", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		insertSession(t, f.db, sessionSeed{name: "engineer-2", key: "old-key", directory: "/old", registeredAt: claimSeedAt})
		res, err := commitRegister(context.Background(), f.svc, "engineer-2", claim{Key: "new-key"})
		if err != nil {
			t.Fatalf("register: %v", err)
		}
		if res.Session != (Session{ID: 1, Name: "engineer-2", RegisteredAt: claimTestStart}) {
			t.Fatalf("session = %+v", res.Session)
		}
		if res.Noted != "new-key" || res.Displaced != "old-key" {
			t.Fatalf("claimed = %+v", res)
		}
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-2", Key: "new-key", RegisteredAt: claimTestStart,
		})
		assertDisplacedRows(t, f.db, displacedDBRow{Key: "old-key", SessionID: 1, At: claimTestStart})
		assertLastCall(t, f.svc, "old-key", time.Time{}, false)
		assertLastCall(t, f.svc, "new-key", claimTestStart, true)
	})

	t.Run("reconnect displaced key after 30 minutes offline", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		id := insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "old-key", registeredAt: claimSeedAt})
		insertDisplacedKey(t, f.db, "new-key", id, claimSeedAt)
		f.svc.noteCall("old-key")
		f.clock.Advance(30 * time.Minute)
		now := claimTestStart.Add(30 * time.Minute)
		res, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{Key: "new-key"})
		if err != nil {
			t.Fatalf("register: %v", err)
		}
		if res.Noted != "new-key" || res.Displaced != "old-key" || res.Session.ID != 1 || !res.Session.RegisteredAt.Equal(now) {
			t.Fatalf("claimed = %+v", res)
		}
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "new-key", RegisteredAt: now,
		})
		assertDisplacedRows(t, f.db, displacedDBRow{Key: "old-key", SessionID: 1, At: now})
		assertLastCall(t, f.svc, "old-key", time.Time{}, false)
		assertLastCall(t, f.svc, "new-key", now, true)
	})

	t.Run("reconnect displaced key with no call record", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		id := insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "old-key", registeredAt: claimSeedAt})
		insertDisplacedKey(t, f.db, "new-key", id, claimSeedAt)
		res, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{Key: "new-key"})
		if err != nil {
			t.Fatalf("register: %v", err)
		}
		if res.Noted != "new-key" || res.Displaced != "old-key" {
			t.Fatalf("claimed = %+v", res)
		}
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "new-key", RegisteredAt: claimTestStart,
		})
		assertDisplacedRows(t, f.db, displacedDBRow{Key: "old-key", SessionID: 1, At: claimTestStart})
		assertLastCall(t, f.svc, "old-key", time.Time{}, false)
		assertLastCall(t, f.svc, "new-key", claimTestStart, true)
	})

	for _, tc := range []struct {
		name      string
		displaced bool
	}{
		{name: "fresh key without takeover", displaced: false},
		{name: "displaced key without takeover", displaced: true},
	} {
		t.Run("online name rejected for "+tc.name, func(t *testing.T) {
			f := newClaimFixture(t, claimTestStart)
			id := insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "old-key", registeredAt: claimSeedAt})
			if tc.displaced {
				insertDisplacedKey(t, f.db, "new-key", id, claimSeedAt)
			}
			f.svc.noteCall("old-key")
			f.clock.Advance(10 * time.Minute)
			beforeDump := dbtest.Dump(t, f.db)
			beforeCalls := snapshotCalls(f.svc, "old-key", "new-key")
			res, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{
				Key: "new-key",
			})
			if res != (claimed{}) {
				t.Fatalf("claimed = %+v, want zero", res)
			}
			when := clock.Local(claimTestStart).Format(time.RFC3339)
			assertRejected(t, f, beforeDump, beforeCalls, err, apperr.NameInUse,
				[]string{"engineer-1", when, "takeover"}, nil)
			assertStoredSessions(t, f.db, wantSessionRow{
				ID: 1, Name: "engineer-1", Key: "old-key", RegisteredAt: claimSeedAt,
			})
			if tc.displaced {
				assertDisplacedRows(t, f.db, displacedDBRow{Key: "new-key", SessionID: 1, At: claimSeedAt})
			} else {
				assertDisplacedRows(t, f.db)
			}
			assertLastCall(t, f.svc, "old-key", claimTestStart, true)
			assertLastCall(t, f.svc, "new-key", time.Time{}, false)
		})
	}

	for _, displaced := range []bool{false, true} {
		t.Run("online name taken over with takeover true displaced="+boolName(displaced), func(t *testing.T) {
			f := newClaimFixture(t, claimTestStart)
			id := insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "old-key", registeredAt: claimSeedAt})
			if displaced {
				insertDisplacedKey(t, f.db, "new-key", id, claimSeedAt)
			}
			f.svc.noteCall("old-key")
			f.clock.Advance(10 * time.Minute)
			now := claimTestStart.Add(10 * time.Minute)
			res, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{Key: "new-key", Takeover: true})
			if err != nil {
				t.Fatalf("register: %v", err)
			}
			if res.Session.ID != 1 || res.Noted != "new-key" || res.Displaced != "old-key" || !res.Session.RegisteredAt.Equal(now) {
				t.Fatalf("claimed = %+v", res)
			}
			assertStoredSessions(t, f.db, wantSessionRow{
				ID: 1, Name: "engineer-1", Key: "new-key", RegisteredAt: now,
			})
			assertDisplacedRows(t, f.db, displacedDBRow{Key: "old-key", SessionID: 1, At: now})
			assertLastCall(t, f.svc, "old-key", time.Time{}, false)
			assertLastCall(t, f.svc, "new-key", now, true)
		})
	}

	t.Run("current key same name updates profile and keeps call time", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		first := f.ext.addProject("acme/app")
		second := f.ext.addProject("acme/other")
		insertSession(t, f.db, sessionSeed{
			name: "engineer-1", key: "cur-key", project: first.ID, directory: "/old", registeredAt: claimSeedAt,
		})
		f.svc.noteCall("cur-key")
		f.clock.Advance(10 * time.Minute)
		now := claimTestStart.Add(10 * time.Minute)
		res, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{
			Key: "cur-key", Project: second.Name, Directory: "/new", Clone: "/clone/new",
		})
		if err != nil {
			t.Fatalf("register: %v", err)
		}
		if res.Session != (Session{ID: 1, Name: "engineer-1", Project: 2, Directory: "/new", RegisteredAt: now}) {
			t.Fatalf("session = %+v", res.Session)
		}
		if res.Project != second || res.Noted != "" || res.Displaced != "" {
			t.Fatalf("claimed = %+v", res)
		}
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "cur-key", Project: 2, Directory: "/new", RegisteredAt: now,
		})
		assertDisplacedRows(t, f.db)
		if clones := f.ext.addCloneCalls(); len(clones) != 1 || clones[0].ID != 2 || clones[0].Clone != "/clone/new" {
			t.Fatalf("AddClone calls = %+v", clones)
		}
		assertLastCall(t, f.svc, "cur-key", claimTestStart, true)
	})

	t.Run("current key same name with takeover true succeeds", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "cur-key", registeredAt: claimSeedAt})
		f.svc.noteCall("cur-key")
		f.clock.Advance(10 * time.Minute)
		now := claimTestStart.Add(10 * time.Minute)
		res, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{Key: "cur-key", Takeover: true})
		if err != nil {
			t.Fatalf("register: %v", err)
		}
		if res.Noted != "" || res.Displaced != "" || !res.Session.RegisteredAt.Equal(now) {
			t.Fatalf("claimed = %+v", res)
		}
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "cur-key", RegisteredAt: now,
		})
		assertDisplacedRows(t, f.db)
		assertLastCall(t, f.svc, "cur-key", claimTestStart, true)
	})

	t.Run("current key same name without project clears project and directory", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		project := f.ext.addProject("acme/app")
		insertSession(t, f.db, sessionSeed{
			name: "engineer-1", key: "cur-key", project: project.ID, directory: "/old", registeredAt: claimSeedAt,
		})
		res, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{Key: "cur-key"})
		if err != nil {
			t.Fatalf("register: %v", err)
		}
		if res.Session != (Session{ID: 1, Name: "engineer-1", RegisteredAt: claimTestStart}) {
			t.Fatalf("session = %+v", res.Session)
		}
		if res.Project != (external.Project{}) || res.Noted != "" {
			t.Fatalf("claimed = %+v", res)
		}
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "cur-key", RegisteredAt: claimTestStart,
		})
		if len(f.ext.addCloneCalls()) != 0 {
			t.Fatalf("AddClone calls = %+v, want none", f.ext.addCloneCalls())
		}
		assertLastCall(t, f.svc, "cur-key", time.Time{}, false)
	})

	t.Run("current key different name without existing target", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		insertSession(t, f.db, sessionSeed{name: "my-name", key: "cur-key", registeredAt: claimSeedAt})
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "cur-key")
		_, err := commitRegister(context.Background(), f.svc, "unused", claim{Key: "cur-key"})
		assertRejected(t, f, beforeDump, beforeCalls, err, apperr.AlreadyRegistered,
			[]string{"my-name", "session.rename"}, nil)
		assertStoredSessions(t, f.db, wantSessionRow{ID: 1, Name: "my-name", Key: "cur-key", RegisteredAt: claimSeedAt})
	})

	t.Run("current key different name rejected without taking over target", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		insertSession(t, f.db, sessionSeed{name: "my-name", key: "cur-key", registeredAt: claimSeedAt})
		insertSession(t, f.db, sessionSeed{name: "other-name", key: "other-key", registeredAt: claimSeedAt})
		f.svc.noteCall("other-key")
		f.clock.Advance(10 * time.Minute)
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "cur-key", "other-key")
		_, err := commitRegister(context.Background(), f.svc, "other-name", claim{Key: "cur-key", Takeover: true})
		assertRejected(t, f, beforeDump, beforeCalls, err, apperr.AlreadyRegistered,
			[]string{"my-name", "session.rename"}, nil)
		assertStoredSessions(t, f.db,
			wantSessionRow{ID: 1, Name: "my-name", Key: "cur-key", RegisteredAt: claimSeedAt},
			wantSessionRow{ID: 2, Name: "other-name", Key: "other-key", RegisteredAt: claimSeedAt},
		)
		assertDisplacedRows(t, f.db)
		assertLastCall(t, f.svc, "other-key", claimTestStart, true)
	})

	t.Run("case different name creates separate session", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		id := insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "old-key", registeredAt: claimSeedAt})
		insertDisplacedKey(t, f.db, "other-old-key", id, claimSeedAt)
		res, err := commitRegister(context.Background(), f.svc, "Engineer-1", claim{Key: "new-key"})
		if err != nil {
			t.Fatalf("register: %v", err)
		}
		if res.Session != (Session{ID: 2, Name: "Engineer-1", RegisteredAt: claimTestStart}) {
			t.Fatalf("session = %+v", res.Session)
		}
		if res.Noted != "new-key" || res.Displaced != "" {
			t.Fatalf("claimed = %+v", res)
		}
		assertStoredSessions(t, f.db,
			wantSessionRow{ID: 1, Name: "engineer-1", Key: "old-key", RegisteredAt: claimSeedAt},
			wantSessionRow{ID: 2, Name: "Engineer-1", Key: "new-key", RegisteredAt: claimTestStart},
		)
		assertDisplacedRows(t, f.db, displacedDBRow{Key: "other-old-key", SessionID: id, At: claimSeedAt})
		assertLastCall(t, f.svc, "old-key", time.Time{}, false)
		assertLastCall(t, f.svc, "new-key", claimTestStart, true)
	})

	t.Run("current key differently cased name rejected", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "cur-key", registeredAt: claimSeedAt})
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "cur-key")
		_, err := commitRegister(context.Background(), f.svc, "Engineer-1", claim{Key: "cur-key"})
		assertRejected(t, f, beforeDump, beforeCalls, err, apperr.AlreadyRegistered,
			[]string{"engineer-1", "session.rename"}, nil)
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "cur-key", RegisteredAt: claimSeedAt,
		})
	})
}

func boolName(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

// TestRegisterProjectChecks checks project lookup ordering and previous-project comparisons during registration.
func TestRegisterProjectChecks(t *testing.T) {
	t.Parallel()

	t.Run("online target in another project rejects takeover", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		first := f.ext.addProject("acme/app")
		second := f.ext.addProject("acme/other")
		insertSession(t, f.db, sessionSeed{
			name: "engineer-1", key: "old-key", project: second.ID, registeredAt: claimSeedAt,
		})
		f.svc.noteCall("old-key")
		f.clock.Advance(10 * time.Minute)
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "old-key", "new-key")
		_, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{
			Key: "new-key", Project: first.Name, Directory: "/work", Clone: "/clone", Takeover: true,
		})
		assertRejected(t, f, beforeDump, beforeCalls, err, apperr.ProjectMismatch,
			[]string{"engineer-1", second.Name, first.Name}, nil)
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "old-key", Project: second.ID, RegisteredAt: claimSeedAt,
		})
		assertLastCall(t, f.svc, "old-key", claimTestStart, true)
	})

	t.Run("current key registering another project's name rejects", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		first := f.ext.addProject("acme/app")
		second := f.ext.addProject("acme/other")
		insertSession(t, f.db, sessionSeed{
			name: "my-name", key: "cur-key", project: first.ID, registeredAt: claimSeedAt,
		})
		insertSession(t, f.db, sessionSeed{
			name: "other-name", key: "other-key", project: second.ID, registeredAt: claimSeedAt,
		})
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "cur-key", "other-key")
		_, err := commitRegister(context.Background(), f.svc, "other-name", claim{
			Key: "cur-key", Project: first.Name, Directory: "/work", Clone: "/clone",
		})
		assertRejected(t, f, beforeDump, beforeCalls, err, apperr.ProjectMismatch,
			[]string{"other-name", second.Name, first.Name}, nil)
		assertLastCall(t, f.svc, "cur-key", time.Time{}, false)
		assertLastCall(t, f.svc, "other-key", time.Time{}, false)
	})

	t.Run("previous session without project differs from a named project", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		project := f.ext.addProject("acme/app")
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "old-key", registeredAt: claimSeedAt})
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "old-key", "new-key")
		_, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{
			Key: "new-key", Project: project.Name, Directory: "/work", Clone: "/clone",
		})
		assertRejected(t, f, beforeDump, beforeCalls, err, apperr.ProjectMismatch,
			[]string{"engineer-1", "no project", project.Name}, nil)
	})

	t.Run("named project differs from previous session without project", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		project := f.ext.addProject("acme/app")
		insertSession(t, f.db, sessionSeed{
			name: "engineer-1", key: "old-key", project: project.ID, registeredAt: claimSeedAt,
		})
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "old-key", "new-key")
		_, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{Key: "new-key"})
		assertRejected(t, f, beforeDump, beforeCalls, err, apperr.ProjectMismatch,
			[]string{"engineer-1", project.Name, "no project was given this time"}, nil)
	})

	t.Run("Find error is returned unchanged before other checks", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "old-key", registeredAt: claimSeedAt})
		f.svc.noteCall("old-key")
		f.clock.Advance(10 * time.Minute)
		sentinel := apperr.New(apperr.UnknownProject, "project is not registered")
		f.ext.setFindErr(sentinel)
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "old-key", "new-key")
		_, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{
			Key: "new-key", Project: "acme/missing", Directory: "/work", Clone: "/clone",
		})
		if err != sentinel { //nolint:errorlint // The contract requires the original error object unchanged.
			t.Fatalf("register error = %v, want sentinel unchanged", err)
		}
		if after := dbtest.Dump(t, f.db); after != beforeDump {
			t.Fatalf("database changed on Find error")
		}
		assertCallSnapshot(t, f.svc, beforeCalls)
	})

	t.Run("current key same name skips previous project check", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		first := f.ext.addProject("acme/app")
		second := f.ext.addProject("acme/other")
		insertSession(t, f.db, sessionSeed{
			name: "engineer-1", key: "cur-key", project: first.ID, registeredAt: claimSeedAt,
		})
		res, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{
			Key: "cur-key", Project: second.Name, Directory: "/new", Clone: "/clone/new",
		})
		if err != nil {
			t.Fatalf("register: %v", err)
		}
		if res.Session.Project != second.ID {
			t.Fatalf("project = %d, want %d", res.Session.Project, second.ID)
		}
	})
}

// TestPeersAddressWriteRegisterRules checks peers_address writes and preservation
// across every successful registration path and failure path.
func TestPeersAddressWriteRegisterRules(t *testing.T) {
	t.Parallel()

	const (
		oldAddress = "old@alias#old"
		newAddress = "new@alias#new"
	)

	t.Run("fresh create saves reported address", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		res, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{
			Key: "k-new", PeersAddress: newAddress,
		})
		if err != nil {
			t.Fatalf("register: %v", err)
		}
		if res.Session != (Session{ID: 1, Name: "engineer-1", RegisteredAt: claimTestStart, PeersAddress: newAddress}) {
			t.Fatalf("session = %+v", res.Session)
		}
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "k-new", RegisteredAt: claimTestStart, PeersAddress: newAddress,
		})
	})

	t.Run("fresh create without address stores NULL", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		res, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{Key: "k-new"})
		if err != nil {
			t.Fatalf("register: %v", err)
		}
		if res.Session != (Session{ID: 1, Name: "engineer-1", RegisteredAt: claimTestStart}) {
			t.Fatalf("session = %+v", res.Session)
		}
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "k-new", RegisteredAt: claimTestStart,
		})
	})

	t.Run("fresh reconnect saves reported address", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		id := insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "old-key", registeredAt: claimSeedAt})
		updateSessionPeersAddress(t, f.db, id, oldAddress)
		res, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{
			Key: "new-key", PeersAddress: newAddress,
		})
		if err != nil {
			t.Fatalf("register: %v", err)
		}
		if res.Session.PeersAddress != newAddress {
			t.Fatalf("session peers address = %q, want %q", res.Session.PeersAddress, newAddress)
		}
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "new-key", RegisteredAt: claimTestStart, PeersAddress: newAddress,
		})
	})

	t.Run("fresh reconnect without address clears stored address", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		id := insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "old-key", registeredAt: claimSeedAt})
		updateSessionPeersAddress(t, f.db, id, oldAddress)
		res, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{Key: "new-key"})
		if err != nil {
			t.Fatalf("register: %v", err)
		}
		if res.Session.PeersAddress != "" {
			t.Fatalf("session peers address = %q, want empty", res.Session.PeersAddress)
		}
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "new-key", RegisteredAt: claimTestStart,
		})
	})

	for _, tc := range []struct {
		name      string
		reported  string
		wantStore string
	}{
		{name: "displaced reconnect saves reported address", reported: newAddress, wantStore: newAddress},
		{name: "displaced reconnect without address clears stored address", reported: "", wantStore: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newClaimFixture(t, claimTestStart)
			id := insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "old-key", registeredAt: claimSeedAt})
			updateSessionPeersAddress(t, f.db, id, oldAddress)
			insertDisplacedKey(t, f.db, "new-key", id, claimSeedAt)
			res, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{
				Key: "new-key", PeersAddress: tc.reported,
			})
			if err != nil {
				t.Fatalf("register: %v", err)
			}
			if res.Session.PeersAddress != tc.wantStore {
				t.Fatalf("session peers address = %q, want %q", res.Session.PeersAddress, tc.wantStore)
			}
			assertStoredSessions(t, f.db, wantSessionRow{
				ID: 1, Name: "engineer-1", Key: "new-key", RegisteredAt: claimTestStart, PeersAddress: tc.wantStore,
			})
			assertDisplacedRows(t, f.db, displacedDBRow{Key: "old-key", SessionID: 1, At: claimTestStart})
		})
	}

	t.Run("current key own name overwrites reported address and updates profile", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		first := f.ext.addProject("acme/app")
		second := f.ext.addProject("acme/other")
		id := insertSession(t, f.db, sessionSeed{
			name: "engineer-1", key: "cur-key", project: first.ID, directory: "/old", registeredAt: claimSeedAt,
		})
		updateSessionPeersAddress(t, f.db, id, oldAddress)
		f.svc.noteCall("cur-key")
		f.clock.Advance(10 * time.Minute)
		now := claimTestStart.Add(10 * time.Minute)
		res, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{
			Key: "cur-key", Project: second.Name, Directory: "/new", Clone: "/clone/new", PeersAddress: newAddress,
		})
		if err != nil {
			t.Fatalf("register: %v", err)
		}
		if res.Session != (Session{
			ID: 1, Name: "engineer-1", Project: second.ID, Directory: "/new", RegisteredAt: now, PeersAddress: newAddress,
		}) {
			t.Fatalf("session = %+v", res.Session)
		}
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "cur-key", Project: second.ID, Directory: "/new", RegisteredAt: now, PeersAddress: newAddress,
		})
	})

	t.Run("current key own name without address preserves address and updates profile", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		first := f.ext.addProject("acme/app")
		second := f.ext.addProject("acme/other")
		id := insertSession(t, f.db, sessionSeed{
			name: "engineer-1", key: "cur-key", project: first.ID, directory: "/old", registeredAt: claimSeedAt,
		})
		updateSessionPeersAddress(t, f.db, id, oldAddress)
		f.svc.noteCall("cur-key")
		f.clock.Advance(10 * time.Minute)
		now := claimTestStart.Add(10 * time.Minute)
		res, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{
			Key: "cur-key", Project: second.Name, Directory: "/new", Clone: "/clone/new",
		})
		if err != nil {
			t.Fatalf("register: %v", err)
		}
		if res.Session != (Session{
			ID: 1, Name: "engineer-1", Project: second.ID, Directory: "/new", RegisteredAt: now, PeersAddress: oldAddress,
		}) {
			t.Fatalf("session = %+v", res.Session)
		}
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "cur-key", Project: second.ID, Directory: "/new", RegisteredAt: now, PeersAddress: oldAddress,
		})
	})

	t.Run("invalid argument preserves address", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		id := insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "cur-key", registeredAt: claimSeedAt})
		updateSessionPeersAddress(t, f.db, id, oldAddress)
		ctx, _ := withCall(context.Background(), "cur-key")
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "cur-key")
		_, err := f.svc.handleRegister(ctx, sessionRegisterRequest{Name: "engineer-1", PeersAddress: "secret\naddress"})
		assertRejected(t, f, beforeDump, beforeCalls, err, apperr.InvalidArgument,
			[]string{"peers_address"}, []string{"secret"})
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "cur-key", RegisteredAt: claimSeedAt, PeersAddress: oldAddress,
		})
	})

	t.Run("name in use preserves address", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		id := insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "old-key", registeredAt: claimSeedAt})
		updateSessionPeersAddress(t, f.db, id, oldAddress)
		f.svc.noteCall("old-key")
		f.clock.Advance(10 * time.Minute)
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "old-key", "new-key")
		_, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{
			Key: "new-key", PeersAddress: newAddress,
		})
		assertRejected(t, f, beforeDump, beforeCalls, err, apperr.NameInUse,
			[]string{"engineer-1"}, nil)
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "old-key", RegisteredAt: claimSeedAt, PeersAddress: oldAddress,
		})
	})

	t.Run("already registered preserves address", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		id := insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "cur-key", registeredAt: claimSeedAt})
		updateSessionPeersAddress(t, f.db, id, oldAddress)
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "cur-key")
		_, err := commitRegister(context.Background(), f.svc, "engineer-9", claim{
			Key: "cur-key", PeersAddress: newAddress,
		})
		assertRejected(t, f, beforeDump, beforeCalls, err, apperr.AlreadyRegistered,
			[]string{"engineer-1"}, nil)
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "cur-key", RegisteredAt: claimSeedAt, PeersAddress: oldAddress,
		})
	})

	t.Run("project mismatch preserves address", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		first := f.ext.addProject("acme/app")
		second := f.ext.addProject("acme/other")
		id := insertSession(t, f.db, sessionSeed{
			name: "engineer-1", key: "old-key", project: second.ID, registeredAt: claimSeedAt,
		})
		updateSessionPeersAddress(t, f.db, id, oldAddress)
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "old-key", "new-key")
		_, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{
			Key: "new-key", Project: first.Name, Directory: "/work", Clone: "/clone", PeersAddress: newAddress,
		})
		assertRejected(t, f, beforeDump, beforeCalls, err, apperr.ProjectMismatch,
			[]string{"engineer-1", second.Name, first.Name}, nil)
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "old-key", Project: second.ID, RegisteredAt: claimSeedAt, PeersAddress: oldAddress,
		})
	})

	t.Run("unknown project preserves address", func(t *testing.T) {
		f := newClaimFixture(t, claimTestStart)
		id := insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "cur-key", registeredAt: claimSeedAt})
		updateSessionPeersAddress(t, f.db, id, oldAddress)
		beforeDump := dbtest.Dump(t, f.db)
		beforeCalls := snapshotCalls(f.svc, "cur-key", "new-key")
		_, err := commitRegister(context.Background(), f.svc, "fresh-name", claim{
			Key: "new-key", Project: "acme/missing", Directory: "/work", Clone: "/clone", PeersAddress: newAddress,
		})
		assertRejected(t, f, beforeDump, beforeCalls, err, apperr.UnknownProject,
			[]string{"not registered"}, nil)
		assertStoredSessions(t, f.db, wantSessionRow{
			ID: 1, Name: "engineer-1", Key: "cur-key", RegisteredAt: claimSeedAt, PeersAddress: oldAddress,
		})
	})
}

var (
	retiredClaimAt   = claimSeedAt.Add(30 * time.Minute)
	retiredNameParts = []string{`"engineer-1"`, "has been retired", "not even with takeover true"}
	retiredKeyParts  = []string{
		`"engineer-1"`, "retired at " + clock.Local(retiredClaimAt).Format(time.RFC3339),
		`handed over to the session now named "engineer-2"`,
	}
	retiredClaimKeys = []string{"k-new", "older-key-1", "key-1", "key-2", "retired:1"}
)

func newRetiredClaimFixture(t *testing.T) *serviceFixture {
	t.Helper()
	f := newClaimFixture(t, claimTestStart)
	retired := insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "key-1", registeredAt: claimSeedAt})
	successor := insertSession(t, f.db, sessionSeed{name: "engineer-2", key: "key-2", registeredAt: claimSeedAt})
	insertDisplacedKey(t, f.db, "older-key-1", retired, claimSeedAt)
	retireSessionRow(t, f.db, retireSeed{
		id: retired, by: successor, to: successor, at: retiredClaimAt, placeholder: "retired:1",
	})
	f.svc.noteCall("key-1")
	f.svc.noteCall("key-2")
	return f
}

// TestRegisterRetiredName checks that a retired record's name cannot be registered again with or without
// takeover, and that no key of a retired record can register any name.
func TestRegisterRetiredName(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		key      string
		takeover bool
	}{
		{name: "fresh key without takeover", key: "k-new"},
		{name: "fresh key with takeover", key: "k-new", takeover: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newRetiredClaimFixture(t)
			beforeDump := dbtest.Dump(t, f.db)
			beforeCalls := snapshotCalls(f.svc, retiredClaimKeys...)
			_, err := commitRegister(context.Background(), f.svc, "engineer-1", claim{Key: tc.key, Takeover: tc.takeover})
			assertRejected(t, f, beforeDump, beforeCalls, err, apperr.NameInUse, retiredNameParts,
				[]string{"last made a successful call"})
		})
	}

	for _, tc := range []struct {
		name     string
		register string
		key      string
	}{
		{name: "retired record's own former key with takeover", register: "engineer-1", key: "key-1"},
		{name: "retired record's former key", register: "engineer-5", key: "key-1"},
		{name: "retired record's older key", register: "engineer-5", key: "older-key-1"},
		{name: "placeholder key", register: "engineer-5", key: "retired:1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newRetiredClaimFixture(t)
			beforeDump := dbtest.Dump(t, f.db)
			beforeCalls := snapshotCalls(f.svc, retiredClaimKeys...)
			_, err := commitRegister(context.Background(), f.svc, tc.register, claim{Key: tc.key, Takeover: true})
			assertRejected(t, f, beforeDump, beforeCalls, err, apperr.TakenOver, retiredKeyParts,
				[]string{"has been retired"})
		})
	}
}
