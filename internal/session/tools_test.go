package session

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

func assertDumpUnchanged(t *testing.T, f *serviceFixture, before string) {
	t.Helper()
	if after := dbtest.Dump(t, f.db); after != before {
		t.Fatalf("database changed after a rejected call:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

func assertNotedEmpty(t *testing.T, c *call) {
	t.Helper()
	if name, project := c.noted(); name != "" || project != "" {
		t.Fatalf("call record = (%q, %q), want empty", name, project)
	}
}

func assertNoLocateCalls(t *testing.T, f *serviceFixture) {
	t.Helper()
	f.ext.mu.Lock()
	locates := len(f.ext.locates)
	f.ext.mu.Unlock()
	if locates != 0 {
		t.Fatalf("Locate calls = %d, want 0", locates)
	}
}

// TestToolsMissingKeyPrecedesValidation checks that an empty identifier returns
// no-session-key before validating arguments or touching the database or external.
func TestToolsMissingKeyPrecedesValidation(t *testing.T) {
	t.Parallel()
	f := newServiceFixture(t)
	before := dbtest.Dump(t, f.db)

	cases := []struct {
		name string
		run  func() (*call, error)
	}{
		{
			name: "register without call context",
			run: func() (*call, error) {
				_, err := f.svc.handleRegister(context.Background(), sessionRegisterRequest{Name: ""})
				return callFrom(context.Background()), err
			},
		},
		{
			name: "register with empty key",
			run: func() (*call, error) {
				ctx, c := withCall(context.Background(), "")
				_, err := f.svc.handleRegister(ctx, sessionRegisterRequest{Name: "", Directory: "/only", PeersAddress: "bad\naddress"})
				return c, err
			},
		},
		{
			name: "rename without call context",
			run: func() (*call, error) {
				_, err := f.svc.handleRename(context.Background(), sessionRenameRequest{To: "", Takeover: true})
				return callFrom(context.Background()), err
			},
		},
		{
			name: "rename with empty key",
			run: func() (*call, error) {
				ctx, c := withCall(context.Background(), "")
				_, err := f.svc.handleRename(ctx, sessionRenameRequest{To: "new", Directory: "/only", PeersAddress: strings.Repeat("x", 1025)})
				return c, err
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, err := tc.run()
			requireAppError(t, err, apperr.NoSessionKey, "session has no identifier; start it with the startup script")
			assertNotedEmpty(t, c)
		})
	}
	assertDumpUnchanged(t, f, before)
	assertNoLocateCalls(t, f)
	if finds := f.ext.findCalls(); len(finds) != 0 {
		t.Fatalf("Find calls = %d, want 0", len(finds))
	}
}

// TestToolsRegisterRejectsInvalidArguments checks that invalid arguments are
// refused with the offending field named and the database stays unchanged.
func TestToolsRegisterRejectsInvalidArguments(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		in        sessionRegisterRequest
		details   []string
		forbidden []string
	}{
		{
			name:    "empty name",
			in:      sessionRegisterRequest{Name: "", Directory: "/repos/app"},
			details: []string{"name"},
		},
		{
			name:    "directory without project",
			in:      sessionRegisterRequest{Name: "engineer-1", Directory: "/repos/app"},
			details: []string{"project is missing"},
		},
		{
			name:    "project without directory",
			in:      sessionRegisterRequest{Name: "engineer-1", Project: "acme/app"},
			details: []string{"directory is missing"},
		},
		{
			name:    "both name and pairing invalid reports name",
			in:      sessionRegisterRequest{Name: "", Project: "acme/app"},
			details: []string{"name"},
		},
		{
			name:      "peers_address over 1024 bytes",
			in:        sessionRegisterRequest{Name: "engineer-1", PeersAddress: "SECRET-PEERS-LONG-" + strings.Repeat("x", 1025)},
			details:   []string{"peers_address"},
			forbidden: []string{"SECRET-PEERS-LONG-"},
		},
		{
			name:      "peers_address newline",
			in:        sessionRegisterRequest{Name: "engineer-1", PeersAddress: "SECRET-PEERS-NL\naddress"},
			details:   []string{"peers_address"},
			forbidden: []string{"SECRET-PEERS-NL"},
		},
		{
			name:      "peers_address NUL",
			in:        sessionRegisterRequest{Name: "engineer-1", PeersAddress: "SECRET-PEERS-NUL\x00address"},
			details:   []string{"peers_address"},
			forbidden: []string{"SECRET-PEERS-NUL"},
		},
		{
			name:      "peers_address DEL",
			in:        sessionRegisterRequest{Name: "engineer-1", PeersAddress: "SECRET-PEERS-DEL\x7faddress"},
			details:   []string{"peers_address"},
			forbidden: []string{"SECRET-PEERS-DEL"},
		},
		{
			name:      "peers_address unicode control",
			in:        sessionRegisterRequest{Name: "engineer-1", PeersAddress: "SECRET-PEERS-NEL\u0085address"},
			details:   []string{"peers_address"},
			forbidden: []string{"SECRET-PEERS-NEL"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newServiceFixture(t)
			insertSession(t, f.db, sessionSeed{name: "seed", key: "seed-key"})
			f.ext.locateClone = "/clones/app"
			f.ext.locateName = "acme/app"
			before := dbtest.Dump(t, f.db)

			ctx, c := withCall(context.Background(), "fresh-key")
			out, err := f.svc.handleRegister(ctx, tc.in)
			appErr := requireAppError(t, err, apperr.InvalidArgument, tc.details...)
			for _, forbidden := range tc.forbidden {
				if strings.Contains(appErr.Detail, forbidden) {
					t.Fatalf("detail %q echoes the rejected peers_address", appErr.Detail)
				}
			}
			if out.Name != "" || out.Project != nil || out.Directory != nil || out.PeersTopic != nil {
				t.Fatalf("response = %+v, want zero", out)
			}
			assertNotedEmpty(t, c)
			assertDumpUnchanged(t, f, before)
			assertNoLocateCalls(t, f)
			if finds := f.ext.findCalls(); len(finds) != 0 {
				t.Fatalf("Find calls = %d, want 0", len(finds))
			}
		})
	}
}

// TestToolsRenameRejectsInvalidArguments checks that invalid arguments are
// refused with the offending field named and the database stays unchanged.
func TestToolsRenameRejectsInvalidArguments(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		in        sessionRenameRequest
		details   []string
		forbidden []string
	}{
		{
			name:    "empty to",
			in:      sessionRenameRequest{To: "", From: "engineer-1"},
			details: []string{"to cannot be empty"},
		},
		{
			name:    "directory without project",
			in:      sessionRenameRequest{To: "engineer-2", From: "engineer-1", Directory: "/repos/app"},
			details: []string{"project is missing"},
		},
		{
			name:    "project without directory",
			in:      sessionRenameRequest{To: "engineer-2", From: "engineer-1", Project: "acme/app"},
			details: []string{"directory is missing"},
		},
		{
			name:    "directory and project without from",
			in:      sessionRenameRequest{To: "engineer-2", Directory: "/repos/app", Project: "acme/app"},
			details: []string{"from", "directory", "project"},
		},
		{
			name:    "directory without from",
			in:      sessionRenameRequest{To: "engineer-2", Directory: "/repos/app"},
			details: []string{"from", "directory"},
		},
		{
			name:    "project without from",
			in:      sessionRenameRequest{To: "engineer-2", Project: "acme/app"},
			details: []string{"from", "project"},
		},
		{
			name:    "takeover without from",
			in:      sessionRenameRequest{To: "engineer-2", Takeover: true},
			details: []string{"from", "takeover"},
		},
		{
			name:      "peers_address over 1024 bytes",
			in:        sessionRenameRequest{To: "engineer-2", PeersAddress: "SECRET-PEERS-LONG-" + strings.Repeat("x", 1025)},
			details:   []string{"peers_address"},
			forbidden: []string{"SECRET-PEERS-LONG-"},
		},
		{
			name:      "peers_address newline without from",
			in:        sessionRenameRequest{To: "engineer-2", PeersAddress: "SECRET-PEERS-NL\naddress"},
			details:   []string{"peers_address"},
			forbidden: []string{"SECRET-PEERS-NL", "from"},
		},
		{
			name:      "peers_address NUL without from",
			in:        sessionRenameRequest{To: "engineer-2", PeersAddress: "SECRET-PEERS-NUL\x00address"},
			details:   []string{"peers_address"},
			forbidden: []string{"SECRET-PEERS-NUL"},
		},
		{
			name:      "peers_address DEL",
			in:        sessionRenameRequest{To: "engineer-2", From: "engineer-1", PeersAddress: "SECRET-PEERS-DEL\x7faddress"},
			details:   []string{"peers_address"},
			forbidden: []string{"SECRET-PEERS-DEL"},
		},
		{
			name:      "peers_address unicode control",
			in:        sessionRenameRequest{To: "engineer-2", From: "engineer-1", PeersAddress: "SECRET-PEERS-NEL\u0085address"},
			details:   []string{"peers_address"},
			forbidden: []string{"SECRET-PEERS-NEL"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newServiceFixture(t)
			project := f.ext.addProject("acme/app")
			at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
			insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "key-1", project: project.ID, registeredAt: at})
			f.ext.locateClone = "/clones/app"
			f.ext.locateName = "acme/app"
			before := dbtest.Dump(t, f.db)

			ctx, c := withCall(context.Background(), "key-1")
			out, err := f.svc.handleRename(ctx, tc.in)
			appErr := requireAppError(t, err, apperr.InvalidArgument, tc.details...)
			for _, forbidden := range tc.forbidden {
				if strings.Contains(appErr.Detail, forbidden) {
					t.Fatalf("detail %q echoes the rejected peers_address", appErr.Detail)
				}
			}
			if out.Name != "" || out.Project != nil || out.Directory != nil || out.PeersTopic != nil {
				t.Fatalf("response = %+v, want zero", out)
			}
			assertNotedEmpty(t, c)
			assertDumpUnchanged(t, f, before)
			assertNoLocateCalls(t, f)
			if finds := f.ext.findCalls(); len(finds) != 0 {
				t.Fatalf("Find calls = %d, want 0", len(finds))
			}
		})
	}
}

