package external

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external/git"
	"github.com/wangzw/devflow/internal/testkit/sandbox"
)

func blameLines(lines ...string) string {
	return strings.Join(lines, "\n") + "\n"
}

func blameProject(t *testing.T, f *fixture, name string) (*sandbox.Repo, Project) {
	t.Helper()
	repo := f.Repo(name)
	project := f.Register(name)
	return repo, project
}

func blameRequireResult(t *testing.T, label string, got []Blamed, want map[string]int) {
	t.Helper()
	if got == nil {
		t.Errorf("%s = nil, want a non-nil slice", label)
		return
	}
	if len(want) == 0 {
		if len(got) != 0 {
			t.Errorf("%s = %+v, want empty", label, got)
		}
		return
	}
	counts := make(map[string]int, len(got))
	for i, item := range got {
		if item.Lines <= 0 {
			t.Errorf("%s[%d].Lines = %d, want positive", label, i, item.Lines)
		}
		if len(item.Commit) != 40 && len(item.Commit) != 64 {
			t.Errorf("%s[%d].Commit = %q, want full commit ID", label, i, item.Commit)
		}
		if item.Commit != strings.ToLower(item.Commit) {
			t.Errorf("%s[%d].Commit = %q, want lowercase", label, i, item.Commit)
		}
		if _, duplicate := counts[item.Commit]; duplicate {
			t.Errorf("%s repeats commit %s", label, item.Commit)
		}
		counts[item.Commit] = item.Lines
		if i > 0 {
			prev := got[i-1]
			if prev.Lines < item.Lines || (prev.Lines == item.Lines && prev.Commit >= item.Commit) {
				t.Errorf("%s order = %+v, want lines descending and commit ascending on ties", label, got)
			}
		}
	}
	if !reflect.DeepEqual(counts, want) {
		t.Errorf("%s = %+v (counts %v), want %v", label, got, counts, want)
	}
}

