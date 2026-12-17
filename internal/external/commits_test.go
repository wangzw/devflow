package external

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external/git"
)

func commitQueryOpenClones(t *testing.T, m *module, id ProjectID) cloneSet {
	t.Helper()
	set, err := m.openClones(t.Context(), id)
	if err != nil {
		t.Fatalf("openClones(%d): %v", id, err)
	}
	return set
}

func commitQueryShort(id string) string {
	return id[:12]
}

func commitQueryInitOuterRepo(t *testing.T) string {
	t.Helper()
	outer := filepath.Join(t.TempDir(), "outer")
	cmd := exec.Command("git", "-c", "maintenance.auto=false", "-c", "gc.auto=0", "init", "-q", "-b", "main", outer)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("init outer repo: %v\n%s", err, out)
	}
	return outer
}

func commitQueryMoveWithoutGit(t *testing.T, clone, outer, name string) string {
	t.Helper()
	dest := filepath.Join(outer, name)
	if err := os.Rename(clone, dest); err != nil {
		t.Fatalf("move clone %s into outer repo: %v", clone, err)
	}
	if err := os.Rename(filepath.Join(dest, ".git"), filepath.Join(t.TempDir(), name+".git")); err != nil {
		t.Fatalf("move .git out of %s: %v", dest, err)
	}
	return dest
}

func commitQueryHangGit(t *testing.T, hangDir, marker string) string {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("look up git: %v", err)
	}
	body := fmt.Sprintf(`#!/bin/sh
dir=
want=
for arg in "$@"; do
  if [ -n "$want" ]; then
    dir=$arg
    want=
    continue
  fi
  if [ "$arg" = "-C" ]; then want=C; fi
done
if [ -n %s ] && [ "$dir" = %s ]; then
  printf 'touched' > %s
  sleep 30
fi
exec %s "$@"
`, originShellQuote(hangDir), originShellQuote(hangDir), originShellQuote(marker), originShellQuote(realGit))
	return registerFakeGit(t, body)
}

func commitQueryLoggingGit(t *testing.T, f *fixture) string {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("look up git: %v", err)
	}
	logPath := filepath.Join(t.TempDir(), "git.log")
	script := filepath.Join(t.TempDir(), "commit-query-git")
	body := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %s\nexec %s \"$@\"\n", originShellQuote(logPath), originShellQuote(realGit))
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatalf("write fake git: %v", err)
	}
	original := f.M.git
	t.Cleanup(func() { f.M.git = original })
	f.M.git = git.New(git.Options{Git: script, GH: f.Env.GH()})
	return logPath
}

func commitQueryLogLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatalf("read git log: %v", err)
	}
	text := strings.TrimSpace(string(data))
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

func commitQueryCallCount(t *testing.T, logPath string) int {
	t.Helper()
	return len(commitQueryLogLines(t, logPath))
}

// TestOpenClonesClassification checks openClones classifies registered, complete,
// shallow and unreadable clones and rejects an unknown project.
func TestOpenClonesClassification(t *testing.T) {
	f := newFixture(t)

	t.Run("complete shallow and unreadable", func(t *testing.T) {
		const projectName = "example/classify"
		project := f.Register(projectName)
		repo := f.Repo(projectName)
		full := repo.Clone("classify/full")
		if err := f.M.AddClone(f.DB, project.ID, full); err != nil {
			t.Fatalf("AddClone full: %v", err)
		}
		shallow := registerShallowClone(t, f, projectName)
		if err := f.M.AddClone(f.DB, project.ID, shallow); err != nil {
			t.Fatalf("AddClone shallow: %v", err)
		}
		missing := filepath.Join(t.TempDir(), "missing")
		if err := f.M.AddClone(f.DB, project.ID, missing); err != nil {
			t.Fatalf("AddClone missing: %v", err)
		}

		set := commitQueryOpenClones(t, f.M, project.ID)
		if set.registered != repo.Path() {
			t.Errorf("registered = %q, want %q", set.registered, repo.Path())
		}
		if !slices.Equal(set.complete, []string{full}) {
			t.Errorf("complete = %v, want %v", set.complete, []string{full})
		}
		if !slices.Equal(set.shallow, []string{shallow}) {
			t.Errorf("shallow = %v, want %v", set.shallow, []string{shallow})
		}
		if !slices.Equal(set.unreadable, []string{missing}) {
			t.Errorf("unreadable = %v, want %v", set.unreadable, []string{missing})
		}
	})

	t.Run("registered clone missing", func(t *testing.T) {
		const projectName = "example/registered-missing"
		project := f.Register(projectName)
		repo := f.Repo(projectName)
		other := repo.Clone("registered-missing/other")
		if err := f.M.AddClone(f.DB, project.ID, other); err != nil {
			t.Fatalf("AddClone other: %v", err)
		}
		if err := os.Rename(repo.Path(), repo.Path()+".gone"); err != nil {
			t.Fatalf("move registered clone: %v", err)
		}

		set := commitQueryOpenClones(t, f.M, project.ID)
		if set.registered != "" {
			t.Errorf("registered = %q, want empty", set.registered)
		}
		if !slices.Equal(set.complete, []string{other}) {
			t.Errorf("complete = %v, want %v", set.complete, []string{other})
		}
		if !slices.Equal(set.unreadable, []string{repo.Path()}) {
			t.Errorf("unreadable = %v, want %v", set.unreadable, []string{repo.Path()})
		}
	})

	t.Run("registered clone shallow", func(t *testing.T) {
		const projectName = "example/registered-shallow"
		project := f.Register(projectName)
		repo := f.Repo(projectName)
		shallow := registerShallowClone(t, f, projectName)
		if err := f.DB.Exec(`UPDATE projects SET clone = ? WHERE id = ?`, shallow, project.ID).Error; err != nil {
			t.Fatalf("replace registered clone: %v", err)
		}

		set := commitQueryOpenClones(t, f.M, project.ID)
		if set.registered != shallow {
			t.Errorf("registered = %q, want %q", set.registered, shallow)
		}
		if !slices.Contains(set.shallow, shallow) {
			t.Errorf("shallow = %v, want to contain %q", set.shallow, shallow)
		}
		if !slices.Contains(set.complete, repo.Path()) {
			t.Errorf("complete = %v, want to contain %q", set.complete, repo.Path())
		}
	})

	t.Run("unknown project", func(t *testing.T) {
		_, err := f.M.openClones(t.Context(), ProjectID(999999))
		originRequireCode(t, err, apperr.UnknownProject)
	})
}

