package external

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external/github/rest"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

func sameErrorObject(a, b error) bool {
	if a == nil || b == nil {
		return false
	}
	va, vb := reflect.ValueOf(a), reflect.ValueOf(b)
	return va.Type() == vb.Type() && va.Pointer() == vb.Pointer()
}

// TestPartReadError checks readFailed wrapping, pass-through and error text.
func TestPartReadError(t *testing.T) {
	t.Parallel()

	if err := readFailed("issue", nil); err != nil {
		t.Errorf("readFailed nil = %v, want nil", err)
	}
	cause := errors.New("boom")
	err := readFailed("issue", cause)
	var readErr *readError
	if !errors.As(err, &readErr) {
		t.Fatalf("readFailed error = %T, want *readError", err)
	}
	if readErr.What != "issue" || readErr.Reason != "boom" {
		t.Errorf("readError = %+v, want What issue Reason boom", readErr)
	}
	if err.Error() != "cannot read issue: boom" {
		t.Errorf("readError.Error() = %q", err.Error())
	}
	if !errors.Is(err, cause) {
		t.Errorf("readFailed error does not unwrap to cause")
	}
	existing := &readError{What: "pr", Reason: "x", Err: cause}
	if got := readFailed("other", existing); !sameErrorObject(got, existing) {
		t.Errorf("readFailed wrapped a *readError into %v", got)
	}
	wrapped := fmt.Errorf("wrapped: %w", existing)
	if got := readFailed("other", wrapped); !sameErrorObject(got, wrapped) {
		t.Errorf("readFailed changed an already wrapped *readError: %v", got)
	}

	appErr := apperr.New(apperr.Internal, "project 1 has no registered clone")
	err = readFailed("remote branches", appErr)
	readErr = nil
	if !errors.As(err, &readErr) {
		t.Fatalf("readFailed with apperr.New = %T, want *readError", err)
	}
	if readErr.Reason != "project 1 has no registered clone" {
		t.Errorf("apperr.New reason = %q, want detail", readErr.Reason)
	}
	if err.Error() != "cannot read remote branches: project 1 has no registered clone" {
		t.Errorf("apperr.New Error() = %q", err.Error())
	}
	if !errors.Is(err, appErr) {
		t.Errorf("readFailed with apperr.New does not unwrap to the original error")
	}
	if code, ok := apperr.CodeOf(err); !ok || code != apperr.Internal {
		t.Errorf("apperr.New code = %q, %v; want internal", code, ok)
	}

	lowLevel := errors.New("underlying")
	wrappedAppErr := apperr.Wrap(apperr.ExternalUnavailable, lowLevel, "git execution failed")
	err = readFailed("repair", wrappedAppErr)
	readErr = nil
	if !errors.As(err, &readErr) {
		t.Fatalf("readFailed with apperr.Wrap = %T, want *readError", err)
	}
	if readErr.Reason != "git execution failed" {
		t.Errorf("apperr.Wrap reason = %q, want detail without code or cause", readErr.Reason)
	}
	if err.Error() != "cannot read repair: git execution failed" {
		t.Errorf("apperr.Wrap Error() = %q", err.Error())
	}
	if !errors.Is(err, wrappedAppErr) || !errors.Is(err, lowLevel) {
		t.Errorf("readFailed with apperr.Wrap does not unwrap to the original error and cause")
	}
	if code, ok := apperr.CodeOf(err); !ok || code != apperr.ExternalUnavailable {
		t.Errorf("apperr.Wrap code = %q, %v; want external-unavailable", code, ok)
	}

	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"direct", wrappedAppErr, "git execution failed"},
		{"wrapped once", fmt.Errorf("clone /data/a: %w", wrappedAppErr), "clone /data/a: git execution failed"},
		{"wrapped twice", fmt.Errorf("outer: %w", fmt.Errorf("clone /data/a: %w", wrappedAppErr)), "outer: clone /data/a: git execution failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := readFailed("repair", tc.err)
			var gotErr *readError
			if !errors.As(got, &gotErr) {
				t.Fatalf("readFailed(%s) = %T, want *readError", tc.name, got)
			}
			if gotErr.Reason != tc.want {
				t.Errorf("readFailed(%s) reason = %q, want %q", tc.name, gotErr.Reason, tc.want)
			}
			if got.Error() != "cannot read repair: "+tc.want {
				t.Errorf("readFailed(%s) Error() = %q, want %q", tc.name, got.Error(), "cannot read repair: "+tc.want)
			}
			if !errors.Is(got, wrappedAppErr) || !errors.Is(got, lowLevel) {
				t.Errorf("readFailed(%s) does not unwrap to the original error and cause", tc.name)
			}
			if code, ok := apperr.CodeOf(got); !ok || code != apperr.ExternalUnavailable {
				t.Errorf("readFailed(%s) code = %q, %v; want external-unavailable", tc.name, code, ok)
			}
		})
	}

	emptyDetail := apperr.New(apperr.Internal, "")
	err = readFailed("read", emptyDetail)
	readErr = nil
	if !errors.As(err, &readErr) || readErr.Reason != emptyDetail.Error() {
		t.Errorf("apperr without detail reason = %q, want %q", readErr.Reason, emptyDetail.Error())
	}
}

