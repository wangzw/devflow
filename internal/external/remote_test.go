package external

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external/git"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/sandbox"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

func remotePart(m *module) part {
	return part{source: SourceRemote, name: "remote", read: m.readRemote}
}

func remoteRun(t *testing.T, f *fixture, id ProjectID) error {
	t.Helper()
	return runPart(t, f.M, id, remotePart(f.M))
}

func remoteMustRun(t *testing.T, f *fixture, id ProjectID) {
	t.Helper()
	if err := remoteRun(t, f, id); err != nil {
		t.Fatalf("remote part: %v", err)
	}
}

func remoteRequireReadError(t *testing.T, err error) *readError {
	t.Helper()
	var readErr *readError
	if !errors.As(err, &readErr) {
		t.Fatalf("error = %v (%T), want *readError", err, err)
	}
	if readErr.Reason == "" {
		t.Errorf("readError = %+v, want a non-empty reason", readErr)
	}
	return readErr
}

func remoteFacts(t *testing.T, f *fixture, id ProjectID) Facts {
	t.Helper()
	facts, err := f.M.Facts(f.DB, id)
	if err != nil {
		t.Fatalf("Facts: %v", err)
	}
	return facts
}

func remoteLoadTargetCommits(t *testing.T, f *fixture, id ProjectID) []TargetCommit {
	t.Helper()
	commits, err := f.M.TargetCommits(f.DB, id)
	if err != nil {
		t.Fatalf("TargetCommits: %v", err)
	}
	return commits
}

func remoteChanges(t *testing.T, f *fixture, id ProjectID) []Change {
	t.Helper()
	changes, err := f.M.Changes(f.DB, 0, 100)
	if err != nil {
		t.Fatalf("Changes: %v", err)
	}
	own := make([]Change, 0, len(changes))
	for _, change := range changes {
		if change.ProjectID == id {
			own = append(own, change)
		}
	}
	return own
}

func remoteMovedData(t *testing.T, change Change) TargetMovedData {
	t.Helper()
	if change.Kind != ChangeTargetMoved {
		t.Fatalf("change kind = %q, want %q", change.Kind, ChangeTargetMoved)
	}
	var data TargetMovedData
	if err := json.Unmarshal(change.Data, &data); err != nil {
		t.Fatalf("decode change data: %v", err)
	}
	return data
}

func remoteAssertTargetCommits(t *testing.T, repo *sandbox.Repo, clone string, got []TargetCommit, want []string, now time.Time) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("target commits = %+v, want %v", got, want)
	}
	for i, commit := range want {
		if got[i].Commit != commit {
			t.Errorf("target commit %d = %q, want %q", i, got[i].Commit, commit)
		}
		if !got[i].SeenAt.Equal(now) {
			t.Errorf("target commit %s SeenAt = %v, want %v", commit, got[i].SeenAt, now)
		}
		subject := targetGit(t, repo, clone, "log", "-1", "--format=%s", commit)
		author := targetGit(t, repo, clone, "log", "-1", "--format=%an", commit)
		if got[i].Subject != subject || got[i].Author != author {
			t.Errorf("target commit %s = %+v, want subject %q author %q", commit, got[i], subject, author)
		}
	}
}

func remotePlace(t *testing.T, branches []Branch, name string, remote bool, clone string) Place {
	t.Helper()
	for _, branch := range branches {
		if branch.Name != name {
			continue
		}
		for _, place := range branch.Places {
			if place.Remote == remote && place.Clone == clone {
				return place
			}
		}
		t.Fatalf("branch %q has no place remote=%v clone=%q: %+v", name, remote, clone, branch)
	}
	t.Fatalf("branch %q not in snapshot: %+v", name, branches)
	return Place{}
}

func remoteAssertBranch(t *testing.T, branches []Branch, name string, appearedAt, changedAt time.Time) Place {
	t.Helper()
	place := remotePlace(t, branches, name, true, "")
	for _, branch := range branches {
		if branch.Name == name {
			if !branch.AppearedAt.Equal(appearedAt) {
				t.Errorf("branch %q AppearedAt = %v, want %v", name, branch.AppearedAt, appearedAt)
			}
			break
		}
	}
	if !place.ChangedAt.Equal(changedAt) {
		t.Errorf("branch %q remote ChangedAt = %v, want %v", name, place.ChangedAt, changedAt)
	}
	return place
}

func remoteShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func remoteInstallFetchWrapper(t *testing.T, f *fixture, fetchBody string) func() {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("look up git: %v", err)
	}
	script := fmt.Sprintf(`#!/bin/sh
sub=
want=
for arg in "$@"; do
  if [ -n "$want" ]; then
    want=
    continue
  fi
  case "$arg" in
    -C|-c) want=1; continue ;;
  esac
  if [ -z "$sub" ]; then sub=$arg; fi
done
if [ "$sub" = fetch ]; then
%s
fi
exec %s "$@"
`, fetchBody, remoteShellQuote(realGit))
	wrapper := filepath.Join(t.TempDir(), "git")
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
		t.Fatalf("write git wrapper: %v", err)
	}
	previous := f.M.git
	f.M.git = git.New(git.Options{Git: wrapper, GH: f.Env.GH()})
	restored := false
	restore := func() {
		if restored {
			return
		}
		restored = true
		f.M.git = previous
	}
	t.Cleanup(restore)
	return restore
}

type remoteGitGate struct {
	startFile   *os.File
	releaseFile *os.File
}

func remoteInstallGatedGit(t *testing.T, f *fixture, subcommands ...string) *remoteGitGate {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("look up git: %v", err)
	}
	dir := t.TempDir()
	startPath := filepath.Join(dir, "start.fifo")
	releasePath := filepath.Join(dir, "release.fifo")
	for _, path := range []string{startPath, releasePath} {
		if mkErr := syscall.Mkfifo(path, 0o600); mkErr != nil {
			t.Fatalf("create fifo %s: %v", path, mkErr)
		}
	}
	startFile, err := os.OpenFile(startPath, os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("open start fifo: %v", err)
	}
	releaseFile, err := os.OpenFile(releasePath, os.O_RDWR, 0)
	if err != nil {
		_ = startFile.Close()
		t.Fatalf("open release fifo: %v", err)
	}
	patterns := make([]string, len(subcommands))
	for i, subcommand := range subcommands {
		patterns[i] = remoteShellQuote(subcommand)
	}
	script := fmt.Sprintf(`#!/bin/sh
sub=
want=
for arg in "$@"; do
  if [ -n "$want" ]; then
    want=
    continue
  fi
  case "$arg" in
    -C|-c) want=1; continue ;;
  esac
  if [ -z "$sub" ]; then sub=$arg; fi
done
block=1
if [ "$sub" = "ls-remote" ]; then
  for arg in "$@"; do
    if [ "$arg" = "--get-url" ]; then block=; fi
  done
fi
if [ -n "$block" ]; then
  case "$sub" in
    %s)
      printf 'start\n' > %s
      IFS= read -r _ < %s
      ;;
  esac
fi
exec %s "$@"
`, strings.Join(patterns, "|"), remoteShellQuote(startPath), remoteShellQuote(releasePath), remoteShellQuote(realGit))
	wrapper := filepath.Join(dir, "git")
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
		_ = startFile.Close()
		_ = releaseFile.Close()
		t.Fatalf("write git wrapper: %v", err)
	}
	previous := f.M.git
	f.M.git = git.New(git.Options{Git: wrapper, GH: f.Env.GH()})
	restored := false
	t.Cleanup(func() {
		_, _ = releaseFile.WriteString("go\n")
		_ = releaseFile.Close()
		_ = startFile.Close()
		if !restored {
			restored = true
			f.M.git = previous
		}
	})
	return &remoteGitGate{startFile: startFile, releaseFile: releaseFile}
}

