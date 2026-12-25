package external

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external/git"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/sandbox"
)

func changeSizeRegister(t *testing.T, f *fixture, name string) (*sandbox.Repo, Project) {
	t.Helper()
	repo := f.Repo(name)
	project := f.Register(name)
	return repo, project
}

func changeSizeSetTargetHead(t *testing.T, f *fixture, id ProjectID, head string) {
	t.Helper()
	snapshotWrite(t, f.M, id, func(w *snapshotWriter) error {
		_, _, baseline, err := w.Target()
		if err != nil {
			return err
		}
		return w.PutTarget(head, baseline, nil)
	})
}

func changeSizeRequireSize(t *testing.T, got, want Size) {
	t.Helper()
	if got.Base != want.Base || got.BaseDerived != want.BaseDerived ||
		!slices.Equal(got.Commits, want.Commits) || got.Rules != want.Rules ||
		got.Code != want.Code || got.Test != want.Test || got.Docs != want.Docs || got.Generated != want.Generated {
		t.Errorf("Size = %+v, want %+v", got, want)
	}
}

func changeSizeRequireComputationError(t *testing.T, err error) string {
	t.Helper()
	if err == nil {
		t.Fatal("error = nil, want computation error")
	}
	if code, ok := apperr.CodeOf(err); ok {
		t.Fatalf("error code = %s, want plain computation error: %v", code, err)
	}
	return err.Error()
}

func changeSizeResolvedSHA(raw any) string {
	if sha, ok := raw.(string); ok {
		return sha
	}
	value := reflect.ValueOf(raw)
	if value.IsValid() && value.Kind() == reflect.Struct {
		field := value.FieldByName("SHA")
		if field.IsValid() && field.Kind() == reflect.String {
			return field.String()
		}
	}
	return ""
}

func changeSizeRealGit(t *testing.T) string {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("look up git: %v", err)
	}
	return realGit
}

func changeSizeInstallGit(t *testing.T, f *fixture, body string) {
	t.Helper()
	script := registerFakeGit(t, body)
	original := f.M.git
	f.M.git = git.New(git.Options{Git: script, GH: f.Env.GH()})
	t.Cleanup(func() { f.M.git = original })
}

func changeSizeLoggingGitBody(realGit, logPath string) string {
	return fmt.Sprintf(`#!/bin/sh
printf 'CALL|%%s|ALT|%%s\n' "$*" "$GIT_ALTERNATE_OBJECT_DIRECTORIES" >> %s
exec %s "$@"
`, originShellQuote(logPath), originShellQuote(realGit))
}

func changeSizeVersionGitBody(realGit, logPath, version string) string {
	return fmt.Sprintf(`#!/bin/sh
printf 'CALL|%%s\n' "$*" >> %s
for arg in "$@"; do
  if [ "$arg" = "version" ]; then
    printf 'git version %%s\n' %s
    exit 0
  fi
done
exec %s "$@"
`, originShellQuote(logPath), originShellQuote(version), originShellQuote(realGit))
}

func changeSizeHangGitBody(realGit, marker, pidfile, match string) string {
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

func changeSizeHangDirGitBody(realGit, hangDir, marker, pidfile, match string) string {
	return fmt.Sprintf(`#!/bin/sh
dir=
seek=0
for arg in "$@"; do
  if [ "$seek" = 1 ]; then
    dir=$arg
    seek=0
    continue
  fi
  if [ "$arg" = "-C" ]; then
    seek=1
  fi
done
for arg in "$@"; do
  if [ "$arg" = %s ] && [ "$dir" = %s ]; then
    printf 'started' > %s
    printf '%%s\n' "$$" > %s
    exec sleep 30
  fi
done
exec %s "$@"
`, originShellQuote(match), originShellQuote(hangDir), originShellQuote(marker), originShellQuote(pidfile), originShellQuote(realGit))
}

func changeSizeReadLog(t *testing.T, path string) []string {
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

func changeSizeDiffCall(t *testing.T, lines []string) (string, string) {
	t.Helper()
	for _, line := range lines {
		parts := strings.SplitN(line, "|", 4)
		if len(parts) != 4 {
			continue
		}
		if strings.Contains(parts[1], "diff --numstat") {
			return parts[1], parts[3]
		}
	}
	t.Fatalf("no diff --numstat git call found in log:\n%s", strings.Join(lines, "\n"))
	return "", ""
}

func changeSizeWaitStarted(t *testing.T, marker, pidfile string) int {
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

func changeSizeRunHangingCall(t *testing.T, f *fixture, body, marker, pidfile, wantLocation string, call func(context.Context) error) {
	t.Helper()
	changeSizeInstallGit(t, f, body)
	drainClockWaiters(t, f)
	result := make(chan error, 1)
	go func() { result <- call(context.Background()) }()
	pid := changeSizeWaitStarted(t, marker, pidfile)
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
	appErr := originRequireCode(t, err, apperr.ExternalUnavailable)
	for _, want := range []string{"timed out (30 seconds)", wantLocation} {
		if !strings.Contains(appErr.Detail, want) {
			t.Errorf("detail = %q, want %q", appErr.Detail, want)
		}
	}
	for _, unwanted := range []string{"context deadline exceeded", string(apperr.ExternalUnavailable)} {
		if strings.Contains(appErr.Detail, unwanted) {
			t.Errorf("detail = %q, must not contain %q", appErr.Detail, unwanted)
		}
	}
	if fetchAlive(pid) {
		t.Errorf("hanging git process %d is still running after the limit", pid)
	}
}

func changeSizeWriteScript(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o700); err != nil {
		t.Fatalf("write script %s: %v", name, err)
	}
	return path
}

func changeSizeWriteCommitObject(t *testing.T, repo *sandbox.Repo, dir, tree, parent, message string) string {
	t.Helper()
	content := fmt.Sprintf("tree %s\nparent %s\nauthor Devflow Sandbox <sandbox@devflow.invalid> 1767225600 +0000\ncommitter Devflow Sandbox <sandbox@devflow.invalid> 1767225600 +0000\n\n%s\n",
		tree, parent, message)
	path := filepath.Join(t.TempDir(), "commit-object.txt")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write commit object: %v", err)
	}
	out, err := repo.Git(dir, "hash-object", "-t", "commit", "-w", path)
	if err != nil {
		t.Fatalf("hash commit object: %v", err)
	}
	return strings.TrimSpace(out)
}

type changeSizeFileState struct {
	exists bool
	data   []byte
}

func changeSizeReadFileState(t *testing.T, path string) changeSizeFileState {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return changeSizeFileState{}
	}
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return changeSizeFileState{exists: true, data: data}
}

func changeSizeWriteFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatalf("create directory for %s: %v", name, err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
}

func changeSizeRegisterShallowPath(t *testing.T, f *fixture, shallow string) Project {
	t.Helper()
	shallowFile := filepath.Join(shallow, ".git", "shallow")
	backup := filepath.Join(t.TempDir(), "shallow-boundary")
	if err := os.Rename(shallowFile, backup); err != nil {
		t.Fatalf("hide shallow boundary %s: %v", shallowFile, err)
	}
	project, registerErr := f.M.Register(t.Context(), shallow, "")
	if err := os.Rename(backup, shallowFile); err != nil {
		t.Fatalf("restore shallow boundary %s: %v", shallowFile, err)
	}
	if registerErr != nil {
		t.Fatalf("register shallow clone %s: %v", shallow, registerErr)
	}
	if got := originRunGit(t, shallow, "rev-parse", "--is-shallow-repository"); got != "true" {
		t.Fatalf("registered clone %s shallow state = %q, want true", shallow, got)
	}
	return project
}