// TestOpenClonesRejectsEnclosingRepository checks a clone whose directory
// remains but whose .git is gone is unreadable rather than the outer repository.
func TestOpenClonesRejectsEnclosingRepository(t *testing.T) {
	t.Run("session clone", func(t *testing.T) {
		f := newFixture(t)
		const projectName = "example/enclosing-session"
		repo := f.Repo(projectName)
		project := f.Register(projectName)
		session := repo.Clone("enclosing-session/session")
		unpushed := repo.Commit(session, map[string]string{"unpushed.txt": "u\n"})
		outer := commitQueryInitOuterRepo(t)
		nested := commitQueryMoveWithoutGit(t, session, outer, "session")
		if err := f.M.AddClone(f.DB, project.ID, nested); err != nil {
			t.Fatalf("AddClone nested session: %v", err)
		}

		set := commitQueryOpenClones(t, f.M, project.ID)
		if set.registered != repo.Path() {
			t.Errorf("registered = %q, want %q", set.registered, repo.Path())
		}
		if !slices.Contains(set.unreadable, nested) {
			t.Errorf("unreadable = %v, want to contain %q", set.unreadable, nested)
		}
		if slices.Contains(set.complete, outer) || slices.Contains(set.complete, nested) {
			t.Errorf("complete = %v, must not contain outer repository %q or %q", set.complete, outer, nested)
		}
		commit, state, err := f.M.ResolveCommit(t.Context(), project.ID, unpushed[:7])
		if err != nil {
			t.Fatalf("ResolveCommit(%s): %v", unpushed[:7], err)
		}
		if state != CommitUnknown || commit.SHA != unpushed[:7] || !commit.At.IsZero() {
			t.Fatalf("ResolveCommit(%s) = %+v, %q; want unknown", unpushed[:7], commit, state)
		}
	})

	t.Run("registered clone", func(t *testing.T) {
		f := newFixture(t)
		const projectName = "example/enclosing-registered"
		repo := f.Repo(projectName)
		project := f.Register(projectName)
		registered := repo.Path()
		c1 := repo.RemoteHeads()["main"]
		c2 := repo.Commit(registered, map[string]string{"main-2.txt": "2\n"})
		repo.Push(registered, "main")
		other := repo.Clone("enclosing-registered/other")
		if err := f.M.AddClone(f.DB, project.ID, other); err != nil {
			t.Fatalf("AddClone other: %v", err)
		}
		outer := commitQueryInitOuterRepo(t)
		nested := commitQueryMoveWithoutGit(t, registered, outer, "registered")
		if err := f.DB.Exec(`UPDATE projects SET clone = ? WHERE id = ?`, nested, project.ID).Error; err != nil {
			t.Fatalf("update registered clone: %v", err)
		}
		if err := f.DB.Exec(`UPDATE clones SET path = ? WHERE project_id = ? AND path = ?`, nested, project.ID, registered).Error; err != nil {
			t.Fatalf("update clone row: %v", err)
		}

		set := commitQueryOpenClones(t, f.M, project.ID)
		if set.registered != "" {
			t.Errorf("registered = %q, want empty", set.registered)
		}
		if !slices.Contains(set.unreadable, nested) {
			t.Errorf("unreadable = %v, want to contain %q", set.unreadable, nested)
		}
		if slices.Contains(set.complete, outer) || slices.Contains(set.unreadable, outer) {
			t.Errorf("classification used outer repository %q: complete=%v unreadable=%v", outer, set.complete, set.unreadable)
		}
		if !slices.Contains(set.complete, other) {
			t.Errorf("complete = %v, want to contain %q", set.complete, other)
		}

		ctx := t.Context()
		_, err := f.M.OnTarget(ctx, project.ID, c2)
		appErr := originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, "cannot open") || !strings.Contains(appErr.Detail, nested) {
			t.Errorf("OnTarget detail = %q, want unreadable registered clone %s", appErr.Detail, nested)
		}
		_, err = f.M.NotReachable(ctx, project.ID, c2, []string{c1})
		appErr = originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, "cannot open") || !strings.Contains(appErr.Detail, nested) {
			t.Errorf("NotReachable detail = %q, want unreadable registered clone %s", appErr.Detail, nested)
		}
		_, err = f.M.SegmentCommits(ctx, project.ID, c2, c1)
		appErr = originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, "cannot open") || !strings.Contains(appErr.Detail, nested) {
			t.Errorf("SegmentCommits detail = %q, want unreadable registered clone %s", appErr.Detail, nested)
		}
	})
}

// TestOnTargetRelations checks OnTarget decisions from a given target head and
// the exported method before any target head is saved.
func TestOnTargetRelations(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/on-target"
	repo := f.Repo(projectName)
	clone := repo.Path()
	c1 := repo.RemoteHeads()["main"]
	project := f.Register(projectName)

	c2 := repo.Commit(clone, map[string]string{"main-2.txt": "2\n"})
	if _, err := repo.Git(clone, "branch", "feature/on-target", c1); err != nil {
		t.Fatalf("create feature branch: %v", err)
	}
	feature := repo.Worktree(clone, "feature/on-target")
	c3 := repo.Commit(feature, map[string]string{"feature.txt": "feature\n"})
	other := repo.Clone("on-target/other")
	c4 := repo.Commit(other, map[string]string{"other.txt": "other\n"})
	if err := f.M.AddClone(f.DB, project.ID, other); err != nil {
		t.Fatalf("AddClone other: %v", err)
	}
	missing := strings.Repeat("deadbeef", 5)

	set := commitQueryOpenClones(t, f.M, project.ID)
	ctx := t.Context()
	cases := []struct {
		name         string
		targetHead   string
		commit       string
		wantOnTarget bool
	}{
		{"ancestor full", c2, c1, true},
		{"ancestor short", c2, commitQueryShort(c1), true},
		{"ancestor seven characters", c2, c1[:7], true},
		{"target head full", c2, c2, true},
		{"target head short", c2, commitQueryShort(c2), true},
		{"descendant not on target", c1, c2, false},
		{"side branch commit", c2, c3, false},
		{"missing commit", c2, missing, false},
		{"commit only in another clone", c2, c4, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := f.M.onTargetAt(ctx, set, tc.targetHead, tc.commit)
			if err != nil {
				t.Fatalf("onTargetAt(%s, %s): %v", tc.targetHead, tc.commit, err)
			}
			if got != tc.wantOnTarget {
				t.Errorf("onTargetAt(%s, %s) = %v, want %v", tc.targetHead, tc.commit, got, tc.wantOnTarget)
			}
		})
	}

	t.Run("target head outside registered clone", func(t *testing.T) {
		_, err := f.M.onTargetAt(ctx, set, c4, c1)
		appErr := originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, c4) || !strings.Contains(appErr.Detail, "tip") {
			t.Errorf("detail = %q, want target head %s outside registered clone", appErr.Detail, c4)
		}
	})

	t.Run("no target head", func(t *testing.T) {
		_, err := f.M.onTargetAt(ctx, set, "", c1)
		appErr := originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, "has not been read") {
			t.Errorf("detail = %q, want target branch not read", appErr.Detail)
		}
	})

	t.Run("exported method before target head saved", func(t *testing.T) {
		_, err := f.M.OnTarget(ctx, project.ID, c1)
		appErr := originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, "target branch") || !strings.Contains(appErr.Detail, "has not been read") {
			t.Errorf("detail = %q, want missing target head reason", appErr.Detail)
		}
	})

	t.Run("validation and unknown project", func(t *testing.T) {
		appErr := originRequireCode(t, func() error {
			_, err := f.M.OnTarget(ctx, project.ID, "abcdef")
			return err
		}(), apperr.InvalidArgument)
		if !strings.Contains(appErr.Detail, "commit") {
			t.Errorf("detail = %q, want commit parameter name", appErr.Detail)
		}
		_, err := f.M.OnTarget(ctx, project.ID, "zzzzzzz")
		appErr = originRequireCode(t, err, apperr.InvalidArgument)
		if !strings.Contains(appErr.Detail, "commit") {
			t.Errorf("detail = %q, want commit parameter name", appErr.Detail)
		}
		_, err = f.M.OnTarget(ctx, project.ID, strings.Repeat("a", 65))
		appErr = originRequireCode(t, err, apperr.InvalidArgument)
		if !strings.Contains(appErr.Detail, "commit") {
			t.Errorf("detail = %q, want commit parameter name", appErr.Detail)
		}
		_, err = f.M.OnTarget(ctx, ProjectID(999999), c1)
		originRequireCode(t, err, apperr.UnknownProject)
	})
}