func blameRepoGit(t *testing.T, repo *sandbox.Repo, dir string, args ...string) string {
	t.Helper()
	out, err := repo.Git(dir, args...)
	if err != nil {
		t.Fatalf("git %s: %v", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(out)
}

func blameRealGit(t *testing.T) string {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("look up git: %v", err)
	}
	return realGit
}

func blameInstallGit(t *testing.T, f *fixture, body string) {
	t.Helper()
	script := registerFakeGit(t, body)
	original := f.M.git
	f.M.git = git.New(git.Options{Git: script, GH: f.Env.GH()})
	t.Cleanup(func() { f.M.git = original })
}

func blameInstallLoggingGit(t *testing.T, f *fixture, logPath string) {
	t.Helper()
	body := fmt.Sprintf(`#!/bin/sh
printf 'CALL|%%s|ALT|%%s\n' "$*" "$GIT_ALTERNATE_OBJECT_DIRECTORIES" >> %s
exec %s "$@"
`, originShellQuote(logPath), originShellQuote(blameRealGit(t)))
	blameInstallGit(t, f, body)
}

func blameReadLog(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatalf("read git log: %v", err)
	}
	text := strings.TrimRight(string(data), "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

func blameHangGitBody(realGit, marker, pidfile, match string) string {
	return fmt.Sprintf(`#!/bin/sh
for arg in "$@"; do
  if [ "$arg" = %s ]; then
    printf 'started' > %s
    printf '%%s\n' "$$" > %s
    exec sleep 30
  fi
done
exec %s "$@"
`, originShellQuote(match), originShellQuote(marker), originShellQuote(pidfile), originShellQuote(realGit))
}

func blameWaitStarted(t *testing.T, marker, pidfile string) int {
	t.Helper()
	originWaitFor(t, "hanging git start", func() bool {
		if _, err := os.Stat(marker); err != nil {
			return false
		}
		data, err := os.ReadFile(pidfile)
		if err != nil {
			return false
		}
		_, err = strconv.Atoi(strings.TrimSpace(string(data)))
		return err == nil
	})
	data, err := os.ReadFile(pidfile)
	if err != nil {
		t.Fatalf("read hanging git pid: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatalf("parse hanging git pid %q: %v", string(data), err)
	}
	return pid
}

func blameRequireTimeout(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, ErrBlameTimeout) {
		t.Fatalf("error %v does not wrap ErrBlameTimeout", err)
	}
	appErr := originRequireCode(t, err, apperr.ExternalUnavailable)
	if appErr.Detail != "timed out (30 seconds)" {
		t.Errorf("detail = %q, want %q", appErr.Detail, "timed out (30 seconds)")
	}
	for _, unwanted := range []string{"context deadline exceeded", string(apperr.ExternalUnavailable)} {
		if strings.Contains(appErr.Detail, unwanted) {
			t.Errorf("detail = %q, must not contain %q", appErr.Detail, unwanted)
		}
	}
}

// TestBlameWritersSortedAndSummed checks that a fix changing and deleting lines
// written by several commits sums each writer and orders equal counts by commit ID.
func TestBlameWritersSortedAndSummed(t *testing.T) {
	f := newFixture(t)
	repo, project := blameProject(t, f, "example/blame-writers")
	clone := repo.Path()
	base := repo.Commit(clone, map[string]string{
		"code.txt": blameLines(
			"a01", "a02", "a03", "a04", "a05", "a06",
			"a07", "a08", "a09", "a10", "a11", "a12",
		),
	})
	writerB := repo.Commit(clone, map[string]string{
		"code.txt": blameLines(
			"a01", "b02", "a03", "a04", "a05", "a06",
			"b07", "a08", "a09", "a10", "a11", "a12",
		),
	})
	writerC := repo.Commit(clone, map[string]string{
		"code.txt": blameLines(
			"a01", "b02", "a03", "c04", "a05", "a06",
			"b07", "a08", "c09", "a10", "a11", "a12",
		),
	})
	target := repo.Commit(clone, map[string]string{
		"code.txt": blameLines(
			"fix01", "fix02", "fix04", "a06", "fix07",
			"a08", "fix09", "a10", "a11", "a12",
		),
	})

	got, err := f.M.Blame(t.Context(), project.ID, target)
	if err != nil {
		t.Fatalf("Blame: %v", err)
	}
	blameRequireResult(t, "Blame", got, map[string]int{
		base:    3,
		writerB: 2,
		writerC: 2,
	})
	if len(got) == 0 || got[0].Commit != base {
		t.Errorf("Blame = %+v, want %s first with 3 lines", got, base)
	}
	total := 0
	for _, item := range got {
		total += item.Lines
	}
	if total != 7 {
		t.Errorf("Blame total lines = %d, want 7", total)
	}
}

// TestBlameEdgeChanges checks added-only, whitespace-only, binary, rename and submodule commits.
func TestBlameEdgeChanges(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()

	t.Run("added only", func(t *testing.T) {
		repo, project := blameProject(t, f, "example/blame-added")
		clone := repo.Path()
		repo.Commit(clone, map[string]string{"exist.txt": blameLines("e1", "e2")})
		target := repo.Commit(clone, map[string]string{
			"exist.txt": blameLines("e1", "e2", "e3", "e4"),
			"new.txt":   blameLines("n1", "n2"),
		})
		got, err := f.M.Blame(ctx, project.ID, target)
		if err != nil {
			t.Fatalf("Blame added only: %v", err)
		}
		blameRequireResult(t, "Blame added only", got, nil)
	})

	t.Run("whitespace only", func(t *testing.T) {
		repo, project := blameProject(t, f, "example/blame-whitespace")
		clone := repo.Path()
		repo.Commit(clone, map[string]string{"space.txt": "alpha beta\nsecond line\nthird line\n"})
		target := repo.Commit(clone, map[string]string{"space.txt": "alpha    beta\nsecond\tline\nthird line\n"})
		got, err := f.M.Blame(ctx, project.ID, target)
		if err != nil {
			t.Fatalf("Blame whitespace only: %v", err)
		}
		blameRequireResult(t, "Blame whitespace only", got, nil)
	})

	t.Run("binary", func(t *testing.T) {
		repo, project := blameProject(t, f, "example/blame-binary")
		clone := repo.Path()
		repo.Commit(clone, map[string]string{"blob.bin": string([]byte{0x00, 0x01, 0x02, 0x03})})
		target := repo.Commit(clone, map[string]string{"blob.bin": string([]byte{0x00, 0x01, 0x02, 0x03, 0x04})})
		got, err := f.M.Blame(ctx, project.ID, target)
		if err != nil {
			t.Fatalf("Blame binary: %v", err)
		}
		blameRequireResult(t, "Blame binary", got, nil)
	})

	t.Run("rename with edits", func(t *testing.T) {
		repo, project := blameProject(t, f, "example/blame-rename")
		clone := repo.Path()
		base := repo.Commit(clone, map[string]string{
			"old name.txt": blameLines(
				"r01", "r02", "r03", "r04", "r05",
				"r06", "r07", "r08", "r09", "r10",
			),
		})
		writerB := repo.Commit(clone, map[string]string{
			"old name.txt": blameLines(
				"r01", "B02", "r03", "r04", "r05",
				"r06", "r07", "r08", "r09", "r10",
			),
		})
		if _, err := repo.Git(clone, "mv", "old name.txt", "new name.txt"); err != nil {
			t.Fatalf("mv: %v", err)
		}
		target := repo.Commit(clone, map[string]string{
			"new name.txt": blameLines(
				"r01", "C02", "r03", "r04", "r05",
				"r06", "r07", "r08", "r10",
			),
		})
		got, err := f.M.Blame(ctx, project.ID, target)
		if err != nil {
			t.Fatalf("Blame rename: %v", err)
		}
		blameRequireResult(t, "Blame rename", got, map[string]int{
			writerB: 1,
			base:    1,
		})
	})

	t.Run("submodule", func(t *testing.T) {
		repo, project := blameProject(t, f, "example/blame-submodule")
		clone := repo.Path()
		root := repo.RemoteHeads()["main"]
		subSecond := repo.Commit(clone, map[string]string{"sub-work.txt": "work\n"})
		if _, err := repo.Git(clone, "update-index", "--add", "--cacheinfo", "160000,"+root+",sub"); err != nil {
			t.Fatalf("add gitlink: %v", err)
		}
		if _, err := repo.Git(clone, "commit", "-q", "-m", "add submodule"); err != nil {
			t.Fatalf("commit add submodule: %v", err)
		}
		if _, err := repo.Git(clone, "update-index", "--cacheinfo", "160000,"+subSecond+",sub"); err != nil {
			t.Fatalf("update gitlink: %v", err)
		}
		if _, err := repo.Git(clone, "commit", "-q", "-m", "update submodule"); err != nil {
			t.Fatalf("commit update submodule: %v", err)
		}
		target := blameRepoGit(t, repo, clone, "rev-parse", "HEAD")
		got, err := f.M.Blame(ctx, project.ID, target)
		if err != nil {
			t.Fatalf("Blame submodule: %v", err)
		}
		blameRequireResult(t, "Blame submodule", got, nil)
	})
}

// TestBlameRejectionsAndRoot checks merge, missing, unknown, malformed and root commits.
func TestBlameRejectionsAndRoot(t *testing.T) {
	f := newFixture(t)

	t.Run("merge commit", func(t *testing.T) {
		repo, project := blameProject(t, f, "example/blame-merge")
		clone := repo.Path()
		featureDir := repo.Worktree(clone, "feature")
		feature := repo.Commit(featureDir, map[string]string{"feature.txt": "feature\n"})
		repo.Commit(clone, map[string]string{"main.txt": "main\n"})
		if _, err := repo.Git(clone, "merge", "--no-ff", "-q", "-m", "merge feature", feature); err != nil {
			t.Fatalf("merge feature: %v", err)
		}
		merge := blameRepoGit(t, repo, clone, "rev-parse", "HEAD")
		_, err := f.M.Blame(t.Context(), project.ID, merge)
		appErr := originRequireCode(t, err, apperr.InvalidArgument)
		if appErr.Detail != "merge commit" {
			t.Errorf("detail = %q, want %q", appErr.Detail, "merge commit")
		}
	})

	t.Run("missing commit with readable clones", func(t *testing.T) {
		repo, project := blameProject(t, f, "example/blame-missing")
		other := repo.Clone("blame-missing-other")
		if err := f.M.AddClone(f.DB, project.ID, other); err != nil {
			t.Fatalf("AddClone other: %v", err)
		}
		missing := strings.Repeat("deadbeef", 5)
		_, err := f.M.Blame(t.Context(), project.ID, missing)
		appErr := originRequireCode(t, err, apperr.InvalidArgument)
		if appErr.Detail != "commit no longer exists" {
			t.Errorf("detail = %q, want %q", appErr.Detail, "commit no longer exists")
		}
	})

	t.Run("missing commit with readable shallow clone", func(t *testing.T) {
		const name = "example/blame-missing-shallow"
		_, project := blameProject(t, f, name)
		shallow := registerShallowClone(t, f, name)
		if err := f.M.AddClone(f.DB, project.ID, shallow); err != nil {
			t.Fatalf("AddClone shallow: %v", err)
		}
		missing := strings.Repeat("deadbeef", 5)
		_, err := f.M.Blame(t.Context(), project.ID, missing)
		appErr := originRequireCode(t, err, apperr.InvalidArgument)
		if appErr.Detail != "commit no longer exists" {
			t.Errorf("detail = %q, want %q", appErr.Detail, "commit no longer exists")
		}
	})

	t.Run("unknown project", func(t *testing.T) {
		repo, _ := blameProject(t, f, "example/blame-unknown")
		root := repo.RemoteHeads()["main"]
		_, err := f.M.Blame(t.Context(), ProjectID(999999), root)
		originRequireCode(t, err, apperr.UnknownProject)
		_, err = f.M.Blame(t.Context(), ProjectID(999999), "zzzzzzz")
		originRequireCode(t, err, apperr.UnknownProject)
	})

	t.Run("invalid spellings", func(t *testing.T) {
		_, project := blameProject(t, f, "example/blame-invalid")
		cases := []struct {
			name   string
			commit string
			detail string
		}{
			{"empty", "", `parameter commit must be a 7 to 64 digit hexadecimal commit ID: ""`},
			{"too short", "abcdef", `parameter commit must be a 7 to 64 digit hexadecimal commit ID: "abcdef"`},
			{"too long", strings.Repeat("a", 65), fmt.Sprintf(`parameter commit must be a 7 to 64 digit hexadecimal commit ID: %q`, strings.Repeat("a", 65))},
			{"non hex", "zzzzzzz", `parameter commit is not a hexadecimal commit ID: "zzzzzzz"`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				_, err := f.M.Blame(t.Context(), project.ID, tc.commit)
				appErr := originRequireCode(t, err, apperr.InvalidArgument)
				if appErr.Detail != tc.detail {
					t.Errorf("detail = %q, want %q", appErr.Detail, tc.detail)
				}
			})
		}
	})

	t.Run("invalid spelling skips clone checks", func(t *testing.T) {
		_, project := blameProject(t, f, "example/blame-invalid-no-git")
		logPath := filepath.Join(t.TempDir(), "git.log")
		blameInstallLoggingGit(t, f, logPath)
		_, err := f.M.Blame(t.Context(), project.ID, "zzzzzzz")
		appErr := originRequireCode(t, err, apperr.InvalidArgument)
		want := `parameter commit is not a hexadecimal commit ID: "zzzzzzz"`
		if appErr.Detail != want {
			t.Errorf("detail = %q, want %q", appErr.Detail, want)
		}
		if calls := blameReadLog(t, logPath); len(calls) != 0 {
			t.Errorf("git calls for malformed commit = %v, want none", calls)
		}
	})

	t.Run("root commit and short uppercase", func(t *testing.T) {
		repo, project := blameProject(t, f, "example/blame-root")
		clone := repo.Path()
		root := repo.RemoteHeads()["main"]
		got, err := f.M.Blame(t.Context(), project.ID, root)
		if err != nil {
			t.Fatalf("Blame root: %v", err)
		}
		blameRequireResult(t, "Blame root", got, nil)

		target := repo.Commit(clone, map[string]string{"README.md": "changed\n"})
		got, err = f.M.Blame(t.Context(), project.ID, strings.ToUpper(target[:10]))
		if err != nil {
			t.Fatalf("Blame short uppercase: %v", err)
		}
		blameRequireResult(t, "Blame short uppercase", got, map[string]int{root: 1})
	})
}

// TestBlameAmbiguousPrefix checks that an abbreviated commit ID matching
// several commits reports an ambiguous commit ID instead of a missing commit.
func TestBlameAmbiguousPrefix(t *testing.T) {
	f := newFixture(t)
	const name = "example/blame-ambiguous"
	repo := f.Repo(name)
	project := f.Register(name)
	clone := repo.Path()
	first, second, prefix := resolveCollisionForTest(t, repo, clone)
	if len(prefix) != 7 || first[:7] != prefix || second[:7] != prefix || first == second {
		t.Fatalf("collision helper returned %s, %s, prefix %q; want two commits sharing a 7-character prefix", first, second, prefix)
	}

	_, err := f.M.Blame(t.Context(), project.ID, prefix)
	appErr := originRequireCode(t, err, apperr.InvalidArgument)
	if appErr.Detail != "ambiguous commit id" {
		t.Errorf("detail = %q, want %q", appErr.Detail, "ambiguous commit id")
	}
}

// TestBlameAlternateObjects checks that a commit only in another complete clone is blamed through its object store.
func TestBlameAlternateObjects(t *testing.T) {
	f := newFixture(t)
	repo, project := blameProject(t, f, "example/blame-alternate")
	clone := repo.Path()
	base := repo.Commit(clone, map[string]string{
		"f.txt": blameLines("l1", "l2", "l3", "l4", "l5"),
	})
	repo.Push(clone, "main")
	other := repo.Clone("blame-alternate-other")
	fix := repo.Commit(other, map[string]string{
		"f.txt": blameLines("l1", "X2", "l3", "l5"),
	})
	if err := f.M.AddClone(f.DB, project.ID, other); err != nil {
		t.Fatalf("AddClone other: %v", err)
	}
	logPath := filepath.Join(t.TempDir(), "git.log")
	blameInstallLoggingGit(t, f, logPath)

	got, err := f.M.Blame(t.Context(), project.ID, fix)
	if err != nil {
		t.Fatalf("Blame alternate: %v", err)
	}
	blameRequireResult(t, "Blame alternate", got, map[string]int{base: 2})

	foundBlame := false
	wantAlt := filepath.Join(other, ".git", "objects")
	for _, line := range blameReadLog(t, logPath) {
		parts := strings.SplitN(line, "|ALT|", 2)
		if len(parts) != 2 {
			continue
		}
		call := strings.TrimPrefix(parts[0], "CALL|")
		if !strings.Contains(call, " blame ") {
			continue
		}
		foundBlame = true
		if !strings.Contains(call, "-C "+clone) {
			t.Errorf("blame call = %q, want execution in registered clone %s", call, clone)
		}
		if !strings.Contains(parts[1], wantAlt) {
			t.Errorf("blame alternates = %q, want other clone objects %s", parts[1], wantAlt)
		}
	}
	if !foundBlame {
		t.Fatal("no git blame call recorded")
	}
}

// TestBlameUnavailableAndRecovery checks shallow, unreadable and failed git calls and retry after recovery.
func TestBlameUnavailableAndRecovery(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()

	t.Run("registered clone is shallow", func(t *testing.T) {
		const name = "example/blame-registered-shallow"
		repo, project := blameProject(t, f, name)
		clone := repo.Path()
		base := repo.Commit(clone, map[string]string{"s.txt": blameLines("s1", "s2", "s3")})
		target := repo.Commit(clone, map[string]string{"s.txt": blameLines("s1", "X2", "s3")})
		shallow := registerShallowClone(t, f, name)
		if err := f.DB.Exec(`UPDATE projects SET clone = ? WHERE id = ?`, shallow, project.ID).Error; err != nil {
			t.Fatalf("replace registered clone: %v", err)
		}
		_, err := f.M.Blame(ctx, project.ID, target)
		appErr := originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, "shallow clone") || !strings.Contains(appErr.Detail, shallow) {
			t.Errorf("detail = %q, want shallow clone %s", appErr.Detail, shallow)
		}
		if err = f.DB.Exec(`UPDATE projects SET clone = ? WHERE id = ?`, clone, project.ID).Error; err != nil {
			t.Fatalf("restore registered clone: %v", err)
		}
		got, err := f.M.Blame(ctx, project.ID, target)
		if err != nil {
			t.Fatalf("Blame after restore: %v", err)
		}
		blameRequireResult(t, "Blame restore", got, map[string]int{base: 1})
	})

	t.Run("registered clone missing", func(t *testing.T) {
		const name = "example/blame-registered-missing"
		repo, project := blameProject(t, f, name)
		clone := repo.Path()
		base := repo.Commit(clone, map[string]string{"r.txt": blameLines("r1", "r2", "r3")})
		target := repo.Commit(clone, map[string]string{"r.txt": blameLines("r1", "X2", "r3")})
		moved := clone + ".moved"
		if err := os.Rename(clone, moved); err != nil {
			t.Fatalf("move registered clone: %v", err)
		}
		_, err := f.M.Blame(ctx, project.ID, target)
		appErr := originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, "cannot open registered clone") || !strings.Contains(appErr.Detail, clone) {
			t.Errorf("detail = %q, want missing registered clone %s", appErr.Detail, clone)
		}
		if err = os.Rename(moved, clone); err != nil {
			t.Fatalf("restore registered clone: %v", err)
		}
		got, err := f.M.Blame(ctx, project.ID, target)
		if err != nil {
			t.Fatalf("Blame after restore: %v", err)
		}
		blameRequireResult(t, "Blame restore", got, map[string]int{base: 1})
	})

	t.Run("other clone missing", func(t *testing.T) {
		const name = "example/blame-other-missing"
		repo, project := blameProject(t, f, name)
		clone := repo.Path()
		base := repo.Commit(clone, map[string]string{"m.txt": blameLines("m1", "m2", "m3")})
		target := repo.Commit(clone, map[string]string{"m.txt": blameLines("m1", "X2", "m3")})
		other := repo.Clone("blame-other-missing/clone")
		if err := f.M.AddClone(f.DB, project.ID, other); err != nil {
			t.Fatalf("AddClone other: %v", err)
		}
		moved := other + ".moved"
		if err := os.Rename(other, moved); err != nil {
			t.Fatalf("move other clone: %v", err)
		}
		_, err := f.M.Blame(ctx, project.ID, target)
		appErr := originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, other) || !strings.Contains(appErr.Detail, "not a git repository") {
			t.Errorf("detail = %q, want missing clone %s and reason", appErr.Detail, other)
		}
		if err = os.Rename(moved, other); err != nil {
			t.Fatalf("restore other clone: %v", err)
		}
		got, err := f.M.Blame(ctx, project.ID, target)
		if err != nil {
			t.Fatalf("Blame after restore: %v", err)
		}
		blameRequireResult(t, "Blame restore", got, map[string]int{base: 1})
	})

	t.Run("git failure", func(t *testing.T) {
		const name = "example/blame-git-failure"
		repo, project := blameProject(t, f, name)
		clone := repo.Path()
		base := repo.Commit(clone, map[string]string{"g.txt": blameLines("g1", "g2", "g3")})
		target := repo.Commit(clone, map[string]string{"g.txt": blameLines("g1", "X2", "g3")})
		gate := filepath.Join(t.TempDir(), "failed-once")
		body := fmt.Sprintf(`#!/bin/sh
for arg in "$@"; do
  if [ "$arg" = "diff" ] && [ ! -e %s ]; then
    printf failed > %s
    printf 'simulated git diff failure\n' >&2
    exit 128
  fi
done
exec %s "$@"
`, originShellQuote(gate), originShellQuote(gate), originShellQuote(blameRealGit(t)))
		blameInstallGit(t, f, body)
		_, err := f.M.Blame(ctx, project.ID, target)
		appErr := originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, "simulated git diff failure") {
			t.Errorf("detail = %q, want git failure reason", appErr.Detail)
		}
		got, err := f.M.Blame(ctx, project.ID, target)
		if err != nil {
			t.Fatalf("Blame after git recovery: %v", err)
		}
		blameRequireResult(t, "Blame after git recovery", got, map[string]int{base: 1})
	})

	t.Run("commit only in shallow clone", func(t *testing.T) {
		const name = "example/blame-only-shallow"
		repo, project := blameProject(t, f, name)
		clone := repo.Path()
		base := repo.Commit(clone, map[string]string{"s.txt": blameLines("s1", "s2", "s3")})
		repo.Push(clone, "main")
		holder := repo.Clone("blame-only-shallow/holder")
		shallowCommit := repo.Commit(holder, map[string]string{"s.txt": blameLines("s1", "S2", "s3")})
		repo.Push(holder, "main")
		shallow := registerShallowClone(t, f, name)
		if err := f.M.AddClone(f.DB, project.ID, shallow); err != nil {
			t.Fatalf("AddClone shallow: %v", err)
		}
		_, err := f.M.Blame(ctx, project.ID, shallowCommit)
		appErr := originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, shallow) || !strings.Contains(appErr.Detail, "shallow clone") {
			t.Errorf("detail = %q, want shallow clone %s", appErr.Detail, shallow)
		}
		full := repo.Clone("blame-only-shallow/full")
		if err = f.M.AddClone(f.DB, project.ID, full); err != nil {
			t.Fatalf("AddClone full: %v", err)
		}
		got, err := f.M.Blame(ctx, project.ID, shallowCommit)
		if err != nil {
			t.Fatalf("Blame after adding complete clone: %v", err)
		}
		blameRequireResult(t, "Blame after adding complete clone", got, map[string]int{base: 1})
	})
}