func (g *remoteGitGate) waitStart(t *testing.T) {
	t.Helper()
	started := make(chan error, 1)
	go func() {
		_, err := bufio.NewReader(g.startFile).ReadString('\n')
		started <- err
	}()
	select {
	case err := <-started:
		if err != nil {
			t.Fatalf("read git start marker: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for the gated git command to start")
	}
}

func (g *remoteGitGate) release() {
	_, _ = g.releaseFile.WriteString("go\n")
}

func remoteRoundAsync(f *fixture, id ProjectID) <-chan error {
	result := make(chan error, 1)
	go func() {
		ctx := context.Background()
		in, err := f.M.loadRound(ctx, id)
		if err != nil {
			result <- err
			return
		}
		a, err := f.M.readRemote(ctx, in)
		if err != nil {
			result <- err
			return
		}
		if a == nil {
			result <- nil
			return
		}
		result <- f.M.commitPart(ctx, id, a, nil)
	}()
	return result
}

func remoteWaitResult(t *testing.T, result <-chan error) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("remote round did not return")
		return nil
	}
}

func remoteFastImportChain(t *testing.T, repo *sandbox.Repo, clone, branch, parent string, count int) string {
	t.Helper()
	var stream strings.Builder
	for i := 1; i <= count; i++ {
		fmt.Fprintf(&stream, "commit refs/heads/%s\n", branch)
		fmt.Fprintf(&stream, "mark :%d\n", i)
		ts := 1767225600 + i
		fmt.Fprintf(&stream, "author Test <test@example.com> %d +0000\n", ts)
		fmt.Fprintf(&stream, "committer Test <test@example.com> %d +0000\n", ts)
		message := fmt.Sprintf("rewrite %d\n", i)
		fmt.Fprintf(&stream, "data %d\n%s", len(message), message)
		if i == 1 {
			fmt.Fprintf(&stream, "from %s\n", parent)
		} else {
			fmt.Fprintf(&stream, "from :%d\n", i-1)
		}
		content := fmt.Sprintf("%d\n", i)
		fmt.Fprintf(&stream, "M 100644 inline rewrite.txt\ndata %d\n%s", len(content), content)
	}
	repo.Edit(clone, func() {
		cmd := exec.Command("git", "-c", "maintenance.auto=false", "-c", "gc.auto=0", "-C", clone, "fast-import", "--quiet")
		cmd.Stdin = strings.NewReader(stream.String())
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git fast-import: %v\n%s", err, out)
		}
	})
	return targetGit(t, repo, clone, "rev-parse", "refs/heads/"+branch)
}

// TestRemoteEmptyAndMissingClone checks the read failure when the project has
// no registered clone and when the registered clone path is gone.
func TestRemoteEmptyAndMissingClone(t *testing.T) {
	m := openModule(t, Options{Clock: testclock.New(fixtureStart), PollInterval: time.Minute})

	t.Run("no registered clone", func(t *testing.T) {
		id := addProject(t, m, Project{
			Name: "example/no-clone", Target: "main", Baseline: "base", RegisteredAt: fixtureStart,
		}, "")
		before := dbtest.Dump(t, m.db)
		err := runPart(t, m, id, remotePart(m))
		readErr := remoteRequireReadError(t, err)
		want := "the registered clone already belongs to another project; register it again with a new path"
		if readErr.Reason != want {
			t.Errorf("read error reason = %q, want %q", readErr.Reason, want)
		}
		if after := dbtest.Dump(t, m.db); after != before {
			t.Errorf("failed read changed the database")
		}
	})

	t.Run("missing clone path", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "absent")
		id := addProject(t, m, Project{
			Name: "example/missing-clone", Target: "main", Baseline: "base", RegisteredAt: fixtureStart,
		}, missing)
		before := dbtest.Dump(t, m.db)
		err := runPart(t, m, id, remotePart(m))
		readErr := remoteRequireReadError(t, err)
		if !strings.Contains(readErr.Reason, missing) {
			t.Errorf("read error reason = %q, want it to name %s", readErr.Reason, missing)
		}
		if after := dbtest.Dump(t, m.db); after != before {
			t.Errorf("failed read changed the database")
		}
	})
}

// TestRemoteWalkthrough checks the first step of the design walkthrough: a
// first read at baseline writes only the tip, and a later fast-forward writes
// the tip, new commits and one target-moved change and wakes subscribers.
func TestRemoteWalkthrough(t *testing.T) {
	f := newFixture(t)
	const name = "example/walkthrough"
	project := f.Register(name)
	repo := f.Repo(name)
	clone := repo.Path()
	base := project.Baseline
	wakes := f.M.Subscribe()

	remoteMustRun(t, f, project.ID)
	facts := remoteFacts(t, f, project.ID)
	if facts.TargetHead != base {
		t.Fatalf("first read TargetHead = %q, want baseline %s", facts.TargetHead, base)
	}
	if commits := remoteLoadTargetCommits(t, f, project.ID); len(commits) != 0 {
		t.Errorf("first read target commits = %+v, want none", commits)
	}
	if changes := remoteChanges(t, f, project.ID); len(changes) != 0 {
		t.Errorf("first read emitted changes = %+v, want none", changes)
	}
	remoteAssertBranch(t, facts.Branches, "main", fixtureStart, fixtureStart)
	select {
	case <-wakes:
		t.Error("first read without movement woke subscribers")
	default:
	}
	stored, err := f.M.Get(f.DB, project.ID)
	if err != nil {
		t.Fatalf("Get project: %v", err)
	}
	if stored.Baseline != base {
		t.Errorf("baseline after first read = %q, want %q", stored.Baseline, base)
	}

	c11 := repo.Commit(clone, map[string]string{"c11.txt": "11\n"})
	c12 := repo.Commit(clone, map[string]string{"c12.txt": "12\n"})
	repo.Land(c12)
	now := fixtureStart.Add(2 * time.Minute)
	f.Clock.Advance(2 * time.Minute)
	remoteMustRun(t, f, project.ID)

	facts = remoteFacts(t, f, project.ID)
	if facts.TargetHead != c12 {
		t.Errorf("TargetHead = %q, want %q", facts.TargetHead, c12)
	}
	remoteAssertTargetCommits(t, repo, clone, remoteLoadTargetCommits(t, f, project.ID), []string{c11, c12}, now)
	place := remoteAssertBranch(t, facts.Branches, "main", fixtureStart, now)
	if place.Commit != c12 {
		t.Errorf("remote main = %q, want %q", place.Commit, c12)
	}
	changes := remoteChanges(t, f, project.ID)
	if len(changes) != 1 {
		t.Fatalf("changes = %+v, want 1", changes)
	}
	if changes[0].Kind != ChangeTargetMoved || !changes[0].At.Equal(now) {
		t.Errorf("change = %+v, want target-moved at %v", changes[0], now)
	}
	if data := remoteMovedData(t, changes[0]); data != (TargetMovedData{From: base, To: c12, Forced: false}) {
		t.Errorf("change data = %+v, want from %s to %s forced false", data, base, c12)
	}
	select {
	case <-wakes:
	default:
		t.Error("committed change did not wake subscribers")
	}
}

// TestRemoteNoChangeSkipsFetch checks that a round whose target tip matches
// the snapshot and is present in the clone does not fetch the target branch.
func TestRemoteNoChangeSkipsFetch(t *testing.T) {
	f := newFixture(t)
	const name = "example/no-change"
	project := f.Register(name)
	repo := f.Repo(name)
	clone := repo.Path()
	base := project.Baseline
	c2 := repo.Commit(clone, map[string]string{"nochange2.txt": "2\n"})
	repo.Land(c2)
	remoteMustRun(t, f, project.ID)

	if _, err := repo.Git(clone, "update-ref", "refs/remotes/origin/main", base); err != nil {
		t.Fatalf("move origin/main back to base: %v", err)
	}
	f.Clock.Advance(time.Minute)
	before := dbtest.Dump(t, f.DB)
	wakes := f.M.Subscribe()
	remoteMustRun(t, f, project.ID)

	if got := targetGit(t, repo, clone, "rev-parse", "refs/remotes/origin/main"); got != base {
		t.Errorf("origin/main after unchanged round = %s, want unmoved %s", got, base)
	}
	if after := dbtest.Dump(t, f.DB); after != before {
		t.Errorf("unchanged round changed the database\nbefore:\n%s\nafter:\n%s", before, after)
	}
	select {
	case <-wakes:
		t.Error("unchanged round woke subscribers")
	default:
	}
}