// TestOnTargetSavedTargetHead checks the exported OnTarget against a target
// head saved through the snapshot writer, including an older head changing the
// answer for the same commit.
func TestOnTargetSavedTargetHead(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/on-target-saved"
	repo := f.Repo(projectName)
	project := f.Register(projectName)
	clone := repo.Path()
	c1 := repo.RemoteHeads()["main"]
	c2 := repo.Commit(clone, map[string]string{"saved-2.txt": "2\n"})
	c3 := repo.Commit(clone, map[string]string{"saved-3.txt": "3\n"})
	if _, err := repo.Git(clone, "branch", "feature/saved", c1); err != nil {
		t.Fatalf("create feature branch: %v", err)
	}
	feature := repo.Worktree(clone, "feature/saved")
	side := repo.Commit(feature, map[string]string{"side.txt": "side\n"})
	missing := strings.Repeat("deadbeef", 5)
	saveHead := func(head string) {
		t.Helper()
		snapshotWrite(t, f.M, project.ID, func(w *snapshotWriter) error {
			_, _, baseline, err := w.Target()
			if err != nil {
				return err
			}
			return w.PutTarget(head, baseline, nil)
		})
	}
	onTarget := func(commit string) bool {
		t.Helper()
		on, err := f.M.OnTarget(t.Context(), project.ID, commit)
		if err != nil {
			t.Fatalf("OnTarget(%s): %v", commit, err)
		}
		return on
	}

	saveHead(c3)
	if !onTarget(c1) {
		t.Error("OnTarget(ancestor) = false, want true")
	}
	if !onTarget(c3) {
		t.Error("OnTarget(saved head) = false, want true")
	}
	if onTarget(side) {
		t.Error("OnTarget(side branch) = true, want false")
	}
	if onTarget(missing) {
		t.Error("OnTarget(missing) = true, want false")
	}

	saveHead(c2)
	if onTarget(c3) {
		t.Error("OnTarget(c3) after saving older head c2 = true, want false")
	}
	if !onTarget(c2) {
		t.Error("OnTarget(c2) after saving head c2 = false, want true")
	}
	if !onTarget(c1) {
		t.Error("OnTarget(c1) after saving head c2 = false, want true")
	}
}