// TestChangeSizeCategories checks category totals, modifications, deletions,
// empty files, multi-commit net changes, abbreviated IDs and net-zero diffs.
func TestChangeSizeCategories(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/size-categories"
	repo, project := changeSizeRegister(t, f, projectName)
	clone := repo.Path()
	ctx := t.Context()

	base := repo.Commit(clone, map[string]string{
		"modify.go":  "1\n2\n3\n",
		"delete.txt": "d1\nd2\n",
		"revert.go":  "same\n",
	})
	if _, err := repo.Git(clone, "branch", "feature/size", base); err != nil {
		t.Fatalf("create feature branch: %v", err)
	}
	feature := repo.Worktree(clone, "feature/size")
	c1 := repo.Commit(feature, map[string]string{
		"modify.go":           "1\n2b\n3\n4\n",
		"src/app.go":          "package app\n\nfunc Run() {}\n",
		"src/app_test.go":     "package app\n\nfunc TestRun() {}\n",
		"tools/check-test.sh": "#!/bin/sh\nexit 0\n",
		"docs/guide.md":       "# Guide\n",
		"empty.txt":           "",
		"temp.txt":            "temporary\n",
		"revert.go":           "changed\n",
	})
	if _, err := repo.Git(feature, "rm", "-q", "--", "delete.txt", "temp.txt"); err != nil {
		t.Fatalf("stage deletions: %v", err)
	}
	c2 := repo.Commit(feature, map[string]string{
		"modify.go":  "1\n2\n3\n5\n",
		"revert.go":  "same\n",
		"src/app.go": "package app\n\nfunc Run() {}\n// end\n",
	})

	want := Size{
		Base:    base,
		Commits: []string{c2, c1},
		Code:    Lines{Files: 4, Added: 5, Deleted: 2},
		Test:    Lines{Files: 2, Added: 5},
		Docs:    Lines{Files: 1, Added: 1},
		Rules:   2,
	}
	got, err := f.M.ChangeSize(ctx, project.ID, c2, base)
	if err != nil {
		t.Fatalf("ChangeSize: %v", err)
	}
	changeSizeRequireSize(t, got, want)

	shortTip := strings.ToUpper(c2[:10])
	shortBase := base[:10]
	got, err = f.M.ChangeSize(ctx, project.ID, shortTip, shortBase)
	if err != nil {
		t.Fatalf("ChangeSize abbreviated: %v", err)
	}
	changeSizeRequireSize(t, got, want)

	c3 := repo.Commit(feature, nil)
	got, err = f.M.ChangeSize(ctx, project.ID, c3, c2)
	if err != nil {
		t.Fatalf("ChangeSize empty commit: %v", err)
	}
	changeSizeRequireSize(t, got, Size{
		Base:    c2,
		Commits: []string{c3},
		Rules:   2,
	})
	c4 := repo.Commit(feature, map[string]string{"rev1.go": "1\n"})
	repo.Commit(feature, map[string]string{"rev2.go": "2\n"})
	c6 := repo.Commit(feature, map[string]string{"rev3.md": "3\n"})

	logPath := filepath.Join(t.TempDir(), "git.log")
	changeSizeInstallGit(t, f, changeSizeLoggingGitBody(changeSizeRealGit(t), logPath))
	if _, err = f.M.ChangeSize(ctx, project.ID, c2, base); err != nil {
		t.Fatalf("ChangeSize logged: %v", err)
	}
	diffCalls, attrCalls := 0, 0
	for _, line := range changeSizeReadLog(t, logPath) {
		if strings.Contains(line, "diff --numstat") {
			diffCalls++
		}
		if strings.Contains(line, "check-attr") {
			attrCalls++
		}
	}
	if diffCalls != 1 || attrCalls != 1 {
		t.Errorf("git calls: diff --numstat %d, check-attr %d; want 1 each", diffCalls, attrCalls)
	}

	countCalls := func(tip, base string, wantCommits int) (int, int) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "git.log")
		changeSizeInstallGit(t, f, changeSizeLoggingGitBody(changeSizeRealGit(t), path))
		size, callErr := f.M.ChangeSize(ctx, project.ID, tip, base)
		if callErr != nil {
			t.Fatalf("ChangeSize logged %s..%s: %v", base, tip, callErr)
		}
		if len(size.Commits) != wantCommits {
			t.Fatalf("ChangeSize commits = %d, want %d", len(size.Commits), wantCommits)
		}
		lines := changeSizeReadLog(t, path)
		revListCalls := 0
		for _, line := range lines {
			if strings.Contains(line, "rev-list") {
				revListCalls++
			}
		}
		return revListCalls, len(lines)
	}
	oneRevList, oneCalls := countCalls(c4, c3, 1)
	fourRevList, fourCalls := countCalls(c6, c2, 4)
	if oneRevList != 3 || fourRevList != 3 {
		t.Errorf("rev-list calls: one commit %d, four commits %d; want 3 each", oneRevList, fourRevList)
	}
	if oneCalls != fourCalls {
		t.Errorf("git call count grew with commit count: one commit %d, four commits %d", oneCalls, fourCalls)
	}

	t.Run("SHA-256 and commit ID boundaries", func(t *testing.T) {
		const sha1Project = "example/size-sha1-content"
		sha1Repo, sha1ProjectInfo := changeSizeRegister(t, f, sha1Project)
		sha1Clone := sha1Repo.Path()
		baseFiles := map[string]string{
			"code.go":  "a\nb\nc\n",
			"notes.md": "n1\nn2\n",
			"gone.go":  "x\ny\n",
		}
		sha1Base := sha1Repo.Commit(sha1Clone, baseFiles)
		if _, gitErr := sha1Repo.Git(sha1Clone, "rm", "-q", "--", "gone.go"); gitErr != nil {
			t.Fatalf("remove gone.go in SHA-1 clone: %v", gitErr)
		}
		sha1Tip := sha1Repo.Commit(sha1Clone, map[string]string{
			"code.go":     "a\nB\nc\nd\n",
			"notes.md":    "n1\nN2\nn3\n",
			"new_test.go": "t\n",
		})
		wantLines := func(base, tip string) Size {
			return Size{
				Base:    base,
				Commits: []string{tip},
				Code:    Lines{Files: 2, Added: 2, Deleted: 3},
				Docs:    Lines{Files: 1, Added: 2, Deleted: 1},
				Test:    Lines{Files: 1, Added: 1},
				Rules:   2,
			}
		}
		sha1Want := wantLines(sha1Base, sha1Tip)
		sha1Got, err := f.M.ChangeSize(ctx, sha1ProjectInfo.ID, sha1Tip, sha1Base)
		if err != nil {
			t.Fatalf("ChangeSize SHA-1: %v", err)
		}
		changeSizeRequireSize(t, sha1Got, sha1Want)
		sha1Short, err := f.M.ChangeSize(ctx, sha1ProjectInfo.ID, sha1Tip[:7], sha1Base[:7])
		if err != nil {
			t.Fatalf("ChangeSize SHA-1 7-digit IDs: %v", err)
		}
		changeSizeRequireSize(t, sha1Short, sha1Want)

		const sha256Project = "example/size-sha256-content"
		f.Repo(sha256Project)
		sha256Dir := filepath.Join(t.TempDir(), "sha256-repo")
		if err = os.MkdirAll(sha256Dir, 0o750); err != nil {
			t.Fatalf("create SHA-256 repository directory: %v", err)
		}
		originRunGit(t, sha256Dir, "init", "-q", "-b", "main", "--object-format=sha256")
		originRunGit(t, sha256Dir, "remote", "add", "origin", "https://github.com/"+sha256Project+".git")
		if got := originRunGit(t, sha256Dir, "rev-parse", "--show-object-format"); got != "sha256" {
			t.Fatalf("repository object format = %q, want sha256", got)
		}
		changeSizeWriteFiles(t, sha256Dir, baseFiles)
		originRunGit(t, sha256Dir, "add", "-A")
		originRunGit(t, sha256Dir, "commit", "-q", "-m", "base")
		sha256Base := originRunGit(t, sha256Dir, "rev-parse", "HEAD")
		if len(sha256Base) != 64 {
			t.Fatalf("SHA-256 base ID length = %d, want 64 (%s)", len(sha256Base), sha256Base)
		}
		changeSizeWriteFiles(t, sha256Dir, map[string]string{
			"code.go":     "a\nB\nc\nd\n",
			"notes.md":    "n1\nN2\nn3\n",
			"new_test.go": "t\n",
		})
		originRunGit(t, sha256Dir, "rm", "-q", "--", "gone.go")
		originRunGit(t, sha256Dir, "add", "-A")
		originRunGit(t, sha256Dir, "commit", "-q", "-m", "tip")
		sha256Tip := originRunGit(t, sha256Dir, "rev-parse", "HEAD")
		if len(sha256Tip) != 64 {
			t.Fatalf("SHA-256 tip ID length = %d, want 64 (%s)", len(sha256Tip), sha256Tip)
		}
		sha256ProjectInfo, err := f.M.Register(ctx, sha256Dir, "")
		if err != nil {
			t.Fatalf("Register SHA-256 clone: %v", err)
		}
		sha256Want := wantLines(sha256Base, sha256Tip)
		sha256Got, err := f.M.ChangeSize(ctx, sha256ProjectInfo.ID, sha256Tip, sha256Base)
		if err != nil {
			t.Fatalf("ChangeSize SHA-256: %v", err)
		}
		changeSizeRequireSize(t, sha256Got, sha256Want)
		sha256Short, err := f.M.ChangeSize(ctx, sha256ProjectInfo.ID, sha256Tip[:7], sha256Base[:7])
		if err != nil {
			t.Fatalf("ChangeSize SHA-256 7-digit IDs: %v", err)
		}
		changeSizeRequireSize(t, sha256Short, sha256Want)
		if sha256Got.Code != sha1Got.Code || sha256Got.Test != sha1Got.Test ||
			sha256Got.Docs != sha1Got.Docs || sha256Got.Generated != sha1Got.Generated ||
			sha256Got.Rules != sha1Got.Rules || sha256Got.BaseDerived != sha1Got.BaseDerived {
			t.Errorf("SHA-256 Size categories = %+v, want SHA-1 categories %+v", sha256Got, sha1Got)
		}
	})
}

// TestChangeSizeDeletedCategories checks deleted files keep their categories and deleted line totals.
func TestChangeSizeDeletedCategories(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/size-deleted"
	repo, project := changeSizeRegister(t, f, projectName)
	clone := repo.Path()
	ctx := t.Context()

	base := repo.Commit(clone, map[string]string{
		".gitattributes":   "gen/** linguist-generated\n",
		"docs/guide.md":    "d1\nd2\n",
		"pkg/calc_test.go": "t1\nt2\nt3\n",
		"gen/output.go":    "g1\ng2\n",
		"main.go":          "m1\n",
	})
	if _, err := repo.Git(clone, "branch", "feature/deleted", base); err != nil {
		t.Fatalf("create feature branch: %v", err)
	}
	feature := repo.Worktree(clone, "feature/deleted")
	if _, err := repo.Git(feature, "rm", "-q", "--", "docs/guide.md", "pkg/calc_test.go", "gen/output.go", "main.go"); err != nil {
		t.Fatalf("stage deletions: %v", err)
	}
	tip := repo.Commit(feature, nil)

	got, err := f.M.ChangeSize(ctx, project.ID, tip, base)
	if err != nil {
		t.Fatalf("ChangeSize deleted categories: %v", err)
	}
	changeSizeRequireSize(t, got, Size{
		Base:      base,
		Commits:   []string{tip},
		Code:      Lines{Files: 1, Deleted: 1},
		Test:      Lines{Files: 1, Deleted: 3},
		Docs:      Lines{Files: 1, Deleted: 2},
		Generated: Lines{Files: 1, Deleted: 2},
		Rules:     2,
	})
}