// TestToolsLocateErrorReturnedAsIs checks that an external.Locate error is
// returned unchanged before any transaction or database write.
func TestToolsLocateErrorReturnedAsIs(t *testing.T) {
	t.Parallel()
	f := newServiceFixture(t)
	project := f.ext.addProject("acme/app")
	at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	insertSession(t, f.db, sessionSeed{name: "old", key: "old-key", project: project.ID, registeredAt: at})
	sentinel := errors.New("locate failed")
	f.ext.locateErr = sentinel
	before := dbtest.Dump(t, f.db)

	t.Run("register", func(t *testing.T) {
		ctx, c := withCall(context.Background(), "fresh-key")
		out, err := f.svc.handleRegister(ctx, sessionRegisterRequest{
			Name: "engineer-1", Directory: "/repos/app", Project: "acme/app",
		})
		if err != sentinel { //nolint:errorlint // The contract requires the original error object unchanged.
			t.Fatalf("register error = %v, want sentinel unchanged", err)
		}
		if out.Name != "" || out.Project != nil || out.Directory != nil {
			t.Fatalf("response = %+v, want zero", out)
		}
		assertNotedEmpty(t, c)
	})
	t.Run("rename with from", func(t *testing.T) {
		ctx, c := withCall(context.Background(), "fresh-key")
		out, err := f.svc.handleRename(ctx, sessionRenameRequest{
			To: "renamed", From: "old", Directory: "/repos/app", Project: "acme/app",
		})
		if err != sentinel { //nolint:errorlint // The contract requires the original error object unchanged.
			t.Fatalf("rename error = %v, want sentinel unchanged", err)
		}
		if out.Name != "" || out.Project != nil || out.Directory != nil {
			t.Fatalf("response = %+v, want zero", out)
		}
		assertNotedEmpty(t, c)
	})
	assertDumpUnchanged(t, f, before)
	if finds := f.ext.findCalls(); len(finds) != 0 {
		t.Fatalf("Find calls = %d, want 0", len(finds))
	}
	f.ext.mu.Lock()
	locates := append([]fakeLocateCall(nil), f.ext.locates...)
	f.ext.mu.Unlock()
	if len(locates) != 2 {
		t.Fatalf("Locate calls = %d, want 2", len(locates))
	}
	for _, locate := range locates {
		if locate.Dir != "/repos/app" {
			t.Fatalf("Locate dir = %q, want /repos/app", locate.Dir)
		}
	}
}