func remoteAssertCatchUp(t *testing.T, f *fixture, id ProjectID, base, tip string, now time.Time) {
	t.Helper()
	remoteMustRun(t, f, id)
	facts := remoteFacts(t, f, id)
	if facts.TargetHead != tip {
		t.Errorf("TargetHead after recovery = %q, want %q", facts.TargetHead, tip)
	}
	changes := remoteChanges(t, f, id)
	if len(changes) != 1 {
		t.Fatalf("changes after recovery = %+v, want 1", changes)
	}
	if !changes[0].At.Equal(now) {
		t.Errorf("change At = %v, want %v", changes[0].At, now)
	}
	if data := remoteMovedData(t, changes[0]); data != (TargetMovedData{From: base, To: tip, Forced: false}) {
		t.Errorf("change data = %+v, want from %s to %s forced false", data, base, tip)
	}
}

// TestRemoteReadFailures checks missing target branch, unreachable remote,
// failed fetch and a tip still missing after fetch; each leaves the snapshot
// unchanged and the next round catches up after recovery.
func TestRemoteReadFailures(t *testing.T) {
	f := newFixture(t)

	t.Run("missing target branch", func(t *testing.T) {
		const name = "example/missing-target"
		project := f.Register(name)
		repo := f.Repo(name)
		remoteMustRun(t, f, project.ID)
		other := repo.Clone(name + "/other")
		tip := repo.Commit(other, map[string]string{"missing2.txt": "2\n"})
		repo.Land(tip)
		if err := f.DB.Exec(`UPDATE projects SET target = ? WHERE id = ?`, "ghost", project.ID).Error; err != nil {
			t.Fatalf("change target: %v", err)
		}
		before := dbtest.Dump(t, f.DB)
		readErr := remoteRequireReadError(t, remoteRun(t, f, project.ID))
		if !strings.Contains(readErr.Reason, "ghost") {
			t.Errorf("read error reason = %q, want branch name ghost", readErr.Reason)
		}
		if after := dbtest.Dump(t, f.DB); after != before {
			t.Errorf("failed read changed the database")
		}
		if err := f.DB.Exec(`UPDATE projects SET target = ? WHERE id = ?`, "main", project.ID).Error; err != nil {
			t.Fatalf("restore target: %v", err)
		}
		f.Clock.Advance(time.Minute)
		now := f.Clock.Now()
		remoteAssertCatchUp(t, f, project.ID, project.Baseline, tip, now)
	})

	t.Run("remote unreadable", func(t *testing.T) {
		const name = "example/remote-broken"
		project := f.Register(name)
		repo := f.Repo(name)
		remoteMustRun(t, f, project.ID)
		other := repo.Clone(name + "/other")
		tip := repo.Commit(other, map[string]string{"broken2.txt": "2\n"})
		repo.Land(tip)
		repo.Break()
		before := dbtest.Dump(t, f.DB)
		readErr := remoteRequireReadError(t, remoteRun(t, f, project.ID))
		if !strings.Contains(readErr.Reason, repo.Path()) {
			t.Errorf("read error reason = %q, want clone path %s", readErr.Reason, repo.Path())
		}
		if after := dbtest.Dump(t, f.DB); after != before {
			t.Errorf("failed read changed the database")
		}
		repo.Break()
		f.Clock.Advance(time.Minute)
		now := f.Clock.Now()
		remoteAssertCatchUp(t, f, project.ID, project.Baseline, tip, now)
	})

	t.Run("fetch failure", func(t *testing.T) {
		const name = "example/fetch-fails"
		project := f.Register(name)
		repo := f.Repo(name)
		remoteMustRun(t, f, project.ID)
		other := repo.Clone(name + "/other")
		tip := repo.Commit(other, map[string]string{"fetch2.txt": "2\n"})
		repo.Land(tip)
		restore := remoteInstallFetchWrapper(t, f, "  echo 'simulated fetch failure' >&2\n  exit 128")
		before := dbtest.Dump(t, f.DB)
		readErr := remoteRequireReadError(t, remoteRun(t, f, project.ID))
		if !strings.Contains(readErr.Reason, "fetching target branch failed") {
			t.Errorf("read error reason = %q, want fetch failure", readErr.Reason)
		}
		if after := dbtest.Dump(t, f.DB); after != before {
			t.Errorf("failed read changed the database")
		}
		restore()
		f.Clock.Advance(time.Minute)
		now := f.Clock.Now()
		remoteAssertCatchUp(t, f, project.ID, project.Baseline, tip, now)
	})

	t.Run("tip missing after fetch", func(t *testing.T) {
		const name = "example/tip-missing-after-fetch"
		project := f.Register(name)
		repo := f.Repo(name)
		remoteMustRun(t, f, project.ID)
		other := repo.Clone(name + "/other")
		tip := repo.Commit(other, map[string]string{"noop2.txt": "2\n"})
		repo.Land(tip)
		restore := remoteInstallFetchWrapper(t, f, "  exit 0")
		before := dbtest.Dump(t, f.DB)
		readErr := remoteRequireReadError(t, remoteRun(t, f, project.ID))
		if !strings.Contains(readErr.Reason, "still has no") || !strings.Contains(readErr.Reason, tip) {
			t.Errorf("read error reason = %q, want missing tip %s after fetch", readErr.Reason, tip)
		}
		if after := dbtest.Dump(t, f.DB); after != before {
			t.Errorf("failed read changed the database")
		}
		restore()
		f.Clock.Advance(time.Minute)
		now := f.Clock.Now()
		remoteAssertCatchUp(t, f, project.ID, project.Baseline, tip, now)
	})
}

// TestRemoteMissedMoves checks that several target moves during downtime
// produce one target-moved change from the pre-downtime tip.
func TestRemoteMissedMoves(t *testing.T) {
	f := newFixture(t)
	const name = "example/missed-moves"
	project := f.Register(name)
	repo := f.Repo(name)
	base := project.Baseline
	remoteMustRun(t, f, project.ID)
	other := repo.Clone(name + "/other")
	c2 := repo.Commit(other, map[string]string{"missed2.txt": "2\n"})
	repo.Land(c2)
	c3 := repo.Commit(other, map[string]string{"missed3.txt": "3\n"})
	repo.Land(c3)
	now := fixtureStart.Add(time.Minute)
	f.Clock.Advance(time.Minute)
	remoteMustRun(t, f, project.ID)

	facts := remoteFacts(t, f, project.ID)
	if facts.TargetHead != c3 {
		t.Errorf("TargetHead = %q, want %q", facts.TargetHead, c3)
	}
	remoteAssertTargetCommits(t, repo, repo.Path(), remoteLoadTargetCommits(t, f, project.ID), []string{c2, c3}, now)
	changes := remoteChanges(t, f, project.ID)
	if len(changes) != 1 {
		t.Fatalf("changes = %+v, want 1", changes)
	}
	if data := remoteMovedData(t, changes[0]); data != (TargetMovedData{From: base, To: c3, Forced: false}) {
		t.Errorf("change data = %+v, want from %s to %s forced false", data, base, c3)
	}
}