// TestChangeSizeBaseDerivationAndErrors checks derived and explicit bases,
// relationship rules, validation errors and missing target heads.
func TestChangeSizeBaseDerivationAndErrors(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/size-base"
	repo, project := changeSizeRegister(t, f, projectName)
	clone := repo.Path()
	ctx := t.Context()

	c1 := repo.RemoteHeads()["main"]
	c2 := repo.Commit(clone, map[string]string{"main.txt": "m1\n"})
	repo.Push(clone, "main")
	if _, err := repo.Git(clone, "branch", "feature/base", c1); err != nil {
		t.Fatalf("create feature branch: %v", err)
	}
	feature := repo.Worktree(clone, "feature/base")
	f1 := repo.Commit(feature, map[string]string{"f1.go": "1\n"})
	f2 := repo.Commit(feature, map[string]string{"f2.go": "2\n"})
	if _, err := repo.Git(clone, "branch", "side/base", c1); err != nil {
		t.Fatalf("create side branch: %v", err)
	}
	side := repo.Worktree(clone, "side/base")
	s1 := repo.Commit(side, map[string]string{"side.go": "s\n"})
	changeSizeSetTargetHead(t, f, project.ID, c2)

	explicitWant := Size{
		Base:    c1,
		Commits: []string{f2, f1},
		Code:    Lines{Files: 2, Added: 2},
		Rules:   2,
	}

	t.Run("derived base", func(t *testing.T) {
		got, err := f.M.ChangeSize(ctx, project.ID, f2, "")
		if err != nil {
			t.Fatalf("ChangeSize derived: %v", err)
		}
		want := explicitWant
		want.BaseDerived = true
		changeSizeRequireSize(t, got, want)
	})

	t.Run("explicit base", func(t *testing.T) {
		got, err := f.M.ChangeSize(ctx, project.ID, f2, c1)
		if err != nil {
			t.Fatalf("ChangeSize explicit: %v", err)
		}
		changeSizeRequireSize(t, got, explicitWant)
	})

	t.Run("invalid relationships", func(t *testing.T) {
		_, err := f.M.ChangeSize(ctx, project.ID, c2, "")
		originRequireCode(t, err, apperr.InvalidArgument)
		_, err = f.M.ChangeSize(ctx, project.ID, c1, "")
		originRequireCode(t, err, apperr.InvalidArgument)
		_, err = f.M.ChangeSize(ctx, project.ID, f2, f2)
		appErr := originRequireCode(t, err, apperr.InvalidArgument)
		if !strings.Contains(appErr.Detail, "base") {
			t.Errorf("equal base detail = %q, want base parameter", appErr.Detail)
		}
		_, err = f.M.ChangeSize(ctx, project.ID, f2, s1)
		appErr = originRequireCode(t, err, apperr.InvalidArgument)
		if !strings.Contains(appErr.Detail, "base") {
			t.Errorf("non-ancestor base detail = %q, want base parameter", appErr.Detail)
		}
	})

	t.Run("missing commits", func(t *testing.T) {
		missing := strings.Repeat("deadbeef", 5)
		_, err := f.M.ChangeSize(ctx, project.ID, missing, c1)
		appErr := originRequireCode(t, err, apperr.InvalidArgument)
		if !strings.Contains(appErr.Detail, "tip") {
			t.Errorf("missing tip detail = %q, want tip parameter", appErr.Detail)
		}
		_, err = f.M.ChangeSize(ctx, project.ID, f2, missing)
		appErr = originRequireCode(t, err, apperr.InvalidArgument)
		if !strings.Contains(appErr.Detail, "base") {
			t.Errorf("missing base detail = %q, want base parameter", appErr.Detail)
		}
	})

	t.Run("malformed parameters", func(t *testing.T) {
		cases := []struct {
			name, tip, base, param string
		}{
			{"empty tip", "", c1, "tip"},
			{"short tip", "abc123", c1, "tip"},
			{"non-hex tip", "zzzzzzz", c1, "tip"},
			{"long tip", strings.Repeat("a", 65), c1, "tip"},
			{"short base", f2, "abc123", "base"},
			{"non-hex base", f2, "zzzzzzz", "base"},
			{"long base", f2, strings.Repeat("a", 65), "base"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				_, err := f.M.ChangeSize(ctx, project.ID, tc.tip, tc.base)
				appErr := originRequireCode(t, err, apperr.InvalidArgument)
				if !strings.Contains(appErr.Detail, tc.param) {
					t.Errorf("detail = %q, want parameter %q", appErr.Detail, tc.param)
				}
			})
		}
	})

	t.Run("unknown project", func(t *testing.T) {
		_, err := f.M.ChangeSize(ctx, ProjectID(999999), f2, c1)
		originRequireCode(t, err, apperr.UnknownProject)
		_, err = f.M.ChangeSize(ctx, ProjectID(999999), "", "")
		originRequireCode(t, err, apperr.UnknownProject)
	})

	t.Run("target head not read", func(t *testing.T) {
		repo2 := f.Repo("example/size-no-target")
		project2 := f.Register("example/size-no-target")
		tip2 := repo2.Commit(repo2.Path(), map[string]string{"doc.md": "doc\n"})
		_, err := f.M.ChangeSize(ctx, project2.ID, tip2, "")
		appErr := originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, "target branch") || !strings.Contains(appErr.Detail, "not been read") {
			t.Errorf("detail = %q, want unread target branch", appErr.Detail)
		}
	})
}

// TestChangeSizeAttributes checks attribute source precedence, built-in
// priority, cancellation, nested attribute files, and tip versus older or
// uncommitted worktree attribute files.
func TestChangeSizeAttributes(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/size-attrs"
	repo, project := changeSizeRegister(t, f, projectName)
	clone := repo.Path()
	ctx := t.Context()

	base := repo.RemoteHeads()["main"]
	if _, err := repo.Git(clone, "branch", "feature/attrs", base); err != nil {
		t.Fatalf("create attrs branch: %v", err)
	}
	feature := repo.Worktree(clone, "feature/attrs")
	attrsEntries := []string{
		"gen/** linguist-generated",
		"docsattr/** linguist-documentation",
		"testattr/** devflow-test",
		"multi/gd.* linguist-generated linguist-documentation",
		"multi/dt.* linguist-documentation devflow-test",
		"multi/gt.* linguist-generated devflow-test",
		"cancelgen/** -linguist-generated",
		"canceldoc/** -linguist-documentation",
		"canceltest/** -devflow-test",
		"trueattr/** linguist-generated=true",
		"falseattr/** linguist-generated=false",
		"override/go.sum devflow-test",
		"override/readme.md devflow-test",
		"fallthrough/test/note.md -devflow-test",
	}
	if len(attrsEntries) != 14 {
		t.Fatalf("test attribute fixture has %d entries, want 14", len(attrsEntries))
	}
	attrs := strings.Join(attrsEntries, "\n") + "\n"
	tip := repo.Commit(feature, map[string]string{
		".gitattributes":                   attrs,
		"sub/.gitattributes":               "*.go linguist-documentation\n",
		"nested/nestedattr/.gitattributes": "*.md linguist-generated\n",
		"gen/a.go":                         "1\n2\n",
		"gen/deep/b.go":                    "b\n",
		"docsattr/b.go":                    "b\n",
		"testattr/c.go":                    "c\n",
		"multi/gd.md":                      "gd\n",
		"multi/dt.bin":                     "dt\n",
		"multi/gt.md":                      "gt\n",
		"cancelgen/go.sum":                 "x\ny\nz\n",
		"canceldoc/a.md":                   "a\n",
		"canceltest/x_test.go":             "t\n",
		"trueattr/x.go":                    "x\n",
		"falseattr/x.go":                   "x\n",
		"override/go.sum":                  "a\nb\n",
		"override/readme.md":               "r\n",
		"fallthrough/test/note.md":         "n\n",
		"sub/x.go":                         "x\n",
		"nested/nestedattr/readme.md":      "readme\n",
		"pkg/tests/x.txt":                  "t\n",
		"pkg/docs/x.txt":                   "d\n",
	})
	got, err := f.M.ChangeSize(ctx, project.ID, tip, base)
	if err != nil {
		t.Fatalf("ChangeSize attrs: %v", err)
	}
	changeSizeRequireSize(t, got, Size{
		Base:      base,
		Commits:   []string{tip},
		Generated: Lines{Files: 6, Added: 7},
		Docs:      Lines{Files: 5, Added: 5},
		Test:      Lines{Files: 4, Added: 5},
		Code:      Lines{Files: 7, Added: 22},
		Rules:     2,
	})

	t.Run("tip attributes beat old and worktree", func(t *testing.T) {
		repo2, project2 := changeSizeRegister(t, f, "example/size-attrs-history")
		clone2 := repo2.Path()
		base2 := repo2.Commit(clone2, map[string]string{
			".gitattributes": "src/*.go linguist-generated\n",
			"src/a.go":       "a\n",
		})
		if _, err := repo2.Git(clone2, "branch", "feature/attrs-history", base2); err != nil {
			t.Fatalf("create history branch: %v", err)
		}
		hist := repo2.Worktree(clone2, "feature/attrs-history")
		tip2 := repo2.Commit(hist, map[string]string{
			".gitattributes": "# no marks\n",
			"src/a.go":       "a\nb\n",
		})
		want := Size{
			Base:    base2,
			Commits: []string{tip2},
			Code:    Lines{Files: 2, Added: 2, Deleted: 1},
			Rules:   2,
		}
		got, err := f.M.ChangeSize(ctx, project2.ID, tip2, base2)
		if err != nil {
			t.Fatalf("ChangeSize history: %v", err)
		}
		changeSizeRequireSize(t, got, want)

		repo2.Edit(hist, func() {
			if editErr := os.WriteFile(filepath.Join(hist, ".gitattributes"), []byte("src/*.go linguist-generated\n"), 0o600); editErr != nil {
				t.Fatalf("modify worktree .gitattributes: %v", editErr)
			}
		})
		got, err = f.M.ChangeSize(ctx, project2.ID, tip2, base2)
		if err != nil {
			t.Fatalf("ChangeSize with worktree attrs: %v", err)
		}
		changeSizeRequireSize(t, got, want)
	})
}