// TestToolsLocateAppErrorReturnedAsIs checks that an apperr.Error from Locate
// keeps its code, detail and identity.
func TestToolsLocateAppErrorReturnedAsIs(t *testing.T) {
	t.Parallel()
	f := newServiceFixture(t)
	f.ext.addProject("acme/app")
	locateErr := apperr.New(apperr.ExternalUnavailable, "cannot read directory")
	f.ext.locateErr = locateErr
	before := dbtest.Dump(t, f.db)

	ctx, c := withCall(context.Background(), "fresh-key")
	_, err := f.svc.handleRegister(ctx, sessionRegisterRequest{
		Name: "engineer-1", Directory: "/repos/app", Project: "acme/app",
	})
	var got *apperr.Error
	if !errors.As(err, &got) || got != locateErr {
		t.Fatalf("handleRegister error = %v, want the Locate *apperr.Error unchanged", err)
	}
	if got.Code != apperr.ExternalUnavailable || got.Detail != "cannot read directory" {
		t.Fatalf("error = (%q, %q), want external-unavailable and original detail", got.Code, got.Detail)
	}
	assertNotedEmpty(t, c)
	assertDumpUnchanged(t, f, before)
}

// TestToolsProjectMismatch checks the case-insensitive comparison and the
// project-mismatch detail naming both the located project and the argument.
func TestToolsProjectMismatch(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		call func(f *serviceFixture, ctx context.Context) error
	}{
		{
			name: "register",
			call: func(f *serviceFixture, ctx context.Context) error {
				_, err := f.svc.handleRegister(ctx, sessionRegisterRequest{
					Name: "engineer-1", Directory: "/repos/app", Project: "Other/Repo",
				})
				return err
			},
		},
		{
			name: "rename with from",
			call: func(f *serviceFixture, ctx context.Context) error {
				_, err := f.svc.handleRename(ctx, sessionRenameRequest{
					To: "renamed", From: "old", Directory: "/repos/app", Project: "Other/Repo",
				})
				return err
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newServiceFixture(t)
			project := f.ext.addProject("Acme/App")
			f.ext.addProject("Other/Repo")
			at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
			insertSession(t, f.db, sessionSeed{name: "old", key: "old-key", project: project.ID, registeredAt: at})
			f.ext.locateClone = "/clones/app"
			f.ext.locateName = "Acme/App"
			before := dbtest.Dump(t, f.db)

			ctx, c := withCall(context.Background(), "fresh-key")
			err := tc.call(f, ctx)
			requireAppError(t, err, apperr.ProjectMismatch, "Acme/App", "Other/Repo")
			assertNotedEmpty(t, c)
			assertDumpUnchanged(t, f, before)
			if finds := f.ext.findCalls(); len(finds) != 0 {
				t.Fatalf("Find calls = %d, want 0", len(finds))
			}
		})
	}
}