// TestRemoteConcurrentTargetChanges checks that changing the target branch,
// its snapshot tip or the baseline during the read aborts the write.
func TestRemoteConcurrentTargetChanges(t *testing.T) {
	f := newFixture(t)
	cases := []struct {
		name string
		run  func(t *testing.T, id ProjectID)
	}{
		{
			name: "target branch",
			run: func(t *testing.T, id ProjectID) {
				if err := f.DB.Exec(`UPDATE projects SET target = ? WHERE id = ?`, "other", id).Error; err != nil {
					t.Fatalf("change target: %v", err)
				}
			},
		},
		{
			name: "target head",
			run: func(t *testing.T, id ProjectID) {
				result := f.DB.Exec(`UPDATE external_positions SET target_head = ? WHERE project_id = ? AND source = ?`,
					"changed-head", id, string(SourceRemote))
				if result.Error != nil || result.RowsAffected != 1 {
					t.Fatalf("change target head: rows=%d err=%v", result.RowsAffected, result.Error)
				}
			},
		},
		{
			name: "baseline",
			run: func(t *testing.T, id ProjectID) {
				if err := f.DB.Exec(`UPDATE projects SET baseline = ? WHERE id = ?`, "changed-baseline", id).Error; err != nil {
					t.Fatalf("change baseline: %v", err)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			name := "example/concurrent-" + strings.ReplaceAll(tc.name, " ", "-")
			project := f.Register(name)
			repo := f.Repo(name)
			remoteMustRun(t, f, project.ID)
			other := repo.Clone(name + "/other")
			tip := repo.Commit(other, map[string]string{"concurrent2.txt": "2\n"})
			repo.Land(tip)

			in, err := f.M.loadRound(t.Context(), project.ID)
			if err != nil {
				t.Fatalf("loadRound: %v", err)
			}
			a, err := f.M.readRemote(t.Context(), in)
			if err != nil {
				t.Fatalf("readRemote: %v", err)
			}
			if a == nil {
				t.Fatal("readRemote returned no apply")
			}

			tc.run(t, project.ID)
			before := dbtest.Dump(t, f.DB)
			wakes := f.M.Subscribe()
			if err := f.M.commitPart(t.Context(), project.ID, a, nil); err == nil {
				t.Fatal("commitPart succeeded after target changed during read")
			}
			if after := dbtest.Dump(t, f.DB); after != before {
				t.Errorf("aborted apply changed the database\nbefore:\n%s\nafter:\n%s", before, after)
			}
			select {
			case <-wakes:
				t.Error("aborted apply woke subscribers")
			default:
			}
		})
	}
}

// TestRemoteWorkBranchPush checks that a push elsewhere to a remote work
// branch enters the snapshot while the clone's remote-tracking ref stays put,
// and that remote branch merging preserves local clone places.
func TestRemoteWorkBranchPush(t *testing.T) {
	f := newFixture(t)
	const name = "example/work-branch"
	project := f.Register(name)
	repo := f.Repo(name)
	clone := repo.Path()
	base := project.Baseline

	targetGit(t, repo, clone, "checkout", "-q", "-b", "feature")
	feature1 := repo.Commit(clone, map[string]string{"feature1.txt": "1\n"})
	repo.Push(clone, "feature")
	targetGit(t, repo, clone, "checkout", "-q", "main")
	if _, err := repo.Git(clone, "fetch", "-q", "--no-write-fetch-head", "origin", "refs/heads/feature"); err != nil {
		t.Fatalf("fetch feature in clone: %v", err)
	}
	if got := targetGit(t, repo, clone, "rev-parse", "refs/remotes/origin/feature"); got != feature1 {
		t.Fatalf("origin/feature setup = %s, want %s", got, feature1)
	}

	t0 := fixtureStart
	snapshotWrite(t, f.M, project.ID, func(w *snapshotWriter) error {
		return w.PutBranches([]Branch{
			{Name: "feature", AppearedAt: t0, Places: []Place{{Clone: clone, Remote: false, Commit: feature1, ChangedAt: t0}}},
			{Name: "local-only", AppearedAt: t0, Places: []Place{{Clone: clone, Remote: false, Commit: base, ChangedAt: t0}}},
			{Name: "remote-only-old", AppearedAt: t0, Places: []Place{{Remote: true, Commit: base, ChangedAt: t0}}},
		})
	})

	elsewhere := repo.Clone(name + "/elsewhere")
	targetGit(t, repo, elsewhere, "checkout", "-q", "-b", "feature", "origin/feature")
	feature2 := repo.Commit(elsewhere, map[string]string{"feature2.txt": "2\n"})
	repo.Push(elsewhere, "feature")
	if got := targetGit(t, repo, clone, "rev-parse", "refs/remotes/origin/feature"); got != feature1 {
		t.Fatalf("origin/feature before rounds = %s, want %s", got, feature1)
	}

	changedAt := fixtureStart.Add(time.Minute)
	for i := 0; i < 3; i++ {
		f.Clock.Advance(time.Minute)
		remoteMustRun(t, f, project.ID)
		if got := targetGit(t, repo, clone, "rev-parse", "refs/remotes/origin/feature"); got != feature1 {
			t.Fatalf("round %d moved origin/feature to %s, want %s", i+1, got, feature1)
		}
	}

	facts := remoteFacts(t, f, project.ID)
	featureRemote := remotePlace(t, facts.Branches, "feature", true, "")
	if featureRemote.Commit != feature2 {
		t.Errorf("snapshot remote feature = %q, want %q", featureRemote.Commit, feature2)
	}
	if !featureRemote.ChangedAt.Equal(changedAt) {
		t.Errorf("snapshot remote feature ChangedAt = %v, want %v", featureRemote.ChangedAt, changedAt)
	}
	localPlace := remotePlaceByClone(t, facts.Branches, "feature", clone)
	if localPlace.Commit != feature1 || !localPlace.ChangedAt.Equal(t0) {
		t.Errorf("local feature place = %+v, want commit %s at %v", localPlace, feature1, t0)
	}
	for _, branch := range facts.Branches {
		if branch.Name == "feature" && !branch.AppearedAt.Equal(t0) {
			t.Errorf("feature AppearedAt = %v, want preserved %v", branch.AppearedAt, t0)
		}
		if branch.Name == "remote-only-old" {
			t.Errorf("remote-only-old was not removed: %+v", branch)
		}
	}
	remotePlace(t, facts.Branches, "local-only", false, clone)
	remoteAssertBranch(t, facts.Branches, "main", changedAt, changedAt)
	if changes := remoteChanges(t, f, project.ID); len(changes) != 0 {
		t.Errorf("changes = %+v, want none", changes)
	}
}

func remotePlaceByClone(t *testing.T, branches []Branch, name, clone string) Place {
	t.Helper()
	for _, branch := range branches {
		if branch.Name != name {
			continue
		}
		for _, place := range branch.Places {
			if !place.Remote && place.Clone == clone {
				return place
			}
		}
	}
	t.Fatalf("branch %q has no local place at %s: %+v", name, clone, branches)
	return Place{}
}

// TestRemoteForcePushAndPushBack checks a mistaken force push away from a
// landed commit and pushing the target back to it.
func TestRemoteForcePushAndPushBack(t *testing.T) {
	f := newFixture(t)
	const name = "example/force-push"
	project := f.Register(name)
	repo := f.Repo(name)
	clone := repo.Path()
	base := project.Baseline
	c2 := repo.Commit(clone, map[string]string{"force2.txt": "2\n"})
	repo.Land(c2)
	remoteMustRun(t, f, project.ID)

	firstNow := fixtureStart
	changes := remoteChanges(t, f, project.ID)
	if len(changes) != 1 {
		t.Fatalf("changes after first read = %+v, want 1", changes)
	}
	if data := remoteMovedData(t, changes[0]); data != (TargetMovedData{From: base, To: c2, Forced: false}) || !changes[0].At.Equal(firstNow) {
		t.Errorf("first change = %+v %+v, want from %s to %s forced false at %v", changes[0], data, base, c2, firstNow)
	}

	repo.ResetTarget(base)
	forcedNow := fixtureStart.Add(time.Minute)
	f.Clock.Advance(time.Minute)
	remoteMustRun(t, f, project.ID)
	facts := remoteFacts(t, f, project.ID)
	if facts.TargetHead != base {
		t.Errorf("TargetHead after force back = %q, want %q", facts.TargetHead, base)
	}
	if commits := remoteLoadTargetCommits(t, f, project.ID); len(commits) != 0 {
		t.Errorf("target commits after force back = %+v, want none", commits)
	}
	changes = remoteChanges(t, f, project.ID)
	if len(changes) != 2 {
		t.Fatalf("changes after force back = %+v, want 2", changes)
	}
	if data := remoteMovedData(t, changes[1]); data != (TargetMovedData{From: c2, To: base, Forced: true}) || !changes[1].At.Equal(forcedNow) {
		t.Errorf("forced change = %+v %+v, want from %s to %s forced true at %v", changes[1], data, c2, base, forcedNow)
	}

	repo.ResetTarget(c2)
	restoredNow := fixtureStart.Add(2 * time.Minute)
	f.Clock.Advance(time.Minute)
	remoteMustRun(t, f, project.ID)
	facts = remoteFacts(t, f, project.ID)
	if facts.TargetHead != c2 {
		t.Errorf("TargetHead after push back = %q, want %q", facts.TargetHead, c2)
	}
	remoteAssertTargetCommits(t, repo, clone, remoteLoadTargetCommits(t, f, project.ID), []string{c2}, restoredNow)
	changes = remoteChanges(t, f, project.ID)
	if len(changes) != 3 {
		t.Fatalf("changes after push back = %+v, want 3", changes)
	}
	if data := remoteMovedData(t, changes[2]); data != (TargetMovedData{From: base, To: c2, Forced: false}) || !changes[2].At.Equal(restoredNow) {
		t.Errorf("restored change = %+v %+v, want from %s to %s forced false at %v", changes[2], data, base, c2, restoredNow)
	}
}

type remoteRewriteSetup struct {
	Project Project
	Repo    *sandbox.Repo
	Clone   string
	Root    string
	Old     string
}

func remotePrepareRewrite(t *testing.T, f *fixture, name string) remoteRewriteSetup {
	t.Helper()
	repo := f.Repo(name)
	clone := repo.Path()
	root := targetGit(t, repo, clone, "rev-parse", "HEAD")
	oldClone := repo.Clone(name + "/old")
	old := repo.Commit(oldClone, map[string]string{"old.txt": "old\n"})
	repo.Land(old)
	project := f.Register(name)
	if project.Baseline != old {
		t.Fatalf("baseline = %q, want old commit %s", project.Baseline, old)
	}
	remoteMustRun(t, f, project.ID)
	if got := remoteFacts(t, f, project.ID).TargetHead; got != old {
		t.Fatalf("first read TargetHead = %q, want %s", got, old)
	}
	return remoteRewriteSetup{Project: project, Repo: repo, Clone: clone, Root: root, Old: old}
}

// TestRemoteRewriteHistory checks target rewrites that start before the
// baseline: old commits cleaned, old commits present within the limit, and old
// commits present beyond the rewrite limit.
func TestRemoteRewriteHistory(t *testing.T) {
	f := newFixture(t)

	t.Run("old commits cleaned", func(t *testing.T) {
		const name = "example/rewrite-cleaned"
		setup := remotePrepareRewrite(t, f, name)
		rewrite := setup.Repo.Clone(name + "/rewrite")
		targetGit(t, setup.Repo, rewrite, "checkout", "-q", "-b", "rewritten", setup.Root)
		setup.Repo.Commit(rewrite, map[string]string{"n1.txt": "1\n"})
		n2 := setup.Repo.Commit(rewrite, map[string]string{"n2.txt": "2\n"})
		setup.Repo.ResetTarget(n2)

		targetGit(t, setup.Repo, setup.Clone, "update-ref", "refs/remotes/origin/main", setup.Root)
		if _, err := setup.Repo.Git(setup.Clone, "reflog", "expire", "--expire=now", "--all"); err != nil {
			t.Fatalf("expire reflog: %v", err)
		}
		if _, err := setup.Repo.Git(setup.Clone, "gc", "--prune=now", "--quiet"); err != nil {
			t.Fatalf("gc cleaned clone: %v", err)
		}
		if _, err := setup.Repo.Git(setup.Clone, "cat-file", "-e", setup.Old+"^{commit}"); err == nil {
			t.Fatalf("old commit %s was not cleaned from the clone", setup.Old)
		}

		f.Clock.Advance(time.Minute)
		now := f.Clock.Now()
		remoteMustRun(t, f, setup.Project.ID)
		facts := remoteFacts(t, f, setup.Project.ID)
		if facts.TargetHead != n2 {
			t.Errorf("TargetHead = %q, want %q", facts.TargetHead, n2)
		}
		stored, err := f.M.Get(f.DB, setup.Project.ID)
		if err != nil {
			t.Fatalf("Get project: %v", err)
		}
		if stored.Baseline != n2 {
			t.Errorf("baseline after rewrite = %q, want new tip %q", stored.Baseline, n2)
		}
		if commits := remoteLoadTargetCommits(t, f, setup.Project.ID); len(commits) != 0 {
			t.Errorf("target commits after rewrite = %+v, want none", commits)
		}
		changes := remoteChanges(t, f, setup.Project.ID)
		if len(changes) != 1 {
			t.Fatalf("changes = %+v, want 1", changes)
		}
		if data := remoteMovedData(t, changes[0]); data != (TargetMovedData{From: setup.Old, To: n2, Forced: true}) || !changes[0].At.Equal(now) {
			t.Errorf("change = %+v %+v, want from %s to %s forced true at %v", changes[0], data, setup.Old, n2, now)
		}
		place := remoteAssertBranch(t, facts.Branches, "main", fixtureStart, now)
		if place.Commit != n2 {
			t.Errorf("remote main = %q, want %q", place.Commit, n2)
		}
	})

	t.Run("old commits present within limit", func(t *testing.T) {
		const name = "example/rewrite-present"
		setup := remotePrepareRewrite(t, f, name)
		rewrite := setup.Repo.Clone(name + "/rewrite")
		targetGit(t, setup.Repo, rewrite, "checkout", "-q", "-b", "rewritten", setup.Root)
		n1 := setup.Repo.Commit(rewrite, map[string]string{"n1.txt": "1\n"})
		n2 := setup.Repo.Commit(rewrite, map[string]string{"n2.txt": "2\n"})
		setup.Repo.ResetTarget(n2)

		f.Clock.Advance(time.Minute)
		now := f.Clock.Now()
		remoteMustRun(t, f, setup.Project.ID)
		facts := remoteFacts(t, f, setup.Project.ID)
		if facts.TargetHead != n2 {
			t.Errorf("TargetHead = %q, want %q", facts.TargetHead, n2)
		}
		stored, err := f.M.Get(f.DB, setup.Project.ID)
		if err != nil {
			t.Fatalf("Get project: %v", err)
		}
		if stored.Baseline != setup.Old {
			t.Errorf("baseline = %q, want unchanged %q", stored.Baseline, setup.Old)
		}
		remoteAssertTargetCommits(t, setup.Repo, rewrite, remoteLoadTargetCommits(t, f, setup.Project.ID), []string{n1, n2}, now)
		changes := remoteChanges(t, f, setup.Project.ID)
		if len(changes) != 1 {
			t.Fatalf("changes = %+v, want 1", changes)
		}
		if data := remoteMovedData(t, changes[0]); data != (TargetMovedData{From: setup.Old, To: n2, Forced: true}) {
			t.Errorf("change data = %+v, want from %s to %s forced true", data, setup.Old, n2)
		}
	})

	t.Run("old commits present above limit", func(t *testing.T) {
		const name = "example/rewrite-over-limit"
		setup := remotePrepareRewrite(t, f, name)
		big := setup.Repo.Clone(name + "/big")
		tip := remoteFastImportChain(t, setup.Repo, big, "rewritten", setup.Root, rewriteLimit+1)
		setup.Repo.ResetTarget(tip)

		f.Clock.Advance(time.Minute)
		now := f.Clock.Now()
		remoteMustRun(t, f, setup.Project.ID)
		facts := remoteFacts(t, f, setup.Project.ID)
		if facts.TargetHead != tip {
			t.Errorf("TargetHead = %q, want %q", facts.TargetHead, tip)
		}
		stored, err := f.M.Get(f.DB, setup.Project.ID)
		if err != nil {
			t.Fatalf("Get project: %v", err)
		}
		if stored.Baseline != tip {
			t.Errorf("baseline = %q, want new tip %q", stored.Baseline, tip)
		}
		if commits := remoteLoadTargetCommits(t, f, setup.Project.ID); len(commits) != 0 {
			t.Errorf("target commits = %+v, want none", commits)
		}
		changes := remoteChanges(t, f, setup.Project.ID)
		if len(changes) != 1 {
			t.Fatalf("changes = %+v, want 1", changes)
		}
		if data := remoteMovedData(t, changes[0]); data != (TargetMovedData{From: setup.Old, To: tip, Forced: true}) || !changes[0].At.Equal(now) {
			t.Errorf("change = %+v %+v, want from %s to %s forced true at %v", changes[0], data, setup.Old, tip, now)
		}
	})
}

// TestRemoteFailEachWrite checks that branches, target tip, target commits and
// target-moved change are written in one transaction.
func TestRemoteFailEachWrite(t *testing.T) {
	fault := dbtest.NewWriteFault()
	f := newFixture(t, snapshotFaultModule(fault))
	const name = "example/fail-each-write"
	project := f.Register(name)
	repo := f.Repo(name)
	base := project.Baseline
	other := repo.Clone(name + "/other")
	tip := repo.Commit(other, map[string]string{"fail2.txt": "2\n"})
	repo.Land(tip)
	targetGit(t, repo, other, "checkout", "-q", "-b", "feature", base)
	feature := repo.Commit(other, map[string]string{"feature.txt": "feature\n"})
	repo.Push(other, "feature")

	dbtest.FailEachWrite(t, f.DB, fault, func() error {
		return remoteRun(t, f, project.ID)
	})

	facts := remoteFacts(t, f, project.ID)
	if facts.TargetHead != tip {
		t.Errorf("TargetHead = %q, want %q", facts.TargetHead, tip)
	}
	remoteAssertTargetCommits(t, repo, other, remoteLoadTargetCommits(t, f, project.ID), []string{tip}, fixtureStart)
	place := remoteAssertBranch(t, facts.Branches, "main", fixtureStart, fixtureStart)
	if place.Commit != tip {
		t.Errorf("remote main = %q, want %q", place.Commit, tip)
	}
	featurePlace := remoteAssertBranch(t, facts.Branches, "feature", fixtureStart, fixtureStart)
	if featurePlace.Commit != feature {
		t.Errorf("remote feature = %q, want %q", featurePlace.Commit, feature)
	}
	changes := remoteChanges(t, f, project.ID)
	if len(changes) != 1 {
		t.Fatalf("changes = %+v, want 1", changes)
	}
	if data := remoteMovedData(t, changes[0]); data != (TargetMovedData{From: base, To: tip, Forced: false}) {
		t.Errorf("change data = %+v, want from %s to %s forced false", data, base, tip)
	}
}

// TestRemoteObservationTimeAfterLsRemote checks that ChangedAt, SeenAt and
// target-moved At use one time read after ls-remote returns, not before it.
func TestRemoteObservationTimeAfterLsRemote(t *testing.T) {
	f := newFixture(t)
	const name = "example/remote-observation-time"
	project := f.Register(name)
	repo := f.Repo(name)
	clone := repo.Path()
	base := project.Baseline
	remoteMustRun(t, f, project.ID)

	other := repo.Clone(name + "/other")
	targetGit(t, repo, other, "checkout", "-q", "-b", "feature", base)
	feature := repo.Commit(other, map[string]string{"feature.txt": "feature\n"})

	gate := remoteInstallGatedGit(t, f, "ls-remote")
	result := remoteRoundAsync(f, project.ID)
	gate.waitStart(t)
	beforePush := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	repo.Push(other, "feature")
	targetGit(t, repo, other, "checkout", "-q", "main")
	tip := repo.Commit(other, map[string]string{"target.txt": "target\n"})
	repo.Land(tip)
	f.Clock.Advance(10 * time.Second)
	wantTime := time.Date(2026, 1, 2, 3, 4, 15, 0, time.UTC)
	if !wantTime.After(beforePush) {
		t.Fatal("test time must be after the instant before the push")
	}
	gate.release()
	if err := remoteWaitResult(t, result); err != nil {
		t.Fatalf("remote part: %v", err)
	}

	facts := remoteFacts(t, f, project.ID)
	place := remoteAssertBranch(t, facts.Branches, "feature", wantTime, wantTime)
	if place.Commit != feature {
		t.Errorf("feature remote commit = %q, want %q", place.Commit, feature)
	}
	remoteAssertTargetCommits(t, repo, clone, remoteLoadTargetCommits(t, f, project.ID), []string{tip}, wantTime)
	changes := remoteChanges(t, f, project.ID)
	if len(changes) != 1 {
		t.Fatalf("changes = %+v, want 1", changes)
	}
	if !changes[0].At.Equal(wantTime) {
		t.Errorf("target-moved At = %v, want %v", changes[0].At, wantTime)
	}
	if data := remoteMovedData(t, changes[0]); data != (TargetMovedData{From: base, To: tip, Forced: false}) {
		t.Errorf("change data = %+v, want from %s to %s forced false", data, base, tip)
	}
}

// TestRemoteLsRemoteTimeout checks that ls-remote stops at 30 seconds on the
// injected clock.
func TestRemoteLsRemoteTimeout(t *testing.T) {
	f := newFixture(t)
	const name = "example/remote-ls-remote-timeout"
	repo := f.Repo(name)
	project := f.Register(name)
	clone := repo.Path()
	before := dbtest.Dump(t, f.DB)

	gate := remoteInstallGatedGit(t, f, "ls-remote")
	result := remoteRoundAsync(f, project.ID)
	gate.waitStart(t)
	f.Clock.Advance(29 * time.Second)
	select {
	case err := <-result:
		t.Fatalf("remote round returned before 30 seconds: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	f.Clock.Advance(time.Second)
	readErr := remoteRequireReadError(t, remoteWaitResult(t, result))
	wantReason := fmt.Sprintf("git ls-remote in clone %s timed out (30 seconds)", clone)
	if readErr.Reason != wantReason {
		t.Errorf("failure reason = %q, want %q", readErr.Reason, wantReason)
	}
	for _, part := range []string{"timed out", "30 seconds", clone} {
		if !strings.Contains(readErr.Reason, part) {
			t.Errorf("failure reason %q does not contain %q", readErr.Reason, part)
		}
	}
	if strings.Contains(readErr.Reason, "context deadline exceeded") {
		t.Errorf("failure reason %q contains the Go deadline text", readErr.Reason)
	}
	if after := dbtest.Dump(t, f.DB); after != before {
		t.Errorf("failed read changed the database")
	}
}

// TestRemoteGitTimeouts checks that the git queries after ls-remote stop at
// the 30-second injected-clock limit.
func TestRemoteGitTimeouts(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, f *fixture, project Project, clone string)
		block string
	}{
		{
			name:  "cat-file",
			setup: func(_ *testing.T, _ *fixture, _ Project, _ string) {},
			block: "cat-file",
		},
		{
			name: "rev-list",
			setup: func(t *testing.T, f *fixture, project Project, clone string) {
				repo := f.Repo(project.Name)
				tip := repo.Commit(clone, map[string]string{"timeout.txt": "timeout\n"})
				repo.Land(tip)
			},
			block: "rev-list",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			const name = "example/remote-git-timeout"
			repo := f.Repo(name)
			project := f.Register(name)
			clone := repo.Path()
			tc.setup(t, f, project, clone)
			before := dbtest.Dump(t, f.DB)
			gate := remoteInstallGatedGit(t, f, tc.block)
			result := remoteRoundAsync(f, project.ID)
			gate.waitStart(t)
			f.Clock.Advance(30 * time.Second)
			readErr := remoteRequireReadError(t, remoteWaitResult(t, result))
			for _, part := range []string{"timed out", "30 seconds", clone} {
				if !strings.Contains(readErr.Reason, part) {
					t.Errorf("failure reason %q does not contain %q", readErr.Reason, part)
				}
			}
			if strings.Contains(readErr.Reason, "context deadline exceeded") {
				t.Errorf("failure reason %q contains the Go deadline text", readErr.Reason)
			}
			if after := dbtest.Dump(t, f.DB); after != before {
				t.Errorf("failed read changed the database")
			}
		})
	}
}