// TestChangeSizeDiffFeatures checks renames, binaries, lock files, test and
// docs patterns and directories, nested paths and special path characters.
func TestChangeSizeDiffFeatures(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()

	t.Run("renames binaries deletions", func(t *testing.T) {
		const projectName = "example/size-renames"
		repo, project := changeSizeRegister(t, f, projectName)
		clone := repo.Path()
		tenLines := "l1\nl2\nl3\nl4\nl5\nl6\nl7\nl8\nl9\nl10\n"
		base := repo.Commit(clone, map[string]string{
			"old/pure.txt":  "pure1\npure2\n",
			"old/notes.txt": "note1\nnote2\n",
			"old/a_test.go": "test1\ntest2\n",
			"old/change.go": tenLines,
			"gone.txt":      "gone1\ngone2\n",
			"binary.dat":    string([]byte{0x00, 0x01, 0x02, 0x03}),
		})
		if _, err := repo.Git(clone, "branch", "feature/renames", base); err != nil {
			t.Fatalf("create renames branch: %v", err)
		}
		feature := repo.Worktree(clone, "feature/renames")
		repo.Edit(feature, func() {
			for _, dir := range []string{"docs", "new"} {
				if err := os.MkdirAll(filepath.Join(feature, dir), 0o750); err != nil {
					t.Fatalf("create %s: %v", dir, err)
				}
			}
		})
		for _, mv := range [][2]string{
			{"old/pure.txt", "docs/pure.txt"},
			{"old/notes.txt", "docs/notes.txt"},
			{"old/a_test.go", "new/plain.go"},
			{"old/change.go", "new/change.go"},
		} {
			if _, err := repo.Git(feature, "mv", mv[0], mv[1]); err != nil {
				t.Fatalf("git mv %s %s: %v", mv[0], mv[1], err)
			}
		}
		if _, err := repo.Git(feature, "rm", "-q", "--", "gone.txt"); err != nil {
			t.Fatalf("remove gone.txt: %v", err)
		}
		tip := repo.Commit(feature, map[string]string{
			"new/change.go": tenLines + "l11\n",
			"binary.dat":    string([]byte{0x00, 0x09, 0x08}),
			"logo.bin":      string([]byte{0x00, 0x89, 'P', 'N', 'G'}),
		})
		got, err := f.M.ChangeSize(ctx, project.ID, tip, base)
		if err != nil {
			t.Fatalf("ChangeSize renames: %v", err)
		}
		changeSizeRequireSize(t, got, Size{
			Base:    base,
			Commits: []string{tip},
			Docs:    Lines{Files: 2},
			Code:    Lines{Files: 5, Added: 1, Deleted: 2},
			Rules:   2,
		})
	})

	t.Run("patterns directories and paths", func(t *testing.T) {
		const projectName = "example/size-patterns"
		repo, project := changeSizeRegister(t, f, projectName)
		clone := repo.Path()
		base := repo.RemoteHeads()["main"]
		if _, err := repo.Git(clone, "branch", "feature/patterns", base); err != nil {
			t.Fatalf("create patterns branch: %v", err)
		}
		feature := repo.Worktree(clone, "feature/patterns")
		files := map[string]string{}
		for _, name := range []string{"go.sum", "package-lock.json", "pnpm-lock.yaml", "yarn.lock", "Cargo.lock", "poetry.lock", "uv.lock"} {
			files[name] = "generated\n"
			files["pkg/locks/"+name] = "generated\n"
		}
		for _, name := range []string{"foo_test.go", "test_bar.py", "a.test.js", "b.spec.ts"} {
			files[name] = "test\n"
		}
		for _, dir := range []string{"test", "tests", "testdata", "e2e", "fixtures", "__tests__", "__fixtures__", "__mocks__"} {
			files["pkg/"+dir+"/x.txt"] = "test\n"
		}
		for _, name := range []string{"guide.md", "manual.rst", "book.adoc", "LICENSE", "LICENSE.txt"} {
			files[name] = "docs\n"
		}
		files["sub/docs/note.txt"] = "docs\n"
		files["文档/指南.md"] = "docs\n"
		files["go.sum.bak"] = "code\n"
		files["docsx/a.txt"] = "code\n"
		files["testing/x.go"] = "code\n"
		files["dir with space/file name.go"] = "code\n"
		files["目录/文件.go"] = "code\n"
		files["line\nbreak.txt"] = "code\n"
		tip := repo.Commit(feature, files)
		got, err := f.M.ChangeSize(ctx, project.ID, tip, base)
		if err != nil {
			t.Fatalf("ChangeSize patterns: %v", err)
		}
		changeSizeRequireSize(t, got, Size{
			Base:      base,
			Commits:   []string{tip},
			Generated: Lines{Files: 14, Added: 14},
			Test:      Lines{Files: 12, Added: 12},
			Docs:      Lines{Files: 7, Added: 7},
			Code:      Lines{Files: 6, Added: 6},
			Rules:     2,
		})
	})
}

// TestChangeSizeClonesAndAlternates checks clone selection, alternate object
// stores, unreadable clones, unpushed commits and shallow clone handling.
func TestChangeSizeClonesAndAlternates(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()

	t.Run("tip only in other clone", func(t *testing.T) {
		const projectName = "example/size-clones-tip"
		repo, project := changeSizeRegister(t, f, projectName)
		clone := repo.Path()
		base := repo.Commit(clone, map[string]string{"base.txt": "b\n"})
		repo.Push(clone, "main")
		other := repo.Clone("clones/tip-other")
		otherTip := repo.Commit(other, map[string]string{"tip.go": "t\n"})
		if err := f.M.AddClone(f.DB, project.ID, other); err != nil {
			t.Fatalf("AddClone other: %v", err)
		}
		logPath := filepath.Join(t.TempDir(), "git.log")
		changeSizeInstallGit(t, f, changeSizeLoggingGitBody(changeSizeRealGit(t), logPath))

		got, err := f.M.ChangeSize(ctx, project.ID, otherTip, base)
		if err != nil {
			t.Fatalf("ChangeSize tip in other clone: %v", err)
		}
		changeSizeRequireSize(t, got, Size{
			Base:    base,
			Commits: []string{otherTip},
			Code:    Lines{Files: 1, Added: 1},
			Rules:   2,
		})
		args, alt := changeSizeDiffCall(t, changeSizeReadLog(t, logPath))
		if !strings.Contains(args, "-C "+other) {
			t.Errorf("diff args = %q, want execution in clone %s", args, other)
		}
		if !strings.Contains(alt, filepath.Join(clone, ".git", "objects")) {
			t.Errorf("alternates = %q, want registered clone objects %s", alt, filepath.Join(clone, ".git", "objects"))
		}
	})

	t.Run("registered clone preferred", func(t *testing.T) {
		const projectName = "example/size-clones-prefer"
		repo, project := changeSizeRegister(t, f, projectName)
		clone := repo.Path()
		base := repo.RemoteHeads()["main"]
		tip := repo.Commit(clone, map[string]string{"pref.go": "1\n"})
		repo.Push(clone, "main")
		other := repo.Clone("clones/prefer-other")
		if err := f.M.AddClone(f.DB, project.ID, other); err != nil {
			t.Fatalf("AddClone other: %v", err)
		}
		logPath := filepath.Join(t.TempDir(), "git.log")
		changeSizeInstallGit(t, f, changeSizeLoggingGitBody(changeSizeRealGit(t), logPath))

		got, err := f.M.ChangeSize(ctx, project.ID, tip, base)
		if err != nil {
			t.Fatalf("ChangeSize registered preferred: %v", err)
		}
		changeSizeRequireSize(t, got, Size{
			Base:    base,
			Commits: []string{tip},
			Code:    Lines{Files: 1, Added: 1},
			Rules:   2,
		})
		args, alt := changeSizeDiffCall(t, changeSizeReadLog(t, logPath))
		if !strings.Contains(args, "-C "+clone) {
			t.Errorf("diff args = %q, want execution in registered clone %s", args, clone)
		}
		if !strings.Contains(alt, filepath.Join(other, ".git", "objects")) {
			t.Errorf("alternates = %q, want other clone objects %s", alt, filepath.Join(other, ".git", "objects"))
		}
	})

	t.Run("base only in other clone", func(t *testing.T) {
		const projectName = "example/size-clones-alt-base"
		repo, project := changeSizeRegister(t, f, projectName)
		clone := repo.Path()
		c1 := repo.RemoteHeads()["main"]
		other := repo.Clone("clones/alt-base")
		base := repo.Commit(other, map[string]string{"basefile.txt": "base\n"})
		if err := f.M.AddClone(f.DB, project.ID, other); err != nil {
			t.Fatalf("AddClone other: %v", err)
		}
		treeOut, err := repo.Git(clone, "rev-parse", c1+"^{tree}")
		if err != nil {
			t.Fatalf("read base tree: %v", err)
		}
		tip := changeSizeWriteCommitObject(t, repo, clone, strings.TrimSpace(treeOut), base, "tip with alternate base")
		got, err := f.M.ChangeSize(ctx, project.ID, tip, base)
		if err != nil {
			t.Fatalf("ChangeSize base in other clone: %v", err)
		}
		changeSizeRequireSize(t, got, Size{
			Base:    base,
			Commits: []string{tip},
			Code:    Lines{Files: 1, Deleted: 1},
			Rules:   2,
		})
	})

	t.Run("missing clone", func(t *testing.T) {
		const projectName = "example/size-clones-missing"
		repo, project := changeSizeRegister(t, f, projectName)
		clone := repo.Path()
		base := repo.RemoteHeads()["main"]
		tip := repo.Commit(clone, map[string]string{"m.go": "m\n"})
		missing := filepath.Join(t.TempDir(), "missing-clone")
		if err := f.M.AddClone(f.DB, project.ID, missing); err != nil {
			t.Fatalf("AddClone missing: %v", err)
		}
		_, err := f.M.ChangeSize(ctx, project.ID, tip, base)
		appErr := originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, missing) || !strings.Contains(appErr.Detail, "not a git repository") {
			t.Errorf("detail = %q, want missing clone %s and reason", appErr.Detail, missing)
		}
	})

	t.Run("only shallow clone holds commit", func(t *testing.T) {
		const projectName = "example/size-shallow"
		repo, project := changeSizeRegister(t, f, projectName)
		c1 := repo.RemoteHeads()["main"]
		holder := repo.Clone("shallow-holder")
		s1 := repo.Commit(holder, map[string]string{"s1.go": "s\n"})
		repo.Push(holder, "main")
		shallow := registerShallowClone(t, f, projectName)
		if err := f.M.AddClone(f.DB, project.ID, shallow); err != nil {
			t.Fatalf("AddClone shallow: %v", err)
		}
		_, err := f.M.ChangeSize(ctx, project.ID, s1, c1)
		detail := changeSizeRequireComputationError(t, err)
		if !strings.Contains(detail, shallow) || !strings.Contains(detail, "tip") {
			t.Errorf("tip in shallow detail = %q, want shallow clone %s and tip", detail, shallow)
		}
		_, err = f.M.ChangeSize(ctx, project.ID, c1, s1)
		detail = changeSizeRequireComputationError(t, err)
		if !strings.Contains(detail, shallow) || !strings.Contains(detail, "base") {
			t.Errorf("base in shallow detail = %q, want shallow clone %s and base", detail, shallow)
		}
	})

	t.Run("multiple shallow clones only one holds", func(t *testing.T) {
		const projectName = "example/size-shallow-multiple"
		repo, project := changeSizeRegister(t, f, projectName)
		clone := repo.Path()
		c1 := repo.RemoteHeads()["main"]
		holder := repo.Clone("shallow-multiple-holder")
		s1 := repo.Commit(holder, map[string]string{"s1.go": "s\n"})
		repo.Push(holder, "main")
		shallow1 := registerShallowClone(t, f, projectName)
		repo.Commit(holder, map[string]string{"s2.go": "s\n"})
		repo.Push(holder, "main")
		shallow2 := registerShallowClone(t, f, projectName)
		for _, shallow := range []string{shallow1, shallow2} {
			if err := f.M.AddClone(f.DB, project.ID, shallow); err != nil {
				t.Fatalf("AddClone shallow %s: %v", shallow, err)
			}
		}
		_, err := f.M.ChangeSize(ctx, project.ID, s1, c1)
		detail := changeSizeRequireComputationError(t, err)
		if !strings.Contains(detail, "tip") || !strings.Contains(detail, s1) || !strings.Contains(detail, shallow1) {
			t.Errorf("tip shallow detail = %q, want tip, %s and %s", detail, s1, shallow1)
		}
		if strings.Contains(detail, shallow2) {
			t.Errorf("tip shallow detail = %q, must not name clone %s that does not hold %s", detail, shallow2, s1)
		}
		localTip := repo.Commit(clone, map[string]string{"local.go": "l\n"})
		_, err = f.M.ChangeSize(ctx, project.ID, localTip, s1)
		detail = changeSizeRequireComputationError(t, err)
		if !strings.Contains(detail, "base") || !strings.Contains(detail, s1) || !strings.Contains(detail, shallow1) {
			t.Errorf("base shallow detail = %q, want base, %s and %s", detail, s1, shallow1)
		}
		if strings.Contains(detail, shallow2) {
			t.Errorf("base shallow detail = %q, must not name clone %s that does not hold %s", detail, shallow2, s1)
		}
	})

	t.Run("three complete clones and later target head", func(t *testing.T) {
		const projectName = "example/size-clones-three"
		repo, project := changeSizeRegister(t, f, projectName)
		clone := repo.Path()
		c1 := repo.RemoteHeads()["main"]
		early := repo.Clone("clones/early-other")
		late := repo.Clone("clones/late-holder")
		base := repo.Commit(late, map[string]string{"base-only.txt": "b\n"})
		treeOut, err := repo.Git(clone, "rev-parse", c1+"^{tree}")
		if err != nil {
			t.Fatalf("read tip tree: %v", err)
		}
		tip := changeSizeWriteCommitObject(t, repo, clone, strings.TrimSpace(treeOut), base, "tip for later target head")
		for _, other := range []string{early, late} {
			if err = f.M.AddClone(f.DB, project.ID, other); err != nil {
				t.Fatalf("AddClone %s: %v", other, err)
			}
		}
		changeSizeSetTargetHead(t, f, project.ID, base)
		logPath := filepath.Join(t.TempDir(), "git.log")
		changeSizeInstallGit(t, f, changeSizeLoggingGitBody(changeSizeRealGit(t), logPath))
		want := Size{
			Base:    base,
			Commits: []string{tip},
			Code:    Lines{Files: 1, Deleted: 1},
			Rules:   2,
		}
		got, err := f.M.ChangeSize(ctx, project.ID, tip, base)
		if err != nil {
			t.Fatalf("ChangeSize explicit base in later clone: %v", err)
		}
		changeSizeRequireSize(t, got, want)
		args, alt := changeSizeDiffCall(t, changeSizeReadLog(t, logPath))
		if !strings.Contains(args, "-C "+clone) {
			t.Errorf("diff args = %q, want execution in registered clone %s", args, clone)
		}
		for _, other := range []string{early, late} {
			objects := filepath.Join(other, ".git", "objects")
			if !strings.Contains(alt, objects) {
				t.Errorf("alternates = %q, want objects %s", alt, objects)
			}
		}
		derived, err := f.M.ChangeSize(ctx, project.ID, tip, "")
		if err != nil {
			t.Fatalf("ChangeSize derived base in later clone: %v", err)
		}
		wantDerived := want
		wantDerived.BaseDerived = true
		changeSizeRequireSize(t, derived, wantDerived)
	})
}