// TestToolsProjectCaseInsensitive checks that a differently cased project
// argument succeeds and returns and notes the GitHub spelling for both tools.
func TestToolsProjectCaseInsensitive(t *testing.T) {
	t.Parallel()

	t.Run("register", func(t *testing.T) {
		f := newServiceFixture(t)
		project := f.ext.addProject("Acme/App")
		f.ext.locateClone = "/clones/app"
		f.ext.locateName = "acme/app"

		ctx, c := withCall(context.Background(), "fresh-key")
		out, err := f.svc.handleRegister(ctx, sessionRegisterRequest{
			Name: "engineer-1", Directory: "/repos/app/sub", Project: "ACME/APP",
		})
		if err != nil {
			t.Fatalf("handleRegister: %v", err)
		}
		assertCaseInsensitiveSession(t, f, out, c, project, "/repos/app/sub", "engineer-1")
	})

	t.Run("rename with from", func(t *testing.T) {
		f := newServiceFixture(t)
		project := f.ext.addProject("Acme/App")
		f.ext.locateClone = "/clones/app"
		f.ext.locateName = "acme/app"
		at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "old-key", project: project.ID, registeredAt: at})

		ctx, c := withCall(context.Background(), "fresh-key")
		out, err := f.svc.handleRename(ctx, sessionRenameRequest{
			To: "engineer-9", From: "engineer-1", Directory: "/repos/app/sub", Project: "ACME/APP",
		})
		if err != nil {
			t.Fatalf("handleRename: %v", err)
		}
		assertCaseInsensitiveSession(t, f, out, c, project, "/repos/app/sub", "engineer-9")
	})
}