// TestOnTargetOnlyReadsRegisteredClone checks OnTarget runs the same git calls
// regardless of other clones and does not touch a hanging unrelated clone.
func TestOnTargetOnlyReadsRegisteredClone(t *testing.T) {
	t.Run("same git calls with unrelated clones", func(t *testing.T) {
		f := newFixture(t)
		const projectName = "example/on-target-scope"
		repo := f.Repo(projectName)
		clone := repo.Path()
		c1 := repo.RemoteHeads()["main"]
		c2 := repo.Commit(clone, map[string]string{"scope-2.txt": "2\n"})
		project := f.Register(projectName)
		snapshotWrite(t, f.M, project.ID, func(w *snapshotWriter) error {
			_, _, baseline, err := w.Target()
			if err != nil {
				return err
			}
			return w.PutTarget(c2, baseline, nil)
		})
		logPath := commitQueryLoggingGit(t, f)
		before := commitQueryCallCount(t, logPath)
		on, err := f.M.OnTarget(t.Context(), project.ID, c1)
		if err != nil || !on {
			t.Fatalf("OnTarget with one clone = %v, %v; want true, nil", on, err)
		}
		oneCloneCalls := commitQueryCallCount(t, logPath) - before
		if oneCloneCalls == 0 {
			t.Fatal("OnTarget with one clone ran no git commands")
		}

		otherOne := repo.Clone("on-target-scope/one")
		otherTwo := repo.Clone("on-target-scope/two")
		for _, other := range []string{otherOne, otherTwo} {
			if addErr := f.M.AddClone(f.DB, project.ID, other); addErr != nil {
				t.Fatalf("AddClone %s: %v", other, addErr)
			}
		}
		before = commitQueryCallCount(t, logPath)
		on, err = f.M.OnTarget(t.Context(), project.ID, c1)
		if err != nil || !on {
			t.Fatalf("OnTarget with three clones = %v, %v; want true, nil", on, err)
		}
		manyCloneCalls := commitQueryCallCount(t, logPath) - before
		if manyCloneCalls != oneCloneCalls {
			t.Errorf("git calls with 1 clone = %d, with 3 clones = %d; want equal", oneCloneCalls, manyCloneCalls)
		}
		for _, line := range commitQueryLogLines(t, logPath) {
			if strings.Contains(line, otherOne) || strings.Contains(line, otherTwo) {
				t.Errorf("OnTarget ran git in unrelated clone: %s", line)
			}
		}
	})

	t.Run("hangs only in a session clone", func(t *testing.T) {
		f := newFixture(t)
		const projectName = "example/on-target-hang"
		repo := f.Repo(projectName)
		clone := repo.Path()
		c1 := repo.RemoteHeads()["main"]
		c2 := repo.Commit(clone, map[string]string{"hang-2.txt": "2\n"})
		project := f.Register(projectName)
		snapshotWrite(t, f.M, project.ID, func(w *snapshotWriter) error {
			_, _, baseline, err := w.Target()
			if err != nil {
				return err
			}
			return w.PutTarget(c2, baseline, nil)
		})
		other := repo.Clone("on-target-hang/other")
		if err := f.M.AddClone(f.DB, project.ID, other); err != nil {
			t.Fatalf("AddClone other: %v", err)
		}
		marker := filepath.Join(t.TempDir(), "touched")
		f.M.git = git.New(git.Options{Git: commitQueryHangGit(t, other, marker), GH: f.Env.GH()})

		type outcome struct {
			on  bool
			err error
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		result := make(chan outcome, 1)
		go func() {
			on, err := f.M.OnTarget(ctx, project.ID, c1)
			result <- outcome{on: on, err: err}
		}()
		select {
		case got := <-result:
			if got.err != nil || !got.on {
				t.Fatalf("OnTarget = %v, %v; want true, nil", got.on, got.err)
			}
		case <-time.After(3 * time.Second):
			cancel()
			<-result
			t.Fatal("OnTarget waited on an unrelated session clone")
		}
		if _, err := os.Stat(marker); err == nil {
			t.Error("OnTarget invoked git in the unrelated session clone")
		}
	})
}

// TestNotReachableRelations checks NotReachable ordering, duplicates, missing
// commits, argument validation, force-pushed commits and constant git calls.
func TestNotReachableRelations(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/not-reachable"
	repo := f.Repo(projectName)
	clone := repo.Path()
	c1 := repo.RemoteHeads()["main"]
	project := f.Register(projectName)
	c2 := repo.Commit(clone, map[string]string{"reach-2.txt": "2\n"})
	c3 := repo.Commit(clone, map[string]string{"reach-3.txt": "3\n"})
	if _, err := repo.Git(clone, "branch", "feature/reach", c1); err != nil {
		t.Fatalf("create feature branch: %v", err)
	}
	feature := repo.Worktree(clone, "feature/reach")
	c4 := repo.Commit(feature, map[string]string{"feature.txt": "4\n"})
	other := repo.Clone("not-reachable/other")
	c5 := repo.Commit(other, map[string]string{"other-5.txt": "5\n"})
	if err := f.M.AddClone(f.DB, project.ID, other); err != nil {
		t.Fatalf("AddClone other: %v", err)
	}
	missing := strings.Repeat("deadbeef", 5)
	ctx := t.Context()

	t.Run("mixed reachability preserves spelling order and duplicates", func(t *testing.T) {
		input := []string{
			c1,
			commitQueryShort(c2),
			commitQueryShort(c4),
			missing,
			c4,
			commitQueryShort(c1),
			strings.ToUpper(commitQueryShort(c4)),
			missing,
			commitQueryShort(c3),
			c2,
		}
		want := []string{
			commitQueryShort(c4),
			missing,
			c4,
			strings.ToUpper(commitQueryShort(c4)),
			missing,
		}
		got, err := f.M.NotReachable(ctx, project.ID, c3, input)
		if err != nil {
			t.Fatalf("NotReachable: %v", err)
		}
		if !slices.Equal(got, want) {
			t.Errorf("NotReachable = %v, want %v", got, want)
		}
	})

	t.Run("all reachable", func(t *testing.T) {
		got, err := f.M.NotReachable(ctx, project.ID, c3, []string{c1, c2, c3})
		if err != nil {
			t.Fatalf("NotReachable: %v", err)
		}
		if len(got) != 0 {
			t.Errorf("NotReachable = %v, want empty", got)
		}
	})

	t.Run("empty list runs no git", func(t *testing.T) {
		realGit, err := exec.LookPath("git")
		if err != nil {
			t.Fatalf("look up git: %v", err)
		}
		logPath := filepath.Join(t.TempDir(), "git.log")
		script := registerFakeGit(t, fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %s
exec %s "$@"
`, originShellQuote(logPath), originShellQuote(realGit)))
		originalGit := f.M.git
		defer func() { f.M.git = originalGit }()
		f.M.git = git.New(git.Options{Git: script, GH: f.Env.GH()})
		got, err := f.M.NotReachable(ctx, project.ID, c3, nil)
		if err != nil {
			t.Fatalf("NotReachable empty: %v", err)
		}
		if len(got) != 0 {
			t.Errorf("NotReachable empty = %v, want empty", got)
		}
		_, err = f.M.NotReachable(ctx, ProjectID(999999), c3, nil)
		originRequireCode(t, err, apperr.UnknownProject)
		_, err = f.M.NotReachable(ctx, project.ID, "xyz", nil)
		appErr := originRequireCode(t, err, apperr.InvalidArgument)
		if !strings.Contains(appErr.Detail, "from") {
			t.Errorf("detail = %q, want from parameter name", appErr.Detail)
		}
		if data, readErr := os.ReadFile(logPath); readErr == nil && len(data) != 0 {
			t.Errorf("empty list ran git: %s", data)
		} else if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
			t.Fatalf("read git log: %v", readErr)
		}
	})

	t.Run("commit only in another unpushed clone", func(t *testing.T) {
		got, err := f.M.NotReachable(ctx, project.ID, c5, []string{c1, c2, c3})
		if err != nil {
			t.Fatalf("NotReachable with from in other clone: %v", err)
		}
		if !slices.Equal(got, []string{c2, c3}) {
			t.Errorf("NotReachable = %v, want [%s %s]", got, c2, c3)
		}
		segment, err := f.M.SegmentCommits(ctx, project.ID, c5, c1)
		if err != nil {
			t.Fatalf("SegmentCommits with tip in other clone: %v", err)
		}
		if !slices.Equal(segment, []string{c5}) {
			t.Errorf("SegmentCommits = %v, want [%s]", segment, c5)
		}
	})

	t.Run("from missing", func(t *testing.T) {
		_, err := f.M.NotReachable(ctx, project.ID, missing, []string{c1})
		appErr := originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, "from") || !strings.Contains(appErr.Detail, missing) {
			t.Errorf("detail = %q, want missing from %s", appErr.Detail, missing)
		}
	})

	t.Run("force push away and back", func(t *testing.T) {
		repo.Push(clone, "main")
		repo.ResetTarget(c1)
		got, err := f.M.NotReachable(ctx, project.ID, c1, []string{c3})
		if err != nil {
			t.Fatalf("NotReachable after force push: %v", err)
		}
		if !slices.Equal(got, []string{c3}) {
			t.Errorf("NotReachable after force push = %v, want [%s]", got, c3)
		}
		repo.ResetTarget(c3)
		got, err = f.M.NotReachable(ctx, project.ID, c3, []string{c3})
		if err != nil {
			t.Fatalf("NotReachable after restoring target: %v", err)
		}
		if len(got) != 0 {
			t.Errorf("NotReachable after restoring target = %v, want empty", got)
		}
	})

	t.Run("git calls do not grow with input size", func(t *testing.T) {
		realGit, err := exec.LookPath("git")
		if err != nil {
			t.Fatalf("look up git: %v", err)
		}
		logPath := filepath.Join(t.TempDir(), "git.log")
		script := registerFakeGit(t, fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %s
exec %s "$@"
`, originShellQuote(logPath), originShellQuote(realGit)))
		originalGit := f.M.git
		defer func() { f.M.git = originalGit }()
		f.M.git = git.New(git.Options{Git: script, GH: f.Env.GH()})
		callCount := func() int {
			data, err := os.ReadFile(logPath)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					return 0
				}
				t.Fatalf("read git log: %v", err)
			}
			return strings.Count(string(data), "\n")
		}

		if _, err := f.M.NotReachable(ctx, project.ID, c3, []string{c1, c4, missing}); err != nil {
			t.Fatalf("NotReachable 3: %v", err)
		}
		afterThree := callCount()
		many := make([]string, 3000)
		for i := range many {
			many[i] = fmt.Sprintf("%040x", i+1)
		}
		many[0] = c1
		many[1] = c4
		if _, err := f.M.NotReachable(ctx, project.ID, c3, many); err != nil {
			t.Fatalf("NotReachable 3000: %v", err)
		}
		afterMany := callCount()
		if afterThree != afterMany-afterThree {
			t.Errorf("git calls for 3 commits = %d, for 3000 = %d; want equal", afterThree, afterMany-afterThree)
		}
	})

	t.Run("validation and unknown project", func(t *testing.T) {
		_, err := f.M.NotReachable(ctx, project.ID, c3, []string{c1, "abcdef"})
		appErr := originRequireCode(t, err, apperr.InvalidArgument)
		if !strings.Contains(appErr.Detail, "commits[1]") {
			t.Errorf("detail = %q, want commits[1] parameter name", appErr.Detail)
		}
		_, err = f.M.NotReachable(ctx, project.ID, strings.Repeat("z", 7), []string{c1})
		appErr = originRequireCode(t, err, apperr.InvalidArgument)
		if !strings.Contains(appErr.Detail, "from") {
			t.Errorf("detail = %q, want from parameter name", appErr.Detail)
		}
		_, err = f.M.NotReachable(ctx, ProjectID(999999), c3, []string{c1})
		originRequireCode(t, err, apperr.UnknownProject)
	})
}