// TestRemoteFetchFailureReasons checks the wording of fetch timeout and
// stopping failures and that no internal code or Go deadline text appears.
func TestRemoteFetchFailureReasons(t *testing.T) {
	t.Run("fetch timeout", func(t *testing.T) {
		f := newFixture(t)
		const name = "example/remote-fetch-timeout"
		repo := f.Repo(name)
		project := f.Register(name)
		tip := repo.Commit(repo.Path(), map[string]string{"fetch-timeout.txt": "timeout\n"})
		repo.Land(tip)
		before := dbtest.Dump(t, f.DB)
		gate := remoteInstallGatedGit(t, f, "fetch")
		result := remoteRoundAsync(f, project.ID)
		gate.waitStart(t)
		f.Clock.Advance(2 * time.Minute)
		readErr := remoteRequireReadError(t, remoteWaitResult(t, result))
		wantReason := "fetching target branch main timed out (2 minutes)"
		if readErr.Reason != wantReason {
			t.Errorf("failure reason = %q, want %q", readErr.Reason, wantReason)
		}
		if strings.Contains(readErr.Reason, "context deadline exceeded") {
			t.Errorf("failure reason %q contains the Go deadline text", readErr.Reason)
		}
		if after := dbtest.Dump(t, f.DB); after != before {
			t.Errorf("failed read changed the database")
		}
	})

	t.Run("stopping", func(t *testing.T) {
		f := newFixture(t)
		const name = "example/remote-fetch-stopping"
		repo := f.Repo(name)
		project := f.Register(name)
		tip := repo.Commit(repo.Path(), map[string]string{"fetch-stopping.txt": "stopping\n"})
		repo.Land(tip)
		before := dbtest.Dump(t, f.DB)
		f.M.stopFetches()
		roundErr := remoteRun(t, f, project.ID)
		readErr := remoteRequireReadError(t, roundErr)
		wantReason := "the service is stopping and cannot fetch the target branch"
		if readErr.Reason != wantReason {
			t.Errorf("failure reason = %q, want %q", readErr.Reason, wantReason)
		}
		if strings.Contains(readErr.Reason, "stopping:") {
			t.Errorf("failure reason %q contains an internal error code", readErr.Reason)
		}
		if after := dbtest.Dump(t, f.DB); after != before {
			t.Errorf("failed read changed the database")
		}
	})

	t.Run("stopping during fetch", func(t *testing.T) {
		f := newFixture(t)
		const name = "example/remote-fetch-stopping-during"
		repo := f.Repo(name)
		project := f.Register(name)
		tip := repo.Commit(repo.Path(), map[string]string{"fetch-stopping-during.txt": "stopping\n"})
		repo.Land(tip)
		before := dbtest.Dump(t, f.DB)
		gate := remoteInstallGatedGit(t, f, "fetch")
		result := remoteRoundAsync(f, project.ID)
		gate.waitStart(t)
		stopDone := make(chan struct{})
		go func() {
			f.M.stopFetches()
			close(stopDone)
		}()
		select {
		case <-stopDone:
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for stopFetches")
		}
		readErr := remoteRequireReadError(t, remoteWaitResult(t, result))
		wantReason := "the service is stopping and cannot fetch the target branch"
		if readErr.Reason != wantReason {
			t.Errorf("failure reason = %q, want %q", readErr.Reason, wantReason)
		}
		if strings.Contains(readErr.Reason, "context canceled") {
			t.Errorf("failure reason %q contains the Go cancellation text", readErr.Reason)
		}
		if strings.Contains(readErr.Reason, "stopping:") {
			t.Errorf("failure reason %q contains an internal error code", readErr.Reason)
		}
		if after := dbtest.Dump(t, f.DB); after != before {
			t.Errorf("failed read changed the database")
		}
	})
}