func assertCaseInsensitiveSession(
	t *testing.T,
	f *serviceFixture,
	out sessionResponse,
	c *call,
	project external.Project,
	wantDirectory, wantName string,
) {
	t.Helper()
	if out.Name != wantName {
		t.Fatalf("name = %q, want %q", out.Name, wantName)
	}
	if out.Project == nil || *out.Project != "Acme/App" {
		t.Fatalf("project = %v, want Acme/App", out.Project)
	}
	if out.Directory == nil || *out.Directory != wantDirectory {
		t.Fatalf("directory = %v, want %s", out.Directory, wantDirectory)
	}
	if name, proj := c.noted(); name != wantName || proj != "Acme/App" {
		t.Fatalf("noted = (%q, %q), want (%s, Acme/App)", name, proj, wantName)
	}

	var row struct {
		Name      string  `gorm:"column:name"`
		Key       string  `gorm:"column:key"`
		ProjectID *int64  `gorm:"column:project_id"`
		Directory *string `gorm:"column:directory"`
	}
	if err := f.db.Raw(`SELECT name, "key", project_id, directory FROM sessions WHERE "key" = ?`, "fresh-key").Scan(&row).Error; err != nil {
		t.Fatalf("read session row: %v", err)
	}
	if row.Name != wantName || row.Key != "fresh-key" || row.ProjectID == nil || *row.ProjectID != int64(project.ID) {
		t.Fatalf("session row = %+v, want key fresh-key name %s project %d", row, wantName, project.ID)
	}
	if row.Directory == nil || *row.Directory != wantDirectory {
		t.Fatalf("session directory = %v, want %s", row.Directory, wantDirectory)
	}

	f.ext.mu.Lock()
	addClones := append([]fakeAddCloneCall(nil), f.ext.addClones...)
	locates := append([]fakeLocateCall(nil), f.ext.locates...)
	f.ext.mu.Unlock()
	if len(locates) != 1 || locates[0].Dir != wantDirectory {
		t.Fatalf("Locate calls = %+v, want one for %s", locates, wantDirectory)
	}
	if len(addClones) != 1 || addClones[0].ID != project.ID || addClones[0].Clone != "/clones/app" {
		t.Fatalf("AddClone calls = %+v, want project %d clone /clones/app", addClones, project.ID)
	}
}

// TestToolsLocateRunsOutsideTransaction checks that a write committed on
// another connection inside external.Locate completes immediately for both tools.
func TestToolsLocateRunsOutsideTransaction(t *testing.T) {
	t.Parallel()

	t.Run("register", func(t *testing.T) {
		runLocateOutsideTransaction(t, "engineer-1", func(f *serviceFixture, _ external.Project) (sessionResponse, *call, error) {
			ctx, c := withCall(context.Background(), "fresh-key")
			out, err := f.svc.handleRegister(ctx, sessionRegisterRequest{
				Name: "engineer-1", Directory: "/repos/app", Project: "acme/app",
			})
			return out, c, err
		})
	})

	t.Run("rename with from", func(t *testing.T) {
		runLocateOutsideTransaction(t, "renamed", func(f *serviceFixture, project external.Project) (sessionResponse, *call, error) {
			at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
			insertSession(t, f.db, sessionSeed{name: "old", key: "old-key", project: project.ID, registeredAt: at})
			ctx, c := withCall(context.Background(), "fresh-key")
			out, err := f.svc.handleRename(ctx, sessionRenameRequest{
				To: "renamed", From: "old", Directory: "/repos/app", Project: "acme/app",
			})
			return out, c, err
		})
	})
}

func runLocateOutsideTransaction(
	t *testing.T,
	wantName string,
	run func(f *serviceFixture, project external.Project) (sessionResponse, *call, error),
) {
	t.Helper()
	f := newServiceFixture(t)
	project := f.ext.addProject("acme/app")
	var writeErr error
	var wroteAt time.Time
	f.ext.mu.Lock()
	f.ext.locateFn = func(ctx context.Context, dir string) (string, string, error) {
		at := f.clock.Now().UTC()
		wroteAt = at
		writeErr = f.db.WithContext(ctx).Exec(
			`INSERT INTO sessions (name, "key", registered_at) VALUES (?, ?, ?)`,
			"outside-tx", "outside-tx-key", at,
		).Error
		if writeErr != nil {
			return "", "", writeErr
		}
		return "/clones/app", "acme/app", nil
	}
	f.ext.mu.Unlock()

	out, c, err := run(f, project)
	if err != nil {
		t.Fatalf("tool call: %v (locate write error %v)", err, writeErr)
	}
	if writeErr != nil {
		t.Fatalf("Locate write on another connection failed: %v", writeErr)
	}
	if out.Name != wantName || out.Project == nil || *out.Project != "acme/app" {
		t.Fatalf("response = %+v, want %s acme/app", out, wantName)
	}
	if name, proj := c.noted(); name != wantName || proj != "acme/app" {
		t.Fatalf("noted = (%q, %q), want (%s, acme/app)", name, proj, wantName)
	}

	var count int64
	if err := f.db.Raw(`SELECT COUNT(*) FROM sessions WHERE name = ?`, "outside-tx").Scan(&count).Error; err != nil {
		t.Fatalf("count outside write: %v", err)
	}
	if count != 1 {
		t.Fatalf("outside transaction rows = %d, want 1", count)
	}
	var storedAt time.Time
	if err := f.db.Raw(`SELECT registered_at FROM sessions WHERE name = ?`, "outside-tx").Scan(&storedAt).Error; err != nil {
		t.Fatalf("read outside write time: %v", err)
	}
	if !storedAt.Equal(wroteAt) {
		t.Fatalf("outside write time = %v, want %v", storedAt, wroteAt)
	}
}