// TestNotReachableSegmentShallowClone checks a session's shallow clone is not
// used as an alternate object store, while a complete clone still resolves
// commits and history.
func TestNotReachableSegmentShallowClone(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/shallow-rule"
	repo := f.Repo(projectName)
	project := f.Register(projectName)
	c1 := repo.RemoteHeads()["main"]
	other := repo.Clone("shallow-rule/other")
	c2 := repo.Commit(other, map[string]string{"shallow-2.txt": "2\n"})
	repo.Push(other, "main")
	shallow := registerShallowClone(t, f, projectName)
	if err := f.M.AddClone(f.DB, project.ID, shallow); err != nil {
		t.Fatalf("AddClone shallow: %v", err)
	}
	ctx := t.Context()

	_, err := f.M.NotReachable(ctx, project.ID, c2, []string{c1})
	appErr := originRequireCode(t, err, apperr.ExternalUnavailable)
	if !strings.Contains(appErr.Detail, shallow) {
		t.Errorf("detail = %q, want shallow clone path %s", appErr.Detail, shallow)
	}
	_, err = f.M.SegmentCommits(ctx, project.ID, c2, c1)
	appErr = originRequireCode(t, err, apperr.ExternalUnavailable)
	if !strings.Contains(appErr.Detail, shallow) {
		t.Errorf("detail = %q, want shallow clone path %s", appErr.Detail, shallow)
	}
	missing := strings.Repeat("deadbeef", 5)
	_, err = f.M.SegmentCommits(ctx, project.ID, c1, missing)
	appErr = originRequireCode(t, err, apperr.ExternalUnavailable)
	if !strings.Contains(appErr.Detail, shallow) || !strings.Contains(appErr.Detail, "base") {
		t.Errorf("detail = %q, want shallow clone path %s and base", appErr.Detail, shallow)
	}

	full := repo.Clone("shallow-rule/full")
	if err = f.M.AddClone(f.DB, project.ID, full); err != nil {
		t.Fatalf("AddClone full: %v", err)
	}
	got, err := f.M.NotReachable(ctx, project.ID, c2, []string{c1})
	if err != nil {
		t.Fatalf("NotReachable with complete clone: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("NotReachable with complete clone = %v, want empty", got)
	}
	segment, err := f.M.SegmentCommits(ctx, project.ID, c2, c1)
	if err != nil {
		t.Fatalf("SegmentCommits with complete clone: %v", err)
	}
	if !slices.Equal(segment, []string{c2}) {
		t.Errorf("SegmentCommits with complete clone = %v, want [%s]", segment, c2)
	}
}

// TestSegmentCommitsRelations checks segment contents, merge commits, tip
// location, base validation and missing commits.
func TestSegmentCommitsRelations(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/segment"
	repo := f.Repo(projectName)
	clone := repo.Path()
	c1 := repo.RemoteHeads()["main"]
	project := f.Register(projectName)
	base := repo.Commit(clone, map[string]string{"base.txt": "base\n"})
	repo.Push(clone, "main")
	mainCommit := repo.Commit(clone, map[string]string{"main-1.txt": "main\n"})
	if _, err := repo.Git(clone, "branch", "feature/segment", base); err != nil {
		t.Fatalf("create feature branch: %v", err)
	}
	feature := repo.Worktree(clone, "feature/segment")
	front1 := repo.Commit(feature, map[string]string{"feature-1.txt": "1\n"})
	front2 := repo.Commit(feature, map[string]string{"feature-2.txt": "2\n"})
	ctx := t.Context()
	missing := strings.Repeat("cafebabe", 5)

	t.Run("one commit segment", func(t *testing.T) {
		got, err := f.M.SegmentCommits(ctx, project.ID, mainCommit, base)
		if err != nil {
			t.Fatalf("SegmentCommits one: %v", err)
		}
		if !slices.Equal(got, []string{mainCommit}) {
			t.Errorf("SegmentCommits one = %v, want [%s]", got, mainCommit)
		}
	})

	t.Run("tip before and after merge", func(t *testing.T) {
		before, err := f.M.SegmentCommits(ctx, project.ID, front2, base)
		if err != nil {
			t.Fatalf("SegmentCommits before merge: %v", err)
		}
		want := []string{front2, front1}
		if !slices.Equal(before, want) {
			t.Errorf("SegmentCommits before merge = %v, want %v", before, want)
		}
		if _, err = repo.Git(clone, "merge", "--no-ff", "-m", "merge feature", "feature/segment"); err != nil {
			t.Fatalf("merge feature: %v", err)
		}
		head, err := repo.Git(clone, "rev-parse", "HEAD")
		if err != nil {
			t.Fatalf("read merge commit: %v", err)
		}
		merge := strings.TrimSpace(head)
		after, err := f.M.SegmentCommits(ctx, project.ID, front2, base)
		if err != nil {
			t.Fatalf("SegmentCommits after merge: %v", err)
		}
		if !slices.Equal(after, before) {
			t.Errorf("SegmentCommits after merge = %v, want same as before %v", after, before)
		}

		segment, err := f.M.SegmentCommits(ctx, project.ID, merge, base)
		if err != nil {
			t.Fatalf("SegmentCommits merge: %v", err)
		}
		if len(segment) != 4 || segment[0] != merge {
			t.Errorf("SegmentCommits merge = %v, want 4 commits starting with %s", segment, merge)
		}
		for _, wantCommit := range []string{merge, mainCommit, front1, front2} {
			if !slices.Contains(segment, wantCommit) {
				t.Errorf("SegmentCommits merge = %v, missing %s", segment, wantCommit)
			}
		}
		for _, oldCommit := range []string{c1, base} {
			if slices.Contains(segment, oldCommit) {
				t.Errorf("SegmentCommits merge = %v, contains commit before base %s", segment, oldCommit)
			}
		}
	})

	t.Run("base is tip", func(t *testing.T) {
		_, err := f.M.SegmentCommits(ctx, project.ID, base, base)
		appErr := originRequireCode(t, err, apperr.InvalidArgument)
		if !strings.Contains(appErr.Detail, "base") || !strings.Contains(appErr.Detail, "tip") {
			t.Errorf("detail = %q, want base and tip names", appErr.Detail)
		}
		_, err = f.M.SegmentCommits(ctx, project.ID, base, commitQueryShort(base))
		originRequireCode(t, err, apperr.InvalidArgument)
	})

	t.Run("base is not ancestor", func(t *testing.T) {
		_, err := f.M.SegmentCommits(ctx, project.ID, mainCommit, front2)
		appErr := originRequireCode(t, err, apperr.InvalidArgument)
		if !strings.Contains(appErr.Detail, "ancestor") {
			t.Errorf("detail = %q, want ancestor reason", appErr.Detail)
		}
	})

	t.Run("missing base and tip", func(t *testing.T) {
		_, err := f.M.SegmentCommits(ctx, project.ID, mainCommit, missing)
		appErr := originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, "base") || !strings.Contains(appErr.Detail, missing) {
			t.Errorf("detail = %q, want missing base %s", appErr.Detail, missing)
		}
		_, err = f.M.SegmentCommits(ctx, project.ID, missing, base)
		appErr = originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, "tip") || !strings.Contains(appErr.Detail, missing) {
			t.Errorf("detail = %q, want missing tip %s", appErr.Detail, missing)
		}
	})

	t.Run("validation and unknown project", func(t *testing.T) {
		_, err := f.M.SegmentCommits(ctx, project.ID, "abcdef", base)
		appErr := originRequireCode(t, err, apperr.InvalidArgument)
		if !strings.Contains(appErr.Detail, "tip") {
			t.Errorf("detail = %q, want tip parameter name", appErr.Detail)
		}
		_, err = f.M.SegmentCommits(ctx, project.ID, base, "zzzzzzz")
		appErr = originRequireCode(t, err, apperr.InvalidArgument)
		if !strings.Contains(appErr.Detail, "base") {
			t.Errorf("detail = %q, want base parameter name", appErr.Detail)
		}
		_, err = f.M.SegmentCommits(ctx, project.ID, base, strings.Repeat("a", 65))
		appErr = originRequireCode(t, err, apperr.InvalidArgument)
		if !strings.Contains(appErr.Detail, "base") {
			t.Errorf("detail = %q, want base parameter name", appErr.Detail)
		}
		_, err = f.M.SegmentCommits(ctx, ProjectID(999999), base, base)
		originRequireCode(t, err, apperr.UnknownProject)
	})
}