// TestBlameTimeoutAndCancel checks the 30-second limit, its entry budget and caller cancellation.
func TestBlameTimeoutAndCancel(t *testing.T) {
	f := newFixture(t)
	repo, project := blameProject(t, f, "example/blame-timeout")
	clone := repo.Path()
	target := repo.Commit(clone, map[string]string{"README.md": "changed\n"})

	t.Run("timeout", func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "started")
		pidfile := filepath.Join(t.TempDir(), "pid")
		body := blameHangGitBody(blameRealGit(t), marker, pidfile, "blame")
		blameInstallGit(t, f, body)
		drainClockWaiters(t, f)
		result := make(chan error, 1)
		go func() {
			_, err := f.M.Blame(context.Background(), project.ID, target)
			result <- err
		}()
		pid := blameWaitStarted(t, marker, pidfile)
		originWaitFor(t, "deadline waiter", func() bool { return f.Clock.Waiters() > 0 })
		if got := f.Clock.Waiters(); got != 1 {
			t.Fatalf("registered %d deadline waiters, want 1", got)
		}
		f.Clock.Advance(29 * time.Second)
		select {
		case err := <-result:
			t.Fatalf("call returned one second before the limit: %v", err)
		default:
		}
		f.Clock.Advance(time.Second)
		var err error
		select {
		case err = <-result:
		case <-time.After(5 * time.Second):
			t.Fatal("call did not return after the 30-second limit")
		}
		blameRequireTimeout(t, err)
		if fetchAlive(pid) {
			t.Errorf("hanging git process %d is still running after the limit", pid)
		}
	})

	t.Run("budget from entry", func(t *testing.T) {
		earlyMarker := filepath.Join(t.TempDir(), "early-started")
		earlyPID := filepath.Join(t.TempDir(), "early-pid")
		lateMarker := filepath.Join(t.TempDir(), "late-started")
		latePID := filepath.Join(t.TempDir(), "late-pid")
		gate := filepath.Join(t.TempDir(), "gate")
		body := fmt.Sprintf(`#!/bin/sh
for arg in "$@"; do
  if [ "$arg" = "rev-parse" ] && [ ! -e %s ]; then
    printf 'started' > %s
    printf '%%s\n' "$$" > %s
    while [ ! -e %s ]; do :; done
    exec %s "$@"
  fi
done
for arg in "$@"; do
  if [ "$arg" = "blame" ]; then
    printf 'started' > %s
    printf '%%s\n' "$$" > %s
    exec sleep 30
  fi
done
exec %s "$@"
`, originShellQuote(gate), originShellQuote(earlyMarker), originShellQuote(earlyPID), originShellQuote(gate),
			originShellQuote(blameRealGit(t)), originShellQuote(lateMarker), originShellQuote(latePID), originShellQuote(blameRealGit(t)))
		blameInstallGit(t, f, body)
		drainClockWaiters(t, f)
		result := make(chan error, 1)
		go func() {
			_, err := f.M.Blame(context.Background(), project.ID, target)
			result <- err
		}()
		earlyPid := blameWaitStarted(t, earlyMarker, earlyPID)
		originWaitFor(t, "deadline waiter", func() bool { return f.Clock.Waiters() > 0 })
		f.Clock.Advance(10 * time.Second)
		if err := os.WriteFile(gate, []byte("go"), 0o600); err != nil {
			t.Fatalf("release early git command: %v", err)
		}
		latePid := blameWaitStarted(t, lateMarker, latePID)
		originWaitFor(t, "early git command exit", func() bool { return !fetchAlive(earlyPid) })
		select {
		case err := <-result:
			t.Fatalf("call returned before the later command hung: %v", err)
		default:
		}
		f.Clock.Advance(19 * time.Second)
		select {
		case err := <-result:
			t.Fatalf("call returned after 29 total seconds: %v", err)
		default:
		}
		f.Clock.Advance(time.Second)
		var err error
		select {
		case err = <-result:
		case <-time.After(5 * time.Second):
			t.Fatal("call did not return at the 30-second entry budget")
		}
		blameRequireTimeout(t, err)
		if fetchAlive(latePid) {
			t.Errorf("hanging git process %d is still running after the limit", latePid)
		}
	})

	t.Run("timeout during clone check", func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "started")
		pidfile := filepath.Join(t.TempDir(), "pid")
		body := blameHangGitBody(blameRealGit(t), marker, pidfile, "--is-shallow-repository")
		blameInstallGit(t, f, body)
		drainClockWaiters(t, f)
		result := make(chan error, 1)
		go func() {
			_, err := f.M.Blame(context.Background(), project.ID, target)
			result <- err
		}()
		pid := blameWaitStarted(t, marker, pidfile)
		originWaitFor(t, "deadline waiter", func() bool { return f.Clock.Waiters() > 0 })
		if got := f.Clock.Waiters(); got != 1 {
			t.Fatalf("registered %d deadline waiters, want 1", got)
		}
		f.Clock.Advance(29 * time.Second)
		select {
		case err := <-result:
			t.Fatalf("call returned one second before the limit: %v", err)
		default:
		}
		f.Clock.Advance(time.Second)
		var err error
		select {
		case err = <-result:
		case <-time.After(5 * time.Second):
			t.Fatal("call did not return after the 30-second limit")
		}
		blameRequireTimeout(t, err)
		if fetchAlive(pid) {
			t.Errorf("hanging git process %d is still running after the limit", pid)
		}
	})

	t.Run("caller cancel", func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "started")
		pidfile := filepath.Join(t.TempDir(), "pid")
		body := blameHangGitBody(blameRealGit(t), marker, pidfile, "blame")
		blameInstallGit(t, f, body)
		drainClockWaiters(t, f)

		callCtx, cancel := context.WithCancelCause(context.Background())
		cause := errors.New("caller stopped the call")
		result := make(chan error, 1)
		go func() {
			_, err := f.M.Blame(callCtx, project.ID, target)
			result <- err
		}()
		pid := blameWaitStarted(t, marker, pidfile)
		cancel(cause)
		var err error
		select {
		case err = <-result:
		case <-time.After(5 * time.Second):
			t.Fatal("Blame did not return after caller cancellation")
		}
		if !errors.Is(err, cause) {
			t.Fatalf("cancel error = %v, want cause %v", err, cause)
		}
		if err != cause { //nolint:errorlint // The contract requires context.Cause(ctx) returned unchanged.
			t.Errorf("cancel error = %v, want context cause returned unchanged", err)
		}
		if errors.Is(err, ErrBlameTimeout) {
			t.Errorf("cancel error %v matches ErrBlameTimeout, want false", err)
		}
		if fetchAlive(pid) {
			t.Errorf("hanging git process %d is still running after cancellation", pid)
		}
	})
}