// TestToolsRenameWithoutFromTakeoverFalse checks that empty strings count as
// omitted and takeover false without from still renames an existing session.
func TestToolsRenameWithoutFromTakeoverFalse(t *testing.T) {
	t.Parallel()
	f := newServiceFixture(t)
	project := f.ext.addProject("acme/app")
	at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	insertSession(t, f.db, sessionSeed{
		name: "engineer-1", key: "key-1", project: project.ID, directory: "/old", registeredAt: at,
	})
	before := dbtest.Dump(t, f.db)

	ctx, c := withCall(context.Background(), "key-1")
	out, err := f.svc.handleRename(ctx, sessionRenameRequest{
		To: "engineer-9", From: "", Directory: "", Project: "", Takeover: false,
	})
	if err != nil {
		t.Fatalf("handleRename: %v", err)
	}
	if out.Name != "engineer-9" {
		t.Fatalf("name = %q, want engineer-9", out.Name)
	}
	if out.Project == nil || *out.Project != "acme/app" {
		t.Fatalf("project = %v, want acme/app", out.Project)
	}
	if out.Directory == nil || *out.Directory != "/old" {
		t.Fatalf("directory = %v, want /old", out.Directory)
	}
	if name, proj := c.noted(); name != "engineer-9" || proj != "acme/app" {
		t.Fatalf("noted = (%q, %q), want (engineer-9, acme/app)", name, proj)
	}
	if after := dbtest.Dump(t, f.db); after == before {
		t.Fatal("rename did not change the database")
	}

	var row struct {
		Name      string
		ProjectID *int64
		Directory *string
	}
	if err := f.db.Raw(`SELECT name, project_id, directory FROM sessions WHERE "key" = ?`, "key-1").Scan(&row).Error; err != nil {
		t.Fatalf("read renamed row: %v", err)
	}
	if row.Name != "engineer-9" || row.ProjectID == nil || *row.ProjectID != int64(project.ID) {
		t.Fatalf("renamed row = %+v, want engineer-9 project %d", row, project.ID)
	}
	if row.Directory == nil || *row.Directory != "/old" {
		t.Fatalf("renamed row directory = %v, want /old", row.Directory)
	}
	assertNoLocateCalls(t, f)
}

// TestToolsEmptyStringsCountAsOmitted checks register with empty directory and
// project and rename with an empty from on a fresh key.
func TestToolsEmptyStringsCountAsOmitted(t *testing.T) {
	t.Parallel()
	f := newServiceFixture(t)

	ctx1, c1 := withCall(context.Background(), "key-1")
	out, err := f.svc.handleRegister(ctx1, sessionRegisterRequest{
		Name: "engineer-1", Directory: "", Project: "", Takeover: false,
	})
	if err != nil {
		t.Fatalf("register with empty optional fields: %v", err)
	}
	if out.Name != "engineer-1" || out.Project != nil || out.Directory != nil {
		t.Fatalf("register response = %+v, want engineer-1 with null project and directory", out)
	}
	if name, proj := c1.noted(); name != "engineer-1" || proj != "" {
		t.Fatalf("noted = (%q, %q), want (engineer-1, empty)", name, proj)
	}
	assertNoLocateCalls(t, f)

	ctx2, c2 := withCall(context.Background(), "key-2")
	_, err = f.svc.handleRename(ctx2, sessionRenameRequest{
		To: "renamed", From: "", Directory: "", Project: "", Takeover: false,
	})
	requireAppError(t, err, apperr.NotRegistered, "register first")
	assertNotedEmpty(t, c2)

	ctx3, c3 := withCall(context.Background(), "key-3")
	_, err = f.svc.handleRename(ctx3, sessionRenameRequest{
		To: "renamed", From: "", Takeover: true,
	})
	requireAppError(t, err, apperr.InvalidArgument, "takeover", "from")
	assertNotedEmpty(t, c3)
	assertNoLocateCalls(t, f)
}