// TestPartRegistration checks that newModule leaves parts unregistered,
// register appends parts in order and registerParts adds the GitHub read parts.
func TestPartRegistration(t *testing.T) {
	t.Parallel()

	m := newModule(Options{Clock: testclock.New(testSnapshotStart)}, nil)
	if len(m.parts) != 0 {
		t.Fatalf("newModule parts = %d, want 0", len(m.parts))
	}
	first := part{source: SourceRemote, name: "first"}
	second := part{source: SourceClone, name: "second"}
	m.register(first)
	m.register(second)
	if len(m.parts) != 2 || m.parts[0].name != "first" || m.parts[1].name != "second" {
		t.Errorf("registered parts = %+v, want first then second", m.parts)
	}

	registered := newModule(Options{Clock: testclock.New(testSnapshotStart)}, nil)
	registered.registerParts()
	want := []struct {
		name   string
		source Source
	}{
		{name: "issues", source: SourceGitHub},
		{name: "comments", source: SourceGitHub},
		{name: "pulls", source: SourceGitHub},
		{name: "ci", source: SourceGitHub},
	}
	for _, expected := range want {
		found := 0
		for _, p := range registered.parts {
			if p.name != expected.name {
				continue
			}
			found++
			if p.source != expected.source {
				t.Errorf("%s part source = %q, want %q", expected.name, p.source, expected.source)
			}
			if p.read == nil {
				t.Errorf("%s part read is nil", expected.name)
			}
		}
		if found != 1 {
			t.Errorf("%s parts = %d, want 1 (parts = %+v)", expected.name, found, registered.parts)
		}
	}
}

// TestPartOpenModule checks that openModule starts from a new database, does
// not register real parts and authenticates with testdata/gh.
func TestPartOpenModule(t *testing.T) {
	t.Parallel()

	m := openModule(t, Options{Clock: testclock.New(testSnapshotStart)})
	if m.db == nil {
		t.Fatal("openModule returned a module with no database")
	}
	if len(m.parts) != 0 {
		t.Errorf("openModule registered parts %+v, want none", m.parts)
	}
	if err := m.gh.Authenticate(t.Context()); err != nil {
		t.Errorf("Authenticate with testdata/gh: %v", err)
	}
}