// TestChangeSizeShallowAndMissingClassification checks error classification for shallow clones, missing commits, target branch tips and unrelated histories.
func TestChangeSizeShallowAndMissingClassification(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()

	t.Run("shallow clone present but commits missing", func(t *testing.T) {
		const projectName = "example/size-shallow-missing"
		repo, project := changeSizeRegister(t, f, projectName)
		clone := repo.Path()
		c1 := repo.RemoteHeads()["main"]
		tip := repo.Commit(clone, map[string]string{"tip.go": "t\n"})
		shallow := registerShallowClone(t, f, projectName)
		if err := f.M.AddClone(f.DB, project.ID, shallow); err != nil {
			t.Fatalf("AddClone shallow: %v", err)
		}
		missing := strings.Repeat("deadbeef", 5)
		_, err := f.M.ChangeSize(ctx, project.ID, missing, c1)
		appErr := originRequireCode(t, err, apperr.InvalidArgument)
		if !strings.Contains(appErr.Detail, "tip") || !strings.Contains(appErr.Detail, missing) {
			t.Errorf("missing tip detail = %q, want tip and %s", appErr.Detail, missing)
		}
		_, err = f.M.ChangeSize(ctx, project.ID, tip, missing)
		appErr = originRequireCode(t, err, apperr.InvalidArgument)
		if !strings.Contains(appErr.Detail, "base") || !strings.Contains(appErr.Detail, missing) {
			t.Errorf("missing base detail = %q, want base and %s", appErr.Detail, missing)
		}
	})

	t.Run("commits only in shallow clone", func(t *testing.T) {
		const projectName = "example/size-shallow-only"
		repo, project := changeSizeRegister(t, f, projectName)
		c1 := repo.RemoteHeads()["main"]
		holder := repo.Clone("shallow-only-holder")
		s1 := repo.Commit(holder, map[string]string{"s1.go": "s\n"})
		repo.Push(holder, "main")
		shallow := registerShallowClone(t, f, projectName)
		if err := f.M.AddClone(f.DB, project.ID, shallow); err != nil {
			t.Fatalf("AddClone shallow: %v", err)
		}
		_, err := f.M.ChangeSize(ctx, project.ID, s1, c1)
		detail := changeSizeRequireComputationError(t, err)
		if !strings.Contains(detail, shallow) || !strings.Contains(detail, "tip") {
			t.Errorf("shallow tip detail = %q, want shallow clone %s and tip", detail, shallow)
		}
		_, err = f.M.ChangeSize(ctx, project.ID, c1, s1)
		detail = changeSizeRequireComputationError(t, err)
		if !strings.Contains(detail, shallow) || !strings.Contains(detail, "base") {
			t.Errorf("shallow base detail = %q, want shallow clone %s and base", detail, shallow)
		}
	})

	t.Run("target head missing from all clones", func(t *testing.T) {
		const projectName = "example/size-target-missing"
		repo, project := changeSizeRegister(t, f, projectName)
		clone := repo.Path()
		tip := repo.Commit(clone, map[string]string{"tip.go": "t\n"})
		shallow := registerShallowClone(t, f, projectName)
		if err := f.M.AddClone(f.DB, project.ID, shallow); err != nil {
			t.Fatalf("AddClone shallow: %v", err)
		}
		missing := strings.Repeat("feedface", 5)
		changeSizeSetTargetHead(t, f, project.ID, missing)
		_, err := f.M.ChangeSize(ctx, project.ID, tip, "")
		appErr := originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, "target branch") || !strings.Contains(appErr.Detail, missing) {
			t.Errorf("missing target detail = %q, want target branch and %s", appErr.Detail, missing)
		}
	})

	t.Run("target head only in shallow clone", func(t *testing.T) {
		const projectName = "example/size-target-shallow"
		repo, project := changeSizeRegister(t, f, projectName)
		clone := repo.Path()
		holder := repo.Clone("shallow-target-holder")
		s1 := repo.Commit(holder, map[string]string{"s1.go": "s\n"})
		repo.Push(holder, "main")
		shallow := registerShallowClone(t, f, projectName)
		if err := f.M.AddClone(f.DB, project.ID, shallow); err != nil {
			t.Fatalf("AddClone shallow: %v", err)
		}
		tip := repo.Commit(clone, map[string]string{"tip.go": "t\n"})
		changeSizeSetTargetHead(t, f, project.ID, s1)
		_, err := f.M.ChangeSize(ctx, project.ID, tip, "")
		detail := changeSizeRequireComputationError(t, err)
		if !strings.Contains(detail, shallow) || !strings.Contains(detail, "target branch") || !strings.Contains(detail, s1) {
			t.Errorf("shallow target detail = %q, want shallow clone %s, target branch and %s", detail, shallow, s1)
		}
	})

	t.Run("no common ancestor", func(t *testing.T) {
		const projectName = "example/size-no-common"
		repo, project := changeSizeRegister(t, f, projectName)
		clone := repo.Path()
		c1 := repo.RemoteHeads()["main"]
		treeOut, err := repo.Git(clone, "rev-parse", c1+"^{tree}")
		if err != nil {
			t.Fatalf("read tree: %v", err)
		}
		orphanOut, err := repo.Git(clone, "commit-tree", strings.TrimSpace(treeOut), "-m", "orphan")
		if err != nil {
			t.Fatalf("create orphan commit: %v", err)
		}
		orphan := strings.TrimSpace(orphanOut)
		changeSizeSetTargetHead(t, f, project.ID, c1)
		_, err = f.M.ChangeSize(ctx, project.ID, orphan, "")
		appErr := originRequireCode(t, err, apperr.InvalidArgument)
		if !strings.Contains(appErr.Detail, "no common ancestor") || !strings.Contains(appErr.Detail, "target branch") {
			t.Errorf("no common ancestor detail = %q, want no common ancestor and target branch", appErr.Detail)
		}
	})

	t.Run("registered clone is shallow for tip", func(t *testing.T) {
		const projectName = "example/size-registered-shallow-tip"
		repo := f.Repo(projectName)
		c1 := repo.RemoteHeads()["main"]
		complete := repo.Clone("clones/registered-shallow-complete")
		holder := repo.Clone("registered-shallow-holder")
		s1 := repo.Commit(holder, map[string]string{"s1.go": "s\n"})
		repo.Push(holder, "main")
		shallow := registerShallowClone(t, f, projectName)
		project := changeSizeRegisterShallowPath(t, f, shallow)
		if err := f.M.AddClone(f.DB, project.ID, complete); err != nil {
			t.Fatalf("AddClone complete: %v", err)
		}
		_, err := f.M.ChangeSize(ctx, project.ID, s1, c1)
		detail := changeSizeRequireComputationError(t, err)
		if !strings.Contains(detail, "tip") || !strings.Contains(detail, s1) || !strings.Contains(detail, shallow) {
			t.Errorf("tip in registered shallow detail = %q, want tip, %s and %s", detail, s1, shallow)
		}
		missing := strings.Repeat("deadbeef", 5)
		_, err = f.M.ChangeSize(ctx, project.ID, missing, c1)
		appErr := originRequireCode(t, err, apperr.InvalidArgument)
		if !strings.Contains(appErr.Detail, "tip") || !strings.Contains(appErr.Detail, missing) {
			t.Errorf("missing tip with registered shallow detail = %q, want tip and %s", appErr.Detail, missing)
		}
	})

	t.Run("registered clone is shallow for base", func(t *testing.T) {
		const projectName = "example/size-registered-shallow-base"
		repo := f.Repo(projectName)
		c1 := repo.RemoteHeads()["main"]
		complete := repo.Clone("clones/registered-shallow-base-complete")
		holder := repo.Clone("registered-shallow-base-holder")
		base := repo.Commit(holder, map[string]string{"base.go": "b\n"})
		repo.Push(holder, "main")
		shallow := registerShallowClone(t, f, projectName)
		project := changeSizeRegisterShallowPath(t, f, shallow)
		if err := f.M.AddClone(f.DB, project.ID, complete); err != nil {
			t.Fatalf("AddClone complete: %v", err)
		}
		treeOut, err := repo.Git(complete, "rev-parse", c1+"^{tree}")
		if err != nil {
			t.Fatalf("read base tree: %v", err)
		}
		tip := changeSizeWriteCommitObject(t, repo, complete, strings.TrimSpace(treeOut), base, "tip with registered shallow base")
		_, err = f.M.ChangeSize(ctx, project.ID, tip, base)
		detail := changeSizeRequireComputationError(t, err)
		if !strings.Contains(detail, "base") || !strings.Contains(detail, base) || !strings.Contains(detail, shallow) {
			t.Errorf("base in registered shallow detail = %q, want base, %s and %s", detail, base, shallow)
		}
		missing := strings.Repeat("feedface", 5)
		_, err = f.M.ChangeSize(ctx, project.ID, tip, missing)
		appErr := originRequireCode(t, err, apperr.InvalidArgument)
		if !strings.Contains(appErr.Detail, "base") || !strings.Contains(appErr.Detail, missing) {
			t.Errorf("missing base with registered shallow detail = %q, want base and %s", appErr.Detail, missing)
		}
	})
}