// TestRemoteTargetCommitsAccumulate checks that target commits from successive
// landings accumulate and a forced move drops only the unreachable commit.
func TestRemoteTargetCommitsAccumulate(t *testing.T) {
	f := newFixture(t)
	const name = "example/remote-target-accumulate"
	project := f.Register(name)
	repo := f.Repo(name)
	clone := repo.Path()

	c2 := repo.Commit(clone, map[string]string{"accum2.txt": "2\n"})
	repo.Land(c2)
	firstTime := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	remoteMustRun(t, f, project.ID)
	remoteAssertTargetCommits(t, repo, clone, remoteLoadTargetCommits(t, f, project.ID), []string{c2}, firstTime)

	f.Clock.Advance(time.Minute)
	secondTime := time.Date(2026, 1, 2, 3, 5, 5, 0, time.UTC)
	c3 := repo.Commit(clone, map[string]string{"accum3.txt": "3\n"})
	repo.Land(c3)
	remoteMustRun(t, f, project.ID)
	got := remoteLoadTargetCommits(t, f, project.ID)
	if len(got) != 2 {
		t.Fatalf("target commits = %+v, want c2 and c3", got)
	}
	remoteAssertTargetCommits(t, repo, clone, got[:1], []string{c2}, firstTime)
	remoteAssertTargetCommits(t, repo, clone, got[1:], []string{c3}, secondTime)

	f.Clock.Advance(time.Minute)
	thirdTime := time.Date(2026, 1, 2, 3, 6, 5, 0, time.UTC)
	repo.ResetTarget(c2)
	remoteMustRun(t, f, project.ID)
	facts := remoteFacts(t, f, project.ID)
	if facts.TargetHead != c2 {
		t.Errorf("TargetHead after forced move = %q, want %q", facts.TargetHead, c2)
	}
	got = remoteLoadTargetCommits(t, f, project.ID)
	remoteAssertTargetCommits(t, repo, clone, got, []string{c2}, firstTime)
	changes := remoteChanges(t, f, project.ID)
	if len(changes) != 3 {
		t.Fatalf("changes = %+v, want 3", changes)
	}
	if data := remoteMovedData(t, changes[2]); data != (TargetMovedData{From: c3, To: c2, Forced: true}) || !changes[2].At.Equal(thirdTime) {
		t.Errorf("forced change = %+v %+v, want from %s to %s forced true at %v", changes[2], data, c3, c2, thirdTime)
	}
}