// TestToolsNamesAreNotTrimmed checks that leading and trailing spaces stay in
// both registered and renamed names.
func TestToolsNamesAreNotTrimmed(t *testing.T) {
	t.Parallel()
	f := newServiceFixture(t)

	ctx1, c1 := withCall(context.Background(), "key-1")
	out, err := f.svc.handleRegister(ctx1, sessionRegisterRequest{Name: "  engineer-1  "})
	if err != nil {
		t.Fatalf("handleRegister: %v", err)
	}
	if out.Name != "  engineer-1  " {
		t.Fatalf("registered name = %q, want spaces preserved", out.Name)
	}
	if name, _ := c1.noted(); name != "  engineer-1  " {
		t.Fatalf("noted name = %q, want spaces preserved", name)
	}
	var stored string
	if readErr := f.db.Raw(`SELECT name FROM sessions WHERE "key" = ?`, "key-1").Scan(&stored).Error; readErr != nil {
		t.Fatalf("read registered name: %v", readErr)
	}
	if stored != "  engineer-1  " {
		t.Fatalf("stored name = %q, want spaces preserved", stored)
	}

	ctx2, c2 := withCall(context.Background(), "key-1")
	out, err = f.svc.handleRename(ctx2, sessionRenameRequest{To: "  engineer-9  "})
	if err != nil {
		t.Fatalf("handleRename: %v", err)
	}
	if out.Name != "  engineer-9  " {
		t.Fatalf("renamed name = %q, want spaces preserved", out.Name)
	}
	if name, _ := c2.noted(); name != "  engineer-9  " {
		t.Fatalf("noted name = %q, want spaces preserved", name)
	}
	var renamed string
	if err := f.db.Raw(`SELECT name FROM sessions WHERE "key" = ?`, "key-1").Scan(&renamed).Error; err != nil {
		t.Fatalf("read renamed name: %v", err)
	}
	if renamed != "  engineer-9  " {
		t.Fatalf("stored renamed name = %q, want spaces preserved", renamed)
	}
	if !strings.HasPrefix(renamed, "  ") || !strings.HasSuffix(renamed, "  ") {
		t.Fatalf("renamed name = %q, want spaces at both ends", renamed)
	}
}