// TestChangeSizeGitVersionAndFailures checks the git 2.41 gate, that other
// commit queries still work on the same Runner, and readable git failures.
func TestChangeSizeGitVersionAndFailures(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/size-version"
	repo, project := changeSizeRegister(t, f, projectName)
	clone := repo.Path()
	ctx := t.Context()
	base := repo.RemoteHeads()["main"]
	tip := repo.Commit(clone, map[string]string{"v.go": "v\n"})

	t.Run("git 2.40 gate", func(t *testing.T) {
		logPath := filepath.Join(t.TempDir(), "git.log")
		body := changeSizeVersionGitBody(changeSizeRealGit(t), logPath, "2.40.5")
		changeSizeInstallGit(t, f, body)

		_, err := f.M.ChangeSize(ctx, project.ID, tip, base)
		appErr := originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, "2.41") || !strings.Contains(appErr.Detail, "2.40.5") {
			t.Errorf("detail = %q, want required 2.41 and found 2.40.5", appErr.Detail)
		}
		calls := changeSizeReadLog(t, logPath)
		if len(calls) != 1 || !strings.Contains(calls[0], "version") {
			t.Errorf("git 2.40 calls = %v, want only version", calls)
		}
		for _, line := range calls {
			for _, forbidden := range []string{"--numstat", "rev-list", "cat-file", "check-attr", "--source", "rev-parse", "merge-base"} {
				if strings.Contains(line, forbidden) {
					t.Errorf("git 2.40 call ran %s: %s", forbidden, line)
				}
			}
		}

		raw, state, err := f.M.ResolveCommit(ctx, project.ID, tip)
		full := changeSizeResolvedSHA(raw)
		if err != nil || state != CommitExists || full != tip {
			t.Errorf("ResolveCommit with git 2.40 = %q, %q, %v; want %q, %q, nil", full, state, err, tip, CommitExists)
		}
		segment, err := f.M.SegmentCommits(ctx, project.ID, tip, base)
		if err != nil || !slices.Equal(segment, []string{tip}) {
			t.Errorf("SegmentCommits with git 2.40 = %v, %v; want [%s], nil", segment, err, tip)
		}
	})

	t.Run("git 2.41 allowed", func(t *testing.T) {
		logPath := filepath.Join(t.TempDir(), "git.log")
		body := changeSizeVersionGitBody(changeSizeRealGit(t), logPath, "2.41.0")
		changeSizeInstallGit(t, f, body)
		got, err := f.M.ChangeSize(ctx, project.ID, tip, base)
		if err != nil {
			t.Fatalf("ChangeSize with git 2.41: %v", err)
		}
		changeSizeRequireSize(t, got, Size{
			Base:    base,
			Commits: []string{tip},
			Code:    Lines{Files: 1, Added: 1},
			Rules:   2,
		})
		diffCalls, attrCalls := 0, 0
		for _, line := range changeSizeReadLog(t, logPath) {
			if strings.Contains(line, "diff --numstat") {
				diffCalls++
			}
			if strings.Contains(line, "check-attr") {
				attrCalls++
			}
		}
		if diffCalls != 1 || attrCalls != 1 {
			t.Errorf("git 2.41 calls: diff --numstat %d, check-attr %d; want 1 each", diffCalls, attrCalls)
		}
	})

	t.Run("git error readable", func(t *testing.T) {
		script := fmt.Sprintf(`#!/bin/sh
for arg in "$@"; do
  if [ "$arg" = "--numstat" ]; then
    printf 'fatal: simulated diff failure\n' >&2
    exit 128
  fi
done
exec %s "$@"
`, originShellQuote(changeSizeRealGit(t)))
		changeSizeInstallGit(t, f, script)
		_, err := f.M.ChangeSize(ctx, project.ID, tip, base)
		detail := changeSizeRequireComputationError(t, err)
		if !strings.Contains(detail, "simulated diff failure") {
			t.Errorf("detail = %q, want git failure text", detail)
		}
		if strings.Contains(detail, "invalid-argument") || strings.Contains(detail, string(apperr.ExternalUnavailable)) {
			t.Errorf("detail = %q, must not contain an error code", detail)
		}
	})

	t.Run("empty commit list", func(t *testing.T) {
		script := fmt.Sprintf(`#!/bin/sh
for arg in "$@"; do
  if [ "$arg" = "rev-list" ]; then
    exit 0
  fi
done
exec %s "$@"
`, originShellQuote(changeSizeRealGit(t)))
		changeSizeInstallGit(t, f, script)
		_, err := f.M.ChangeSize(ctx, project.ID, tip, base)
		if err == nil {
			t.Fatal("error = nil, want computation error for empty commit list")
		}
		if code, ok := apperr.CodeOf(err); ok {
			t.Fatalf("error code = %s, want plain computation error: %v", code, err)
		}
		for _, want := range []string{"cannot list commits", base, tip} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("detail = %q, want %q", err.Error(), want)
			}
		}
	})
}