// TestRemoteAndClonePartsShareProject checks remote and clone parts keep each
// other's places and both apply against the latest committed snapshot.
func TestRemoteAndClonePartsShareProject(t *testing.T) {
	t.Run("remote then clone keeps remote places", func(t *testing.T) {
		f := newFixture(t)
		const name = "example/parts-remote-then-clone"
		repo := f.Repo(name)
		project := f.Register(name)
		registered := repo.Path()
		base := project.Baseline
		targetGit(t, repo, registered, "checkout", "-q", "-b", "both", base)
		bothCommit := repo.Commit(registered, map[string]string{"both.txt": "both\n"})
		repo.Push(registered, "both")
		targetGit(t, repo, registered, "checkout", "-q", "main")
		other := repo.Clone(name + "/other")
		targetGit(t, repo, other, "checkout", "-q", "-b", "remote-only", base)
		remoteCommit := repo.Commit(other, map[string]string{"remote-only.txt": "remote\n"})
		repo.Push(other, "remote-only")

		firstTime := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		remoteMustRun(t, f, project.ID)
		remoteAssertBranch(t, remoteFacts(t, f, project.ID).Branches, "both", firstTime, firstTime)
		remoteAssertBranch(t, remoteFacts(t, f, project.ID).Branches, "remote-only", firstTime, firstTime)

		f.Clock.Advance(time.Minute)
		secondTime := time.Date(2026, 1, 2, 3, 5, 5, 0, time.UTC)
		if err := cloneRound(t, f, project.ID); err != nil {
			t.Fatalf("clone round: %v", err)
		}
		facts := remoteFacts(t, f, project.ID)
		bothRemote := remoteAssertBranch(t, facts.Branches, "both", firstTime, firstTime)
		if bothRemote.Commit != bothCommit {
			t.Errorf("both remote commit = %q, want %q", bothRemote.Commit, bothCommit)
		}
		local := remotePlaceByClone(t, facts.Branches, "both", registered)
		if local.Commit != bothCommit || !local.ChangedAt.Equal(secondTime) {
			t.Errorf("both local place = %+v, want commit %s at %v", local, bothCommit, secondTime)
		}
		remoteOnly := remoteAssertBranch(t, facts.Branches, "remote-only", firstTime, firstTime)
		if remoteOnly.Commit != remoteCommit {
			t.Errorf("remote-only remote commit = %q, want %q", remoteOnly.Commit, remoteCommit)
		}
		mainRemote := remoteAssertBranch(t, facts.Branches, "main", firstTime, firstTime)
		if mainRemote.Commit != base {
			t.Errorf("main remote commit = %q, want %q", mainRemote.Commit, base)
		}
	})

	for _, tc := range []struct {
		name        string
		remoteFirst bool
	}{
		{name: "remote-first", remoteFirst: true},
		{name: "clone-first", remoteFirst: false},
	} {
		t.Run("same load round/"+tc.name, func(t *testing.T) {
			f := newFixture(t)
			name := "example/parts-order-" + tc.name
			repo := f.Repo(name)
			project := f.Register(name)
			registered := repo.Path()
			base := project.Baseline
			targetGit(t, repo, registered, "checkout", "-q", "-b", "local-only", base)
			localCommit := repo.Commit(registered, map[string]string{"local-only.txt": "local\n"})
			targetGit(t, repo, registered, "checkout", "-q", "main")
			other := repo.Clone(name + "/other")
			targetGit(t, repo, other, "checkout", "-q", "-b", "remote-only", base)
			remoteCommit := repo.Commit(other, map[string]string{"remote-only.txt": "remote\n"})
			repo.Push(other, "remote-only")

			ctx := t.Context()
			in, err := f.M.loadRound(ctx, project.ID)
			if err != nil {
				t.Fatalf("loadRound: %v", err)
			}
			aRemote, err := f.M.readRemote(ctx, in)
			if err != nil {
				t.Fatalf("readRemote: %v", err)
			}
			aClone, err := f.M.readClonePart(ctx, in)
			if err != nil {
				t.Fatalf("readClonePart: %v", err)
			}
			applyOrder := []apply{aRemote, aClone}
			if !tc.remoteFirst {
				applyOrder = []apply{aClone, aRemote}
			}
			for i, a := range applyOrder {
				if err := f.M.commitPart(ctx, project.ID, a, nil); err != nil {
					t.Fatalf("commitPart %d: %v", i, err)
				}
			}
			facts := remoteFacts(t, f, project.ID)
			remote := remotePlace(t, facts.Branches, "remote-only", true, "")
			if remote.Commit != remoteCommit {
				t.Errorf("remote-only remote commit = %q, want %q", remote.Commit, remoteCommit)
			}
			local := remotePlaceByClone(t, facts.Branches, "local-only", registered)
			if local.Commit != localCommit {
				t.Errorf("local-only local commit = %q, want %q", local.Commit, localCommit)
			}
			remoteMain := remotePlace(t, facts.Branches, "main", true, "")
			if remoteMain.Commit != base {
				t.Errorf("main remote commit = %q, want %q", remoteMain.Commit, base)
			}
			localMain := remotePlaceByClone(t, facts.Branches, "main", registered)
			if localMain.Commit != base {
				t.Errorf("main local commit = %q, want %q", localMain.Commit, base)
			}
		})
	}
}