// TestPartRunPart checks one part round: input snapshot, commit, positions,
// emitted change, github authentication and read failures.
func TestPartRunPart(t *testing.T) {
	t.Parallel()

	m := openModule(t, Options{Clock: testclock.New(testSnapshotStart)})
	id := addProject(t, m, Project{
		Name: "example/app", Target: "main", Baseline: "base", RegisteredAt: testSnapshotStart,
	}, "/clone")
	if err := m.AddClone(m.db, id, "/session/extra"); err != nil {
		t.Fatalf("AddClone: %v", err)
	}
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		if err := w.PutIssues([]Issue{{Number: 1, Title: "old", Open: true, StateLabels: []string{}}}); err != nil {
			return err
		}
		return w.SetPosition("remote.since", "seed")
	})

	readCalled := false
	p := part{
		source: SourceRemote,
		name:   "remote",
		read: func(ctx context.Context, in roundInput) (apply, error) {
			if ctx == nil {
				t.Error("read context is nil")
			}
			readCalled = true
			if in.Project.ID != id || in.Project.Name != "example/app" || in.Project.Target != "main" || in.Project.Baseline != "base" {
				t.Errorf("round project = %+v", in.Project)
			}
			if in.Clone != "/clone" {
				t.Errorf("round clone = %q, want /clone", in.Clone)
			}
			wantClones := []cloneRow{
				{Path: "/clone", ByUser: true},
				{Path: "/session/extra", ByUser: false},
			}
			if !reflect.DeepEqual(in.Clones, wantClones) {
				t.Errorf("round clones = %+v, want %+v", in.Clones, wantClones)
			}
			if in.Positions.Get("remote.since") != "seed" {
				t.Errorf("round position = %q, want seed", in.Positions.Get("remote.since"))
			}
			if len(in.Snapshot.Issues) != 1 || in.Snapshot.Issues[0].Title != "old" {
				t.Errorf("round snapshot issues = %+v", in.Snapshot.Issues)
			}
			if in.Snapshot.TargetHead != "" || len(in.Snapshot.ReadAt) != 0 {
				t.Errorf("round snapshot = %+v", in.Snapshot)
			}
			return func(w *snapshotWriter) error {
				if err := w.PutIssues([]Issue{
					{Number: 1, Title: "new", Open: true, StateLabels: []string{"bug"}},
					{Number: 2, Title: "added", Open: false},
				}); err != nil {
					return err
				}
				if err := w.SetPosition("remote.since", "next"); err != nil {
					return err
				}
				return w.Emit(ChangeTargetMoved, testSnapshotStart, TargetMovedData{From: "a", To: "b", Forced: true})
			}, nil
		},
	}
	if err := runPart(t, m, id, p); err != nil {
		t.Fatalf("runPart: %v", err)
	}
	if !readCalled {
		t.Fatal("part read was not called")
	}
	facts, err := m.Facts(m.db, id)
	if err != nil {
		t.Fatalf("Facts: %v", err)
	}
	if len(facts.Issues) != 2 || facts.Issues[0].Number != 1 || facts.Issues[0].Title != "new" ||
		facts.Issues[1].Number != 2 || facts.Issues[1].Title != "added" {
		t.Errorf("issues after runPart = %+v", facts.Issues)
	}
	in, err := m.loadRound(t.Context(), id)
	if err != nil {
		t.Fatalf("loadRound: %v", err)
	}
	if got := in.Positions.Get("remote.since"); got != "next" {
		t.Errorf("position after runPart = %q, want next", got)
	}

	var change struct {
		Seq       int64
		ProjectID ProjectID
		Kind      string
		At        string
		Data      string
	}
	if scanErr := m.db.Raw(
		`SELECT seq, project_id, kind, at, data FROM external_changes`,
	).Row().Scan(&change.Seq, &change.ProjectID, &change.Kind, &change.At, &change.Data); scanErr != nil {
		t.Fatalf("read emitted change: %v", scanErr)
	}
	if change.Seq != 1 || change.ProjectID != id || change.Kind != ChangeTargetMoved ||
		change.At != timeText(testSnapshotStart) {
		t.Errorf("emitted change = %+v", change)
	}
	var moved TargetMovedData
	if decodeErr := json.Unmarshal([]byte(change.Data), &moved); decodeErr != nil {
		t.Fatalf("decode change data: %v", decodeErr)
	}
	if moved != (TargetMovedData{From: "a", To: "b", Forced: true}) {
		t.Errorf("change data = %+v", moved)
	}

	badGH := openModule(t, Options{
		Clock: testclock.New(testSnapshotStart),
		GH:    "/nonexistent/devflow-gh",
	})
	badID := addProject(t, badGH, Project{
		Name: "example/badgh", Target: "main", Baseline: "base", RegisteredAt: testSnapshotStart,
	}, "/clone")
	githubReadCalled := false
	githubPart := part{
		source: SourceGitHub,
		name:   "issues",
		read: func(context.Context, roundInput) (apply, error) {
			githubReadCalled = true
			return nil, nil
		},
	}
	err = runPart(t, badGH, badID, githubPart)
	if kind, ok := rest.KindOf(err); !ok || kind != rest.Auth {
		t.Errorf("github runPart error = %v, want auth", err)
	}
	if githubReadCalled {
		t.Error("github part read ran after Authenticate failed")
	}
	nonGitHubReadCalled := false
	clonePart := part{
		source: SourceClone,
		name:   "clone",
		read: func(context.Context, roundInput) (apply, error) {
			nonGitHubReadCalled = true
			return nil, nil
		},
	}
	if cloneErr := runPart(t, badGH, badID, clonePart); cloneErr != nil {
		t.Errorf("clone runPart with bad gh = %v, want nil", cloneErr)
	}
	if !nonGitHubReadCalled {
		t.Error("non-github part read was not called")
	}

	before := dbtest.Dump(t, m.db)
	failPart := part{
		source: SourceRemote,
		name:   "remote",
		read: func(context.Context, roundInput) (apply, error) {
			return nil, readFailed("issue", errors.New("read failed"))
		},
	}
	err = runPart(t, m, id, failPart)
	var readErr *readError
	if !errors.As(err, &readErr) || readErr.What != "issue" || readErr.Reason != "read failed" {
		t.Errorf("failing part error = %v, want readError issue/read failed", err)
	}
	if after := dbtest.Dump(t, m.db); after != before {
		t.Errorf("failing part changed the database")
	}
}