// TestOpenClonesCommitQueryFailures checks registered clones that vanish or turn
// shallow fail all three queries, and unreadable other clones are skipped unless
// history is missing.
func TestOpenClonesCommitQueryFailures(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	missing := strings.Repeat("deadbeef", 5)

	t.Run("registered clone missing", func(t *testing.T) {
		const projectName = "example/fail-registered-missing"
		project := f.Register(projectName)
		repo := f.Repo(projectName)
		c1 := repo.RemoteHeads()["main"]
		other := repo.Clone("fail-missing/other")
		if err := f.M.AddClone(f.DB, project.ID, other); err != nil {
			t.Fatalf("AddClone other: %v", err)
		}
		if err := os.Rename(repo.Path(), repo.Path()+".gone"); err != nil {
			t.Fatalf("move registered clone: %v", err)
		}

		_, err := f.M.OnTarget(ctx, project.ID, c1)
		appErr := originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, "cannot open") || !strings.Contains(appErr.Detail, repo.Path()) {
			t.Errorf("OnTarget detail = %q, want unreadable clone %s", appErr.Detail, repo.Path())
		}
		_, err = f.M.NotReachable(ctx, project.ID, c1, []string{c1})
		appErr = originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, "cannot open") || !strings.Contains(appErr.Detail, repo.Path()) {
			t.Errorf("NotReachable detail = %q, want unreadable clone %s", appErr.Detail, repo.Path())
		}
		_, err = f.M.SegmentCommits(ctx, project.ID, c1, c1)
		appErr = originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, "cannot open") || !strings.Contains(appErr.Detail, repo.Path()) {
			t.Errorf("SegmentCommits detail = %q, want unreadable clone %s", appErr.Detail, repo.Path())
		}
	})

	t.Run("registered and other clone unreadable", func(t *testing.T) {
		const projectName = "example/fail-both-unreadable"
		project := f.Register(projectName)
		repo := f.Repo(projectName)
		c1 := repo.RemoteHeads()["main"]
		registered := repo.Path()
		other := repo.Clone("fail-both-unreadable/other")
		if err := f.M.AddClone(f.DB, project.ID, other); err != nil {
			t.Fatalf("AddClone other: %v", err)
		}
		realGit, err := exec.LookPath("git")
		if err != nil {
			t.Fatalf("look up git: %v", err)
		}
		const registeredReason = "registered clone unreadable"
		const otherReason = "other clone unreadable"
		script := registerFakeGit(t, fmt.Sprintf(`#!/bin/sh
dir=
want=
for arg in "$@"; do
  if [ -n "$want" ]; then
    if [ "$want" = C ]; then dir=$arg; fi
    want=
    continue
  fi
  case "$arg" in
    -C) want=C ;;
    -c) want=c ;;
  esac
done
case "$dir" in
  %s) printf '%%s\n' %s >&2; exit 1 ;;
  %s) printf '%%s\n' %s >&2; exit 1 ;;
esac
exec %s "$@"
`, originShellQuote(registered), originShellQuote("fatal: "+registeredReason),
			originShellQuote(other), originShellQuote("fatal: "+otherReason),
			originShellQuote(realGit)))
		original := f.M.git
		defer func() { f.M.git = original }()
		f.M.git = git.New(git.Options{Git: script, GH: f.Env.GH()})

		set := commitQueryOpenClones(t, f.M, project.ID)
		if set.registered != "" {
			t.Errorf("registered = %q, want empty", set.registered)
		}
		if !slices.Contains(set.unreadable, registered) || !slices.Contains(set.unreadable, other) {
			t.Fatalf("unreadable = %v, want both %s and %s", set.unreadable, registered, other)
		}

		cases := []struct {
			name string
			call func() error
		}{
			{"OnTarget", func() error {
				_, err := f.M.OnTarget(ctx, project.ID, c1)
				return err
			}},
			{"NotReachable", func() error {
				_, err := f.M.NotReachable(ctx, project.ID, c1, []string{c1})
				return err
			}},
			{"SegmentCommits", func() error {
				_, err := f.M.SegmentCommits(ctx, project.ID, c1, c1)
				return err
			}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				appErr := originRequireCode(t, tc.call(), apperr.ExternalUnavailable)
				if !strings.Contains(appErr.Detail, "cannot open") ||
					!strings.Contains(appErr.Detail, registered) ||
					!strings.Contains(appErr.Detail, registeredReason) {
					t.Errorf("detail = %q, want registered clone %s and reason %q", appErr.Detail, registered, registeredReason)
				}
				if strings.Contains(appErr.Detail, other) || strings.Contains(appErr.Detail, otherReason) {
					t.Errorf("detail = %q, must not name other unreadable clone %s", appErr.Detail, other)
				}
			})
		}
	})

	t.Run("empty registered clone hides other clones", func(t *testing.T) {
		const projectName = "example/fail-empty-registered-others"
		const receiverName = "example/fail-empty-receiver"
		project := f.Register(projectName)
		repo := f.Repo(projectName)
		c1 := repo.RemoteHeads()["main"]
		registered := repo.Path()
		readable := repo.Clone("fail-empty-others/readable")
		if err := f.M.AddClone(f.DB, project.ID, readable); err != nil {
			t.Fatalf("AddClone readable: %v", err)
		}
		gone := filepath.Join(t.TempDir(), "gone-other")
		if err := f.M.AddClone(f.DB, project.ID, gone); err != nil {
			t.Fatalf("AddClone gone: %v", err)
		}
		receiver := f.Register(receiverName)
		if err := f.M.AddClone(f.DB, receiver.ID, registered); err != nil {
			t.Fatalf("AddClone registered to receiver: %v", err)
		}

		cases := []struct {
			name string
			call func() error
		}{
			{"OnTarget", func() error {
				_, err := f.M.OnTarget(ctx, project.ID, c1)
				return err
			}},
			{"NotReachable", func() error {
				_, err := f.M.NotReachable(ctx, project.ID, c1, []string{c1})
				return err
			}},
			{"SegmentCommits", func() error {
				_, err := f.M.SegmentCommits(ctx, project.ID, c1, c1)
				return err
			}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				appErr := originRequireCode(t, tc.call(), apperr.ExternalUnavailable)
				if appErr.Detail != emptyRegisteredCloneDetail {
					t.Errorf("detail = %q, want %q", appErr.Detail, emptyRegisteredCloneDetail)
				}
				for _, path := range []string{readable, gone, registered} {
					if strings.Contains(appErr.Detail, path) {
						t.Errorf("detail = %q, must not list clone path %s", appErr.Detail, path)
					}
				}
			})
		}
	})

	t.Run("registered clone shallow", func(t *testing.T) {
		const projectName = "example/fail-registered-shallow"
		project := f.Register(projectName)
		repo := f.Repo(projectName)
		c1 := repo.RemoteHeads()["main"]
		shallow := registerShallowClone(t, f, projectName)
		if err := f.DB.Exec(`UPDATE projects SET clone = ? WHERE id = ?`, shallow, project.ID).Error; err != nil {
			t.Fatalf("replace registered clone: %v", err)
		}

		_, err := f.M.OnTarget(ctx, project.ID, c1)
		appErr := originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, "shallow clone") || !strings.Contains(appErr.Detail, shallow) {
			t.Errorf("OnTarget detail = %q, want shallow clone %s", appErr.Detail, shallow)
		}
		_, err = f.M.NotReachable(ctx, project.ID, c1, []string{c1})
		appErr = originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, "shallow clone") || !strings.Contains(appErr.Detail, shallow) {
			t.Errorf("NotReachable detail = %q, want shallow clone %s", appErr.Detail, shallow)
		}
		_, err = f.M.SegmentCommits(ctx, project.ID, c1, c1)
		appErr = originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, "shallow clone") || !strings.Contains(appErr.Detail, shallow) {
			t.Errorf("SegmentCommits detail = %q, want shallow clone %s", appErr.Detail, shallow)
		}
	})

	t.Run("other clone unreadable", func(t *testing.T) {
		const projectName = "example/fail-other-missing"
		repo := f.Repo(projectName)
		clone := repo.Path()
		c1 := repo.RemoteHeads()["main"]
		project := f.Register(projectName)
		c2 := repo.Commit(clone, map[string]string{"other-missing-2.txt": "2\n"})
		gone := filepath.Join(t.TempDir(), "gone-other")
		if err := f.M.AddClone(f.DB, project.ID, gone); err != nil {
			t.Fatalf("AddClone unreadable: %v", err)
		}

		set := commitQueryOpenClones(t, f.M, project.ID)
		if !slices.Equal(set.unreadable, []string{gone}) {
			t.Errorf("unreadable = %v, want %v", set.unreadable, []string{gone})
		}
		on, err := f.M.onTargetAt(ctx, set, c2, c1)
		if err != nil || !on {
			t.Errorf("onTargetAt ancestor = %v, %v; want true, nil", on, err)
		}
		on, err = f.M.onTargetAt(ctx, set, c2, missing)
		if err != nil || on {
			t.Errorf("onTargetAt missing = %v, %v; want false, nil", on, err)
		}
		got, err := f.M.NotReachable(ctx, project.ID, c2, []string{c1, c2})
		if err != nil || len(got) != 0 {
			t.Errorf("NotReachable = %v, %v; want empty, nil", got, err)
		}
		segment, err := f.M.SegmentCommits(ctx, project.ID, c2, c1)
		if err != nil || !slices.Equal(segment, []string{c2}) {
			t.Errorf("SegmentCommits = %v, %v; want [%s], nil", segment, err, c2)
		}

		_, err = f.M.NotReachable(ctx, project.ID, missing, []string{c1})
		appErr := originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, gone) || !strings.Contains(appErr.Detail, "from") {
			t.Errorf("NotReachable detail = %q, want unreadable clone %s and from", appErr.Detail, gone)
		}
		_, err = f.M.SegmentCommits(ctx, project.ID, c2, missing)
		appErr = originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, gone) || !strings.Contains(appErr.Detail, "base") {
			t.Errorf("SegmentCommits base detail = %q, want unreadable clone %s and base", appErr.Detail, gone)
		}
		_, err = f.M.SegmentCommits(ctx, project.ID, missing, c1)
		appErr = originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, gone) || !strings.Contains(appErr.Detail, "tip") {
			t.Errorf("SegmentCommits tip detail = %q, want unreadable clone %s and tip", appErr.Detail, gone)
		}
	})

	t.Run("git executable missing", func(t *testing.T) {
		const projectName = "example/fail-git-missing"
		repo := f.Repo(projectName)
		project := f.Register(projectName)
		c1 := repo.RemoteHeads()["main"]
		original := f.M.git
		defer func() { f.M.git = original }()
		missingGit := filepath.Join(t.TempDir(), "no-such-git")
		f.M.git = git.New(git.Options{Git: missingGit, GH: f.Env.GH()})
		reason := "cannot run git command"

		_, err := f.M.OnTarget(ctx, project.ID, c1)
		appErr := originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, repo.Path()) || !strings.Contains(appErr.Detail, reason) {
			t.Errorf("OnTarget detail = %q, want %s and %q", appErr.Detail, repo.Path(), reason)
		}
		_, err = f.M.NotReachable(ctx, project.ID, c1, []string{c1})
		appErr = originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, repo.Path()) || !strings.Contains(appErr.Detail, reason) {
			t.Errorf("NotReachable detail = %q, want %s and %q", appErr.Detail, repo.Path(), reason)
		}
		_, err = f.M.SegmentCommits(ctx, project.ID, c1, c1)
		appErr = originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, repo.Path()) || !strings.Contains(appErr.Detail, reason) {
			t.Errorf("SegmentCommits detail = %q, want %s and %q", appErr.Detail, repo.Path(), reason)
		}
	})
}