// TestToolsPeersAddressValidation checks the peers_address length, whitespace
// and control-character rules and that the value reaches claim unchanged.
func TestToolsPeersAddressValidation(t *testing.T) {
	t.Parallel()
	maxMultibyte := "a" + strings.Repeat("界", 341)
	if len(maxMultibyte) != 1024 {
		t.Fatalf("test fixture length = %d, want 1024", len(maxMultibyte))
	}
	tooLong := maxMultibyte + "b"

	t.Run("register boundaries and claim value", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			address string
		}{
			{"empty", ""},
			{"spaces preserved", "  self@alias  "},
			{"exact 1024 bytes multibyte", maxMultibyte},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newServiceFixture(t)
				ctx, _ := withCall(context.Background(), "fresh-key")
				out, err := f.svc.handleRegister(ctx, sessionRegisterRequest{Name: "engineer-1", PeersAddress: tc.address})
				if err != nil {
					t.Fatalf("handleRegister: %v", err)
				}
				if out.Name != "engineer-1" || out.PeersTopic != nil {
					t.Fatalf("response = %+v, want engineer-1 without peers_topic", out)
				}
				c, err := f.svc.buildClaim(ctx, "", "", false, tc.address)
				if err != nil {
					t.Fatalf("buildClaim: %v", err)
				}
				if c.PeersAddress != tc.address {
					t.Fatalf("claim peers address = %q, want %q", c.PeersAddress, tc.address)
				}
				stored, err := f.svc.ByName(f.db, "engineer-1")
				if err != nil {
					t.Fatalf("ByName: %v", err)
				}
				if stored.PeersAddress != tc.address {
					t.Fatalf("stored peers address = %q, want %q", stored.PeersAddress, tc.address)
				}
			})
		}
	})

	t.Run("register rejects 1025 bytes without echo", func(t *testing.T) {
		f := newServiceFixture(t)
		before := dbtest.Dump(t, f.db)
		ctx, _ := withCall(context.Background(), "fresh-key")
		_, err := f.svc.handleRegister(ctx, sessionRegisterRequest{Name: "engineer-1", PeersAddress: tooLong})
		appErr := requireAppError(t, err, apperr.InvalidArgument, "peers_address")
		if strings.Contains(appErr.Detail, "界") || strings.Contains(appErr.Detail, tooLong) {
			t.Fatalf("detail %q echoes the rejected peers_address", appErr.Detail)
		}
		assertDumpUnchanged(t, f, before)
		assertNoLocateCalls(t, f)
	})

	t.Run("rename without from accepts peers_address", func(t *testing.T) {
		f := newServiceFixture(t)
		at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "key-1", registeredAt: at})
		ctx, _ := withCall(context.Background(), "key-1")
		out, err := f.svc.handleRename(ctx, sessionRenameRequest{To: "engineer-9", PeersAddress: maxMultibyte})
		if err != nil {
			t.Fatalf("handleRename: %v", err)
		}
		if out.Name != "engineer-9" || out.PeersTopic != nil {
			t.Fatalf("response = %+v, want engineer-9 without peers_topic", out)
		}
		c, err := f.svc.buildClaim(ctx, "", "", false, maxMultibyte)
		if err != nil {
			t.Fatalf("buildClaim: %v", err)
		}
		if c.PeersAddress != maxMultibyte {
			t.Fatalf("claim peers address = %q, want exact input", c.PeersAddress)
		}
		stored, err := f.svc.ByName(f.db, "engineer-9")
		if err != nil {
			t.Fatalf("ByName: %v", err)
		}
		if stored.PeersAddress != maxMultibyte {
			t.Fatalf("stored peers address = %q, want exact input", stored.PeersAddress)
		}
	})

	t.Run("rename no-op accepts peers_address", func(t *testing.T) {
		f := newServiceFixture(t)
		at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "key-1", registeredAt: at})
		ctx, _ := withCall(context.Background(), "key-1")
		out, err := f.svc.handleRename(ctx, sessionRenameRequest{To: "engineer-1", PeersAddress: "peer address"})
		if err != nil {
			t.Fatalf("handleRename: %v", err)
		}
		if out.Name != "engineer-1" || out.PeersTopic != nil {
			t.Fatalf("response = %+v, want engineer-1 without peers_topic", out)
		}
		stored, err := f.svc.ByName(f.db, "engineer-1")
		if err != nil {
			t.Fatalf("ByName: %v", err)
		}
		if stored.PeersAddress != "peer address" {
			t.Fatalf("stored peers address = %q, want %q", stored.PeersAddress, "peer address")
		}
	})
}

// TestSessionResponsePeersTopic checks the optional peers_topic pointer shape,
// omission when unset or empty, and the frozen value validation.
func TestSessionResponsePeersTopic(t *testing.T) {
	t.Parallel()
	maxMultibyte := "a" + strings.Repeat("界", 341)
	result := claimed{Session: Session{Name: "engineer-1"}}

	omitted := sessionResponseFrom(result, "")
	if omitted.PeersTopic != nil {
		t.Fatalf("peers_topic = %v, want nil", omitted.PeersTopic)
	}
	raw, err := json.Marshal(omitted)
	if err != nil {
		t.Fatalf("marshal response: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if _, ok := fields["peers_topic"]; ok {
		t.Fatalf("response JSON %s contains peers_topic, want omitted", raw)
	}
	for _, tc := range []struct {
		name  string
		topic string
	}{
		{"valid topic", "devflow-0123456789abcdef"},
		{"spaces preserved", "  peers topic  "},
		{"exact 1024 bytes multibyte", maxMultibyte},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := sessionResponseFrom(result, tc.topic)
			if out.PeersTopic == nil || *out.PeersTopic != tc.topic {
				t.Fatalf("peers_topic = %v, want %q", out.PeersTopic, tc.topic)
			}
		})
	}

	for _, tc := range []struct {
		name  string
		topic string
	}{
		{"over 1024 bytes", maxMultibyte + "b"},
		{"newline", "topic\nname"},
		{"NUL", "topic\x00name"},
		{"DEL", "topic\x7fname"},
		{"unicode control", "topic\u0085name"},
	} {
		t.Run("rejects "+tc.name, func(t *testing.T) {
			out := sessionResponseFrom(result, tc.topic)
			if out.PeersTopic != nil {
				t.Fatalf("peers_topic = %q, want nil for invalid topic", *out.PeersTopic)
			}
			raw, err := json.Marshal(out)
			if err != nil {
				t.Fatalf("marshal response: %v", err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if _, ok := fields["peers_topic"]; ok {
				t.Fatalf("response JSON %s contains invalid peers_topic", raw)
			}
		})
	}
}