// TestChangeSizeTimeoutAndCancel checks the 30-second limit for diff,
// attributes and merge base, that other callers continue, and cancellation.
func TestChangeSizeTimeoutAndCancel(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/size-timeout"
	repo, project := changeSizeRegister(t, f, projectName)
	clone := repo.Path()
	ctx := context.Background()
	base := repo.RemoteHeads()["main"]
	tip := repo.Commit(clone, map[string]string{"timeout.go": "t\n"})
	changeSizeSetTargetHead(t, f, project.ID, base)

	t.Run("diff", func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "started")
		pidfile := filepath.Join(t.TempDir(), "pid")
		body := changeSizeHangGitBody(changeSizeRealGit(t), marker, pidfile, "--numstat")
		changeSizeRunHangingCall(t, f, body, marker, pidfile, clone, func(ctx context.Context) error {
			_, err := f.M.ChangeSize(ctx, project.ID, tip, base)
			return err
		})
	})

	t.Run("attributes", func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "started")
		pidfile := filepath.Join(t.TempDir(), "pid")
		body := changeSizeHangGitBody(changeSizeRealGit(t), marker, pidfile, "check-attr")
		changeSizeRunHangingCall(t, f, body, marker, pidfile, clone, func(ctx context.Context) error {
			_, err := f.M.ChangeSize(ctx, project.ID, tip, base)
			return err
		})
	})

	t.Run("merge base", func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "started")
		pidfile := filepath.Join(t.TempDir(), "pid")
		body := changeSizeHangGitBody(changeSizeRealGit(t), marker, pidfile, "merge-base")
		changeSizeRunHangingCall(t, f, body, marker, pidfile, clone, func(ctx context.Context) error {
			_, err := f.M.ChangeSize(ctx, project.ID, tip, "")
			return err
		})
	})

	t.Run("git version", func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "started")
		pidfile := filepath.Join(t.TempDir(), "pid")
		body := changeSizeHangGitBody(changeSizeRealGit(t), marker, pidfile, "version")
		changeSizeRunHangingCall(t, f, body, marker, pidfile, changeSizeBranch(project.Target), func(ctx context.Context) error {
			_, err := f.M.ChangeSize(ctx, project.ID, tip, base)
			return err
		})
	})

	t.Run("shallow lookup", func(t *testing.T) {
		const shallowProjectName = "example/size-timeout-shallow"
		shallowRepo, shallowProject := changeSizeRegister(t, f, shallowProjectName)
		c1 := shallowRepo.RemoteHeads()["main"]
		holder := shallowRepo.Clone("timeout-shallow-holder")
		s1 := shallowRepo.Commit(holder, map[string]string{"s1.go": "s\n"})
		shallowRepo.Push(holder, "main")
		shallow := registerShallowClone(t, f, shallowProjectName)
		if err := f.M.AddClone(f.DB, shallowProject.ID, shallow); err != nil {
			t.Fatalf("AddClone shallow: %v", err)
		}
		marker := filepath.Join(t.TempDir(), "started")
		pidfile := filepath.Join(t.TempDir(), "pid")
		body := changeSizeHangDirGitBody(changeSizeRealGit(t), shallow, marker, pidfile, "cat-file")
		changeSizeRunHangingCall(t, f, body, marker, pidfile, shallow, func(ctx context.Context) error {
			_, err := f.M.ChangeSize(ctx, shallowProject.ID, s1, c1)
			return err
		})
	})

	t.Run("budget from entry", func(t *testing.T) {
		earlyMarker := filepath.Join(t.TempDir(), "early-started")
		earlyPID := filepath.Join(t.TempDir(), "early-pid")
		lateMarker := filepath.Join(t.TempDir(), "late-started")
		latePID := filepath.Join(t.TempDir(), "late-pid")
		gate := filepath.Join(t.TempDir(), "gate")
		body := fmt.Sprintf(`#!/bin/sh
for arg in "$@"; do
  if [ "$arg" = "version" ] && [ ! -e %s ]; then
    printf 'started' > %s
    printf '%%s\n' "$$" > %s
    while [ ! -e %s ]; do :; done
    exec %s "$@"
  fi
done
for arg in "$@"; do
  if [ "$arg" = "--numstat" ]; then
    printf 'started' > %s
    printf '%%s\n' "$$" > %s
    exec sleep 30
  fi
done
exec %s "$@"
`, originShellQuote(gate), originShellQuote(earlyMarker), originShellQuote(earlyPID), originShellQuote(gate),
			originShellQuote(changeSizeRealGit(t)), originShellQuote(lateMarker), originShellQuote(latePID), originShellQuote(changeSizeRealGit(t)))
		changeSizeInstallGit(t, f, body)
		drainClockWaiters(t, f)
		result := make(chan error, 1)
		go func() {
			_, err := f.M.ChangeSize(ctx, project.ID, tip, base)
			result <- err
		}()
		earlyPid := changeSizeWaitStarted(t, earlyMarker, earlyPID)
		originWaitFor(t, "deadline waiter", func() bool { return f.Clock.Waiters() > 0 })
		if got := f.Clock.Waiters(); got != 1 {
			t.Fatalf("registered %d deadline waiters, want 1", got)
		}
		f.Clock.Advance(10 * time.Second)
		if err := os.WriteFile(gate, []byte("go"), 0o600); err != nil {
			t.Fatalf("release version command: %v", err)
		}
		latePid := changeSizeWaitStarted(t, lateMarker, latePID)
		originWaitFor(t, "version command exit", func() bool { return !fetchAlive(earlyPid) })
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
		appErr := originRequireCode(t, err, apperr.ExternalUnavailable)
		for _, want := range []string{"timed out (30 seconds)", clone} {
			if !strings.Contains(appErr.Detail, want) {
				t.Errorf("detail = %q, want %q", appErr.Detail, want)
			}
		}
		for _, unwanted := range []string{"context deadline exceeded", string(apperr.ExternalUnavailable)} {
			if strings.Contains(appErr.Detail, unwanted) {
				t.Errorf("detail = %q, must not contain %q", appErr.Detail, unwanted)
			}
		}
		if fetchAlive(latePid) {
			t.Errorf("hanging git process %d is still running after the limit", latePid)
		}
	})

	t.Run("other call unaffected", func(t *testing.T) {
		otherRepo, otherProject := changeSizeRegister(t, f, "example/size-timeout-other")
		otherClone := otherRepo.Path()
		otherBase := otherRepo.RemoteHeads()["main"]
		otherTip := otherRepo.Commit(otherClone, map[string]string{"other.go": "o\n"})
		marker := filepath.Join(t.TempDir(), "started")
		pidfile := filepath.Join(t.TempDir(), "pid")
		body := changeSizeHangDirGitBody(changeSizeRealGit(t), clone, marker, pidfile, "--numstat")
		changeSizeInstallGit(t, f, body)
		drainClockWaiters(t, f)

		result := make(chan error, 1)
		go func() {
			_, err := f.M.ChangeSize(ctx, project.ID, tip, base)
			result <- err
		}()
		pid := changeSizeWaitStarted(t, marker, pidfile)
		originWaitFor(t, "deadline waiter", func() bool { return f.Clock.Waiters() > 0 })

		got, err := f.M.ChangeSize(ctx, otherProject.ID, otherTip, otherBase)
		if err != nil {
			t.Fatalf("unrelated ChangeSize: %v", err)
		}
		changeSizeRequireSize(t, got, Size{
			Base:    otherBase,
			Commits: []string{otherTip},
			Code:    Lines{Files: 1, Added: 1},
			Rules:   2,
		})

		f.Clock.Advance(29 * time.Second)
		select {
		case err := <-result:
			t.Fatalf("hanging call returned before the limit: %v", err)
		default:
		}
		f.Clock.Advance(time.Second)
		var hangErr error
		select {
		case hangErr = <-result:
		case <-time.After(5 * time.Second):
			t.Fatal("hanging call did not return after the limit")
		}
		appErr := originRequireCode(t, hangErr, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, "timed out (30 seconds)") || !strings.Contains(appErr.Detail, clone) {
			t.Errorf("detail = %q, want timeout and clone %s", appErr.Detail, clone)
		}
		if fetchAlive(pid) {
			t.Errorf("hanging git process %d is still running after the limit", pid)
		}
	})

	t.Run("caller cancel", func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "started")
		pidfile := filepath.Join(t.TempDir(), "pid")
		body := changeSizeHangGitBody(changeSizeRealGit(t), marker, pidfile, "--numstat")
		changeSizeInstallGit(t, f, body)
		drainClockWaiters(t, f)

		callCtx, cancel := context.WithCancelCause(context.Background())
		cause := errors.New("caller stopped the call")
		result := make(chan error, 1)
		go func() {
			_, err := f.M.ChangeSize(callCtx, project.ID, tip, base)
			result <- err
		}()
		pid := changeSizeWaitStarted(t, marker, pidfile)
		cancel(cause)
		var err error
		select {
		case err = <-result:
		case <-time.After(5 * time.Second):
			t.Fatal("ChangeSize did not return after caller cancellation")
		}
		if !errors.Is(err, cause) {
			t.Fatalf("cancel error = %v, want cause %v", err, cause)
		}
		if err != cause { //nolint:errorlint // The contract requires context.Cause(ctx) returned unchanged.
			t.Errorf("cancel error = %v, want context cause returned unchanged", err)
		}
		if fetchAlive(pid) {
			t.Errorf("hanging git process %d is still running after cancellation", pid)
		}
		drainClockWaiters(t, f)

		preCanceled, cancelNow := context.WithCancelCause(context.Background())
		cancelNow(cause)
		_, err = f.M.ChangeSize(preCanceled, project.ID, tip, base)
		if err != cause { //nolint:errorlint // The contract requires context.Cause(ctx) returned unchanged.
			t.Errorf("pre-canceled error = %v, want cause %v unchanged", err, cause)
		}
	})
}