// TestBlameReadOnlyNoFetchNoGitHub checks that Blame leaves the clone unchanged and makes no fetch or GitHub request.
func TestBlameReadOnlyNoFetchNoGitHub(t *testing.T) {
	f := newFixture(t)
	repo, project := blameProject(t, f, "example/blame-readonly")
	clone := repo.Path()
	base := repo.Commit(clone, map[string]string{
		"code.txt": blameLines("c1", "c2", "c3", "c4", "c5"),
	})
	target := repo.Commit(clone, map[string]string{
		"code.txt": blameLines("c1", "X2", "c3", "c5"),
	})

	before := sandbox.Take(t, clone)
	requestsBefore := len(f.GitHub.Requests())
	logPath := filepath.Join(t.TempDir(), "git.log")
	blameInstallLoggingGit(t, f, logPath)

	got, err := f.M.Blame(t.Context(), project.ID, target)
	if err != nil {
		t.Fatalf("Blame: %v", err)
	}
	blameRequireResult(t, "Blame", got, map[string]int{base: 2})

	after := sandbox.Take(t, clone)
	if !reflect.DeepEqual(before, after) {
		t.Errorf("registered clone snapshot changed during Blame")
	}
	if gotRequests := len(f.GitHub.Requests()); gotRequests != requestsBefore {
		t.Errorf("GitHub requests = %d, want %d", gotRequests, requestsBefore)
	}
	lines := blameReadLog(t, logPath)
	foundBlame := false
	for _, line := range lines {
		call := strings.SplitN(line, "|ALT|", 2)[0]
		call = strings.TrimPrefix(call, "CALL|")
		for _, field := range strings.Fields(call) {
			switch field {
			case "fetch", "ls-remote", "push":
				t.Errorf("git command during Blame used %q: %s", field, call)
			}
		}
		if strings.Contains(call, " blame ") {
			foundBlame = true
		}
	}
	if !foundBlame {
		t.Fatal("no git blame call recorded")
	}
}