// TestRemoteRefetchWhenCloneLacksSnapshotHead checks that a tip recorded in the
// snapshot is fetched when the registered clone is replaced by an older one.
func TestRemoteRefetchWhenCloneLacksSnapshotHead(t *testing.T) {
	f := newFixture(t)
	const name = "example/remote-old-clone"
	repo := f.Repo(name)
	project := f.Register(name)
	clone := repo.Path()
	old := repo.Clone(name + "/old")
	h := repo.Commit(clone, map[string]string{"h.txt": "h\n"})
	repo.Land(h)
	remoteMustRun(t, f, project.ID)
	beforeFacts := remoteFacts(t, f, project.ID)
	beforeProject, err := f.M.Get(f.DB, project.ID)
	if err != nil {
		t.Fatalf("Get project: %v", err)
	}
	beforeCommits := remoteLoadTargetCommits(t, f, project.ID)
	beforeChanges := len(remoteChanges(t, f, project.ID))

	updated, err := f.M.Register(t.Context(), old, "")
	if err != nil {
		t.Fatalf("Register old clone: %v", err)
	}
	if updated.ID != project.ID {
		t.Fatalf("re-registered project ID = %d, want %d", updated.ID, project.ID)
	}
	if _, gitErr := repo.Git(old, "cat-file", "-e", h+"^{commit}"); gitErr == nil {
		t.Fatal("precondition: old clone already has H")
	}

	f.Clock.Advance(time.Minute)
	remoteMustRun(t, f, project.ID)
	if _, gitErr := repo.Git(old, "cat-file", "-e", h+"^{commit}"); gitErr != nil {
		t.Fatalf("H was not fetched into the registered old clone: %v", gitErr)
	}
	afterFacts := remoteFacts(t, f, project.ID)
	if afterFacts.TargetHead != beforeFacts.TargetHead || afterFacts.TargetHead != h {
		t.Errorf("TargetHead = %q, want unchanged %q", afterFacts.TargetHead, beforeFacts.TargetHead)
	}
	afterProject, err := f.M.Get(f.DB, project.ID)
	if err != nil {
		t.Fatalf("Get project after: %v", err)
	}
	if afterProject.Baseline != beforeProject.Baseline || afterProject.Baseline != project.Baseline {
		t.Errorf("baseline = %q, want unchanged %q", afterProject.Baseline, project.Baseline)
	}
	afterCommits := remoteLoadTargetCommits(t, f, project.ID)
	if !reflect.DeepEqual(afterCommits, beforeCommits) {
		t.Errorf("target commits changed: before %+v, after %+v", beforeCommits, afterCommits)
	}
	if afterChanges := len(remoteChanges(t, f, project.ID)); afterChanges != beforeChanges {
		t.Errorf("changes count = %d, want unchanged %d", afterChanges, beforeChanges)
	}
}

// TestRemoteMissingOldTipKeepsSeenAt checks that a recorded commit still on the
// target keeps its SeenAt after a forced move whose old tip is missing.
func TestRemoteMissingOldTipKeepsSeenAt(t *testing.T) {
	f := newFixture(t)
	const name = "example/remote-missing-old-tip"
	repo := f.Repo(name)
	clone := repo.Path()
	project := f.Register(name)

	c1 := repo.Commit(clone, map[string]string{"missing1.txt": "1\n"})
	repo.Land(c1)
	firstTime := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	remoteMustRun(t, f, project.ID)
	remoteAssertTargetCommits(t, repo, clone, remoteLoadTargetCommits(t, f, project.ID), []string{c1}, firstTime)

	fresh := repo.Clone(name + "/fresh")
	c2 := repo.Commit(clone, map[string]string{"missing2.txt": "2\n"})
	repo.Land(c2)
	f.Clock.Advance(time.Minute)
	secondTime := time.Date(2026, 1, 2, 3, 5, 5, 0, time.UTC)
	remoteMustRun(t, f, project.ID)
	got := remoteLoadTargetCommits(t, f, project.ID)
	remoteAssertTargetCommits(t, repo, clone, got[:1], []string{c1}, firstTime)
	remoteAssertTargetCommits(t, repo, clone, got[1:], []string{c2}, secondTime)

	targetGit(t, repo, clone, "checkout", "-q", "-b", "alt", c1)
	c3 := repo.Commit(clone, map[string]string{"missing3.txt": "3\n"})
	repo.ResetTarget(c3)
	updated, err := f.M.Register(t.Context(), fresh, "")
	if err != nil {
		t.Fatalf("Register fresh clone: %v", err)
	}
	if updated.ID != project.ID {
		t.Fatalf("re-registered project ID = %d, want %d", updated.ID, project.ID)
	}
	if _, err := repo.Git(fresh, "cat-file", "-e", c2+"^{commit}"); err == nil {
		t.Fatal("precondition: fresh clone has c2")
	}

	f.Clock.Advance(time.Minute)
	thirdTime := time.Date(2026, 1, 2, 3, 6, 5, 0, time.UTC)
	remoteMustRun(t, f, project.ID)
	got = remoteLoadTargetCommits(t, f, project.ID)
	if len(got) != 2 {
		t.Fatalf("target commits = %+v, want c1 and c3 once each", got)
	}
	if got[0].Commit != c1 || !got[0].SeenAt.Equal(firstTime) {
		t.Errorf("first target commit = %+v, want %s at %v", got[0], c1, firstTime)
	}
	if got[1].Commit != c3 || !got[1].SeenAt.Equal(thirdTime) {
		t.Errorf("second target commit = %+v, want %s at %v", got[1], c3, thirdTime)
	}
}