// TestCommitQueriesEmptyRegisteredClone checks fetchTarget and the three
// relationship queries fail with the registration sentence when another
// project took the registered clone.
func TestCommitQueriesEmptyRegisteredClone(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/empty-relations"
	project := f.Register(projectName)
	repo := f.Repo(projectName)
	registered := repo.Path()
	c1 := repo.RemoteHeads()["main"]
	other := repo.Clone("empty-relations/other")
	local := repo.Commit(other, map[string]string{"empty-other.txt": "x\n"})
	if err := f.M.AddClone(f.DB, project.ID, other); err != nil {
		t.Fatalf("AddClone other: %v", err)
	}
	const receiverName = "example/empty-relations-receiver"
	receiver := f.Register(receiverName)
	if err := f.M.AddClone(f.DB, receiver.ID, registered); err != nil {
		t.Fatalf("AddClone registered path to receiver: %v", err)
	}
	const want = "the registered clone already belongs to another project; register it again with a new path"
	ctx := t.Context()
	cases := []struct {
		name string
		call func() error
	}{
		{"fetchTarget", func() error { return f.M.fetchTarget(ctx, project.ID) }},
		{"OnTarget", func() error {
			_, err := f.M.OnTarget(ctx, project.ID, local)
			return err
		}},
		{"NotReachable", func() error {
			_, err := f.M.NotReachable(ctx, project.ID, local, []string{local})
			return err
		}},
		{"SegmentCommits", func() error {
			_, err := f.M.SegmentCommits(ctx, project.ID, local, c1)
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			appErr := originRequireCode(t, tc.call(), apperr.ExternalUnavailable)
			if appErr.Detail != want {
				t.Errorf("detail = %q, want %q", appErr.Detail, want)
			}
			if strings.Contains(appErr.Detail, other) || strings.Contains(appErr.Detail, receiverName) {
				t.Errorf("detail = %q, must not name another clone or project", appErr.Detail)
			}
		})
	}
}