// TestChangeSizeFixedConfigReadOnly checks fixed git configuration and
// read-only behavior: no database writes, clone writes or external diff runs.
func TestChangeSizeFixedConfigReadOnly(t *testing.T) {
	fault := dbtest.NewWriteFault()
	f := newFixture(t, snapshotFaultModule(fault))
	const projectName = "example/size-fixed"
	repo, project := changeSizeRegister(t, f, projectName)
	clone := repo.Path()
	ctx := t.Context()

	base := repo.Commit(clone, map[string]string{
		".gitattributes": "*.txt diff=evil\n",
		"code.txt":       "a\nb\nc\n",
		"gone.txt":       "x\n",
		"renamed.txt":    "rename-1\nrename-2\nrename-3\nrename-4\n",
		"binary.bin":     string([]byte{0x00, 0x01, 0x02, 0x03}),
	})
	if _, err := repo.Git(clone, "rm", "-q", "--", "gone.txt"); err != nil {
		t.Fatalf("remove gone.txt: %v", err)
	}
	if _, err := repo.Git(clone, "mv", "renamed.txt", "moved.txt"); err != nil {
		t.Fatalf("rename renamed.txt: %v", err)
	}
	tip := repo.Commit(clone, map[string]string{
		"code.txt":   "a\nB\nc\nd\n",
		"binary.bin": string([]byte{0x00, 0x01, 0x02, 0x03, 0x04}),
		"added.txt":  "new\n",
	})
	want := Size{
		Base:    base,
		Commits: []string{tip},
		Code:    Lines{Files: 5, Added: 3, Deleted: 2},
		Rules:   2,
	}
	clean, cleanErr := f.M.ChangeSize(ctx, project.ID, tip, base)
	if cleanErr != nil {
		t.Fatalf("ChangeSize clean: %v", cleanErr)
	}
	changeSizeRequireSize(t, clean, want)

	t.Run("successful operations do not fetch", func(t *testing.T) {
		const successProject = "example/size-readonly-success"
		successRepo, successProjectInfo := changeSizeRegister(t, f, successProject)
		successClone := successRepo.Path()
		oldOrigin := successRepo.RemoteHeads()["main"]
		publisher := successRepo.Clone("clones/readonly-publisher")
		remoteHead := successRepo.Commit(publisher, map[string]string{"remote.go": "r\n"})
		successRepo.Push(publisher, "main")
		if got := successRepo.RemoteHeads()["main"]; got != remoteHead || got == oldOrigin {
			t.Fatalf("remote main = %q, want newer commit %q distinct from %q", got, remoteHead, oldOrigin)
		}
		if cloneOrigin := originRunGit(t, successClone, "rev-parse", "refs/remotes/origin/main"); cloneOrigin != oldOrigin {
			t.Fatalf("clone origin/main = %q, want %q before test", cloneOrigin, oldOrigin)
		}
		successTip := successRepo.Commit(successClone, map[string]string{"success.go": "ok\n"})
		changeSizeSetTargetHead(t, f, successProjectInfo.ID, oldOrigin)
		refPath := filepath.Join(successClone, ".git", "refs", "remotes", "origin", "main")
		reflogPath := filepath.Join(successClone, ".git", "logs", "refs", "remotes", "origin", "main")
		refBefore := changeSizeReadFileState(t, refPath)
		reflogBefore := changeSizeReadFileState(t, reflogPath)
		logPath := filepath.Join(t.TempDir(), "git.log")
		changeSizeInstallGit(t, f, changeSizeLoggingGitBody(changeSizeRealGit(t), logPath))
		want := Size{
			Base:    oldOrigin,
			Commits: []string{successTip},
			Code:    Lines{Files: 1, Added: 1},
			Rules:   2,
		}
		got, err := f.M.ChangeSize(ctx, successProjectInfo.ID, successTip, oldOrigin)
		if err != nil {
			t.Fatalf("ChangeSize explicit base: %v", err)
		}
		changeSizeRequireSize(t, got, want)
		derived, err := f.M.ChangeSize(ctx, successProjectInfo.ID, successTip, "")
		if err != nil {
			t.Fatalf("ChangeSize derived base: %v", err)
		}
		wantDerived := want
		wantDerived.BaseDerived = true
		changeSizeRequireSize(t, derived, wantDerived)
		stats, err := f.M.git.Numstat(ctx, successClone, nil, oldOrigin, successTip)
		if err != nil {
			t.Fatalf("Runner.Numstat: %v", err)
		}
		if len(stats) != 1 || stats[0].Path != "success.go" || stats[0].Added != 1 || stats[0].Deleted != 0 || stats[0].Binary {
			t.Errorf("Runner.Numstat = %+v, want one success.go addition", stats)
		}
		attrs, err := f.M.git.CheckAttrs(ctx, successClone, nil, successTip, []string{"success.go"})
		if err != nil {
			t.Fatalf("Runner.CheckAttrs: %v", err)
		}
		if value := attrs["success.go"]["linguist-generated"]; value != "unspecified" {
			t.Errorf("Runner.CheckAttrs linguist-generated = %q, want unspecified", value)
		}
		for _, line := range changeSizeReadLog(t, logPath) {
			if strings.Contains(line, "fetch") {
				t.Errorf("successful operation ran fetch: %s", line)
			}
		}
		if refAfter := changeSizeReadFileState(t, refPath); !reflect.DeepEqual(refBefore, refAfter) {
			t.Errorf("origin/main ref changed: before %+v, after %+v", refBefore, refAfter)
		}
		if reflogAfter := changeSizeReadFileState(t, reflogPath); !reflect.DeepEqual(reflogBefore, reflogAfter) {
			t.Errorf("origin/main reflog changed: before %+v, after %+v", reflogBefore, reflogAfter)
		}
	})

	hostileDir := t.TempDir()
	marker := filepath.Join(hostileDir, "ran")
	script := "#!/bin/sh\nprintf ran >> " + originShellQuote(marker) + "\nexit 0\n"
	extScript := changeSizeWriteScript(t, hostileDir, "ext.sh", script)
	textconvScript := changeSizeWriteScript(t, hostileDir, "textconv.sh", script)
	hostileAttrText := "* binary\n* linguist-generated\n* linguist-documentation\n* devflow-test\n"
	hostileAttrs := filepath.Join(hostileDir, "attributes")
	if writeErr := os.WriteFile(hostileAttrs, []byte(hostileAttrText), 0o600); writeErr != nil {
		t.Fatalf("write hostile attributes: %v", writeErr)
	}
	missingOrder := filepath.Join(hostileDir, "missing-order-file")
	for _, config := range [][2]string{
		{"core.attributesFile", hostileAttrs},
		{"core.bigFileThreshold", "1"},
		{"diff.external", extScript},
		{"diff.evil.command", extScript},
		{"diff.evil.textconv", textconvScript},
		{"diff.evil.binary", "true"},
		{"diff.foo.command", extScript},
		{"diff.foo.textconv", textconvScript},
		{"diff.renames", "false"},
		{"diff.noprefix", "true"},
		{"diff.algorithm", "patience"},
		{"diff.renameLimit", "1"},
		{"diff.orderFile", missingOrder},
	} {
		if _, configErr := repo.Git(clone, "config", config[0], config[1]); configErr != nil {
			t.Fatalf("set clone config %s: %v", config[0], configErr)
		}
	}
	globalPath := os.Getenv("GIT_CONFIG_GLOBAL")
	globalData, err := os.ReadFile(globalPath)
	if err != nil {
		t.Fatalf("read global git config: %v", err)
	}
	hostileGlobal := filepath.Join(hostileDir, "gitconfig")
	var globalConfig strings.Builder
	globalConfig.Write(globalData)
	fmt.Fprintf(&globalConfig, "[core]\n\tattributesFile = %s\n\tbigFileThreshold = 1\n", strconv.Quote(hostileAttrs))
	fmt.Fprintf(&globalConfig, "[diff]\n\texternal = %s\n\trenames = false\n\tnoprefix = true\n\talgorithm = histogram\n\trenameLimit = 1\n\torderFile = %s\n", strconv.Quote(extScript), strconv.Quote(missingOrder))
	fmt.Fprintf(&globalConfig, "[diff \"evil\"]\n\tcommand = %s\n\ttextconv = %s\n\tbinary = true\n", strconv.Quote(extScript), strconv.Quote(textconvScript))
	if writeErr := os.WriteFile(hostileGlobal, []byte(globalConfig.String()), 0o600); writeErr != nil {
		t.Fatalf("write hostile global git config: %v", writeErr)
	}
	hostileSystem := filepath.Join(hostileDir, "system-config")
	if writeErr := os.WriteFile(hostileSystem, []byte(fmt.Sprintf("[core]\n\tattributesFile = %s\n\tbigFileThreshold = 1\n", strconv.Quote(hostileAttrs))), 0o600); writeErr != nil {
		t.Fatalf("write hostile system git config: %v", writeErr)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", hostileGlobal)
	t.Setenv("GIT_CONFIG_SYSTEM", hostileSystem)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "0")
	t.Setenv("GIT_EXTERNAL_DIFF", extScript)
	t.Setenv("GIT_ATTR_NOSYSTEM", "0")
	xdgAttrs := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "git", "attributes")
	originalXDG, err := os.ReadFile(xdgAttrs)
	if err != nil {
		t.Fatalf("read global attributes: %v", err)
	}
	t.Cleanup(func() {
		if restoreErr := os.WriteFile(xdgAttrs, originalXDG, 0o600); restoreErr != nil {
			t.Errorf("restore global attributes: %v", restoreErr)
		}
	})
	if writeErr := os.WriteFile(xdgAttrs, []byte(hostileAttrText), 0o600); writeErr != nil {
		t.Fatalf("write hostile global attributes: %v", writeErr)
	}
	repo.Edit(clone, func() {
		if editErr := os.WriteFile(filepath.Join(clone, ".gitattributes"), []byte("* binary\n* linguist-generated\n* devflow-test\n"), 0o600); editErr != nil {
			t.Fatalf("modify worktree .gitattributes: %v", editErr)
		}
		infoDir := filepath.Join(clone, ".git", "info")
		if editErr := os.MkdirAll(infoDir, 0o700); editErr != nil {
			t.Fatalf("create info dir: %v", editErr)
		}
		if editErr := os.WriteFile(filepath.Join(infoDir, "attributes"), []byte("*.txt binary\n"), 0o600); editErr != nil {
			t.Fatalf("write info attributes: %v", editErr)
		}
	})

	before := sandbox.Take(t, clone)
	fault.Arm(1)
	hostile, err := f.M.ChangeSize(ctx, project.ID, tip, base)
	fired := fault.Fired()
	fault.Arm(0)
	if fired {
		t.Errorf("ChangeSize ran a database write statement (error: %v)", err)
	}
	if err != nil {
		t.Fatalf("ChangeSize hostile config: %v", err)
	}
	after := sandbox.Take(t, clone)
	sandbox.AssertReadOnly(t, before, after, "main")
	if !reflect.DeepEqual(hostile, clean) {
		t.Errorf("ChangeSize under hostile config = %+v, want %+v", hostile, clean)
	}
	if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("external diff or textconv script ran: stat error = %v", statErr)
	}
}