// TestPartApplyFailureRollsBack checks that an error from the apply function
// rolls back every write of the part.
func TestPartApplyFailureRollsBack(t *testing.T) {
	t.Parallel()

	m := openModule(t, Options{Clock: testclock.New(testSnapshotStart)})
	id := addProject(t, m, Project{
		Name: "example/app", Target: "main", Baseline: "base", RegisteredAt: testSnapshotStart,
	}, "/clone")
	before := dbtest.Dump(t, m.db)
	failure := errors.New("part failed")
	err := m.commitPart(t.Context(), id, func(w *snapshotWriter) error {
		if err := w.PutIssues([]Issue{{Number: 1, Title: "x", Open: true}}); err != nil {
			return err
		}
		if err := w.SetPosition("issues.since", "x"); err != nil {
			return err
		}
		if err := w.Emit(ChangeTargetMoved, testSnapshotStart, TargetMovedData{From: "a", To: "b"}); err != nil {
			return err
		}
		return failure
	}, nil)
	if !errors.Is(err, failure) {
		t.Fatalf("commitPart error = %v, want failure", err)
	}
	if after := dbtest.Dump(t, m.db); after != before {
		t.Errorf("failed apply changed the database\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// TestPartCommitThen checks that then runs in the same transaction after apply
// and rolls back both when it fails.
func TestPartCommitThen(t *testing.T) {
	t.Parallel()

	m := openModule(t, Options{Clock: testclock.New(testSnapshotStart)})
	id := addProject(t, m, Project{
		Name: "example/app", Target: "main", Baseline: "base", RegisteredAt: testSnapshotStart,
	}, "/clone")

	var seen int64
	err := m.commitPart(t.Context(), id, func(w *snapshotWriter) error {
		return w.PutIssues([]Issue{{Number: 1, Title: "first", Open: true}})
	}, func(tx *gorm.DB) error {
		if scanErr := tx.Raw(
			`SELECT count(*) FROM external_issues WHERE project_id = ? AND number = ?`, id, 1,
		).Scan(&seen).Error; scanErr != nil {
			return scanErr
		}
		return tx.Exec(`UPDATE projects SET baseline = ? WHERE id = ?`, "changed", id).Error
	})
	if err != nil {
		t.Fatalf("commitPart with then: %v", err)
	}
	if seen != 1 {
		t.Errorf("then saw %d issues, want 1 (apply result)", seen)
	}
	project, err := m.Get(m.db, id)
	if err != nil {
		t.Fatalf("Get project: %v", err)
	}
	if project.Baseline != "changed" {
		t.Errorf("baseline = %q, want changed", project.Baseline)
	}
	facts, err := m.Facts(m.db, id)
	if err != nil {
		t.Fatalf("Facts: %v", err)
	}
	if len(facts.Issues) != 1 || facts.Issues[0].Title != "first" {
		t.Errorf("issues after then = %+v", facts.Issues)
	}

	before := dbtest.Dump(t, m.db)
	thenFailure := errors.New("then failed")
	err = m.commitPart(t.Context(), id, func(w *snapshotWriter) error {
		return w.PutIssues([]Issue{{Number: 2, Title: "second", Open: true}})
	}, func(tx *gorm.DB) error {
		if updateErr := tx.Exec(`UPDATE projects SET baseline = ? WHERE id = ?`, "rolled-back", id).Error; updateErr != nil {
			return updateErr
		}
		return thenFailure
	})
	if !errors.Is(err, thenFailure) {
		t.Fatalf("commitPart then failure = %v, want then failure", err)
	}
	if after := dbtest.Dump(t, m.db); after != before {
		t.Errorf("failed then changed the database\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// TestPartRollback checks that failing each write of a part that changes
// several tables and emits a change rolls the database back completely.
func TestPartRollback(t *testing.T) {
	t.Parallel()

	fault := dbtest.NewWriteFault()
	m := openModule(t, Options{Clock: testclock.New(testSnapshotStart)}, snapshotFaultModule(fault))
	id := addProject(t, m, Project{
		Name: "example/app", Target: "main", Baseline: "base", RegisteredAt: testSnapshotStart,
	}, "/clone")
	round := ciRound{
		CIRound: CIRound{
			Commit: "c1", Attempt: 1, StartedAt: testSnapshotStart, FinishedAt: testSnapshotStart,
			Failed: []string{"test"}, URL: "https://example.test/1",
		},
		CreatedAt: testSnapshotStart,
		Result:    "failed",
	}
	p := part{
		source: SourceRemote,
		name:   "remote",
		read: func(context.Context, roundInput) (apply, error) {
			return func(w *snapshotWriter) error {
				if err := w.PutIssues([]Issue{{Number: 1, Title: "issue", Open: true}}); err != nil {
					return err
				}
				if err := w.PutBranches([]Branch{
					{Name: "main", AppearedAt: testSnapshotStart, Places: []Place{{Remote: true, Commit: "c1", ChangedAt: testSnapshotStart}}},
				}); err != nil {
					return err
				}
				if err := w.PutWorktrees([]Worktree{
					{Path: "/clone/wt", Clone: "/clone", Branch: "main", Commit: "c1", AppearedAt: testSnapshotStart},
				}); err != nil {
					return err
				}
				if err := w.PutPullRequests([]PullRequest{
					{Number: 1, Title: "pr", Branch: "branch", Commit: "c1", OpenedAt: testSnapshotStart, AppearedAt: testSnapshotStart},
				}); err != nil {
					return err
				}
				if err := w.PutTarget("c1", "base", []TargetCommit{
					{Commit: "c1", Subject: "subject", Author: "author", SeenAt: testSnapshotStart},
				}); err != nil {
					return err
				}
				if err := w.PutCIRounds([]ciRound{round}); err != nil {
					return err
				}
				if err := w.SetCIFailing(&round.CIRound, testSnapshotStart); err != nil {
					return err
				}
				if err := w.SetPosition("remote.since", "c1"); err != nil {
					return err
				}
				return w.Emit(ChangeTargetMoved, testSnapshotStart, TargetMovedData{From: "base", To: "c1"})
			}, nil
		},
	}
	dbtest.FailEachWrite(t, m.db, fault, func() error {
		return runPart(t, m, id, p)
	})

	facts, err := m.Facts(m.db, id)
	if err != nil {
		t.Fatalf("Facts after FailEachWrite: %v", err)
	}
	if len(facts.Issues) != 1 || len(facts.Branches) != 1 || len(facts.Worktrees) != 1 ||
		len(facts.PullRequests) != 1 || facts.TargetHead != "c1" || facts.CI == nil ||
		facts.CIFailure == nil || len(facts.ReadAt) != 0 {
		t.Errorf("facts after FailEachWrite = %+v", facts)
	}
	var changes int64
	if countErr := m.db.Raw(`SELECT count(*) FROM external_changes`).Scan(&changes).Error; countErr != nil {
		t.Fatalf("count changes: %v", countErr)
	}
	if changes != 1 {
		t.Errorf("changes after FailEachWrite = %d, want 1", changes)
	}
	in, err := m.loadRound(t.Context(), id)
	if err != nil {
		t.Fatalf("loadRound after FailEachWrite: %v", err)
	}
	if since := in.Positions.Get("remote.since"); since != "c1" {
		t.Errorf("position after FailEachWrite = %q, want c1", since)
	}
}