// TestOnTargetNotReachableSegmentTimeout checks each query returns an error when
// a git command hangs past the 30-second injected-clock limit.
func TestOnTargetNotReachableSegmentTimeout(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/timeout"
	repo := f.Repo(projectName)
	project := f.Register(projectName)
	c1 := repo.RemoteHeads()["main"]
	cases := []struct {
		name string
		call func(context.Context) error
	}{
		{"OnTarget", func(ctx context.Context) error {
			_, err := f.M.OnTarget(ctx, project.ID, c1)
			return err
		}},
		{"NotReachable", func(ctx context.Context) error {
			_, err := f.M.NotReachable(ctx, project.ID, c1, []string{c1})
			return err
		}},
		{"SegmentCommits", func(ctx context.Context) error {
			_, err := f.M.SegmentCommits(ctx, project.ID, c1, c1)
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			marker := filepath.Join(t.TempDir(), "started")
			script := registerFakeGit(t, fmt.Sprintf(`#!/bin/sh
printf 'started' > %s
exec sleep 30
`, originShellQuote(marker)))
			f.M.git = git.New(git.Options{Git: script, GH: f.Env.GH()})
			drainClockWaiters(t, f)
			result := make(chan error, 1)
			go func() {
				result <- tc.call(context.Background())
			}()
			originWaitFor(t, tc.name+" git start", func() bool {
				_, err := os.Stat(marker)
				return err == nil
			})
			originWaitFor(t, tc.name+" deadline", func() bool {
				return f.Clock.Waiters() > 0
			})
			before := f.Clock.Waiters()
			if before != 1 {
				t.Fatalf("query registered %d deadline waiters, want 1", before)
			}
			f.Clock.Advance(29 * time.Second)
			if got := f.Clock.Waiters(); got != before {
				t.Errorf("clock waiters one second before the 30-second limit = %d, want %d", got, before)
			}
			f.Clock.Advance(time.Second)
			select {
			case err := <-result:
				appErr := originRequireCode(t, err, apperr.ExternalUnavailable)
				if !strings.Contains(appErr.Detail, "timed out") {
					t.Errorf("detail = %q, want timeout reason", appErr.Detail)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("query did not return after deadline")
			}
		})
	}
}
