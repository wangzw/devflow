package external

import (
	"bufio"
	"context"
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
)

func clonePart(f *fixture) part {
	for _, p := range f.M.parts {
		if p.source == SourceClone && p.name == "clone" {
			return p
		}
	}
	f.M.registerClonePart()
	for _, p := range f.M.parts {
		if p.source == SourceClone && p.name == "clone" {
			return p
		}
	}
	f.t.Fatalf("registerClonePart did not register the clone part: %+v", f.M.parts)
	return part{}
}

func cloneRound(t testing.TB, f *fixture, id ProjectID) error {
	t.Helper()
	return runPart(t, f.M, id, clonePart(f))
}

func cloneGit(t testing.TB, repo *sandbox.Repo, dir string, args ...string) string {
	t.Helper()
	out, err := repo.Git(dir, args...)
	if err != nil {
		t.Fatalf("git %s in %s: %v", strings.Join(args, " "), dir, err)
	}
	return strings.TrimSpace(out)
}

func cloneFacts(t testing.TB, f *fixture, id ProjectID) Facts {
	t.Helper()
	facts, err := f.M.Facts(f.DB, id)
	if err != nil {
		t.Fatalf("Facts: %v", err)
	}
	return facts
}

func cloneBranch(t testing.TB, facts Facts, name string) Branch {
	t.Helper()
	for _, branch := range facts.Branches {
		if branch.Name == name {
			return branch
		}
	}
	t.Fatalf("branch %q missing from facts: %+v", name, facts.Branches)
	return Branch{}
}

func cloneNoBranch(t testing.TB, facts Facts, name string) {
	t.Helper()
	for _, branch := range facts.Branches {
		if branch.Name == name {
			t.Fatalf("branch %q unexpectedly present: %+v", name, branch)
		}
	}
}

func clonePlaceCommits(branch Branch) map[string]string {
	out := make(map[string]string, len(branch.Places))
	for _, place := range branch.Places {
		key := place.Clone
		if place.Remote {
			key = "remote"
		}
		out[key] = place.Commit
	}
	return out
}

func cloneRequireBranchPlaces(t testing.TB, facts Facts, name string, want map[string]string) Branch {
	t.Helper()
	branch := cloneBranch(t, facts, name)
	if got := clonePlaceCommits(branch); !reflect.DeepEqual(got, want) {
		t.Errorf("branch %q places = %v, want %v", name, got, want)
	}
	for _, place := range branch.Places {
		if place.Remote {
			t.Errorf("branch %q has remote place %+v, want clone places only", name, place)
		}
		if place.ChangedAt.IsZero() {
			t.Errorf("branch %q place %s has zero ChangedAt", name, place.Clone)
		}
	}
	return branch
}

func cloneRequireWorktrees(t testing.TB, facts Facts, want map[string]Worktree) {
	t.Helper()
	got := make(map[string]Worktree, len(facts.Worktrees))
	for _, wt := range facts.Worktrees {
		if _, ok := got[wt.Path]; ok {
			t.Errorf("worktree %s appears more than once", wt.Path)
		}
		got[wt.Path] = wt
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("worktrees = %+v, want %+v", got, want)
	}
}

func cloneRequireReadError(t *testing.T, err error) *readError {
	t.Helper()
	if err == nil {
		t.Fatal("expected a read failure, got nil")
	}
	var readErr *readError
	if !errors.As(err, &readErr) {
		t.Fatalf("error = %T %v, want *readError", err, err)
	}
	return readErr
}

func cloneClones(t testing.TB, f *fixture, id ProjectID) (string, []cloneRow) {
	t.Helper()
	registered, all, err := f.M.clonesOf(f.DB, id)
	if err != nil {
		t.Fatalf("clonesOf: %v", err)
	}
	return registered, all
}

func cloneHasCloneRow(rows []cloneRow, path string) bool {
	for _, row := range rows {
		if row.Path == path {
			return true
		}
	}
	return false
}

// TestCloneBranchesAcrossClones checks same-name and distinct local branches
// across several clones, unpushed branches, and branch timestamps across reads.
func TestCloneBranchesAcrossClones(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/clone-branches"
	repo := f.Repo(projectName)
	project := f.Register(projectName)
	registered := repo.Path()
	session := repo.Clone("clone-branches/session")
	if err := f.M.AddClone(f.DB, project.ID, session); err != nil {
		t.Fatalf("AddClone session: %v", err)
	}
	initial := cloneGit(t, repo, registered, "rev-parse", "main")

	cloneGit(t, repo, registered, "checkout", "-q", "-b", "shared")
	sharedRegistered := repo.Commit(registered, map[string]string{"shared-registered.txt": "registered\n"})
	cloneGit(t, repo, registered, "checkout", "-q", "main")
	cloneGit(t, repo, session, "checkout", "-q", "-b", "shared")
	sharedSession := repo.Commit(session, map[string]string{"shared-session.txt": "session\n"})
	cloneGit(t, repo, session, "checkout", "-q", "main")

	cloneGit(t, repo, registered, "checkout", "-q", "-b", "registered-only")
	registeredOnly := repo.Commit(registered, map[string]string{"registered-only.txt": "registered\n"})
	cloneGit(t, repo, registered, "checkout", "-q", "main")
	cloneGit(t, repo, session, "checkout", "-q", "-b", "session-only")
	sessionOnly := repo.Commit(session, map[string]string{"session-only.txt": "session\n"})
	cloneGit(t, repo, session, "checkout", "-q", "main")

	t1 := f.Clock.Now().UTC()
	if err := cloneRound(t, f, project.ID); err != nil {
		t.Fatalf("first clone round: %v", err)
	}
	facts := cloneFacts(t, f, project.ID)
	if len(facts.Branches) != 4 {
		t.Errorf("branches = %+v, want main, shared, registered-only and session-only", facts.Branches)
	}
	for name, want := range map[string]map[string]string{
		"main":            {registered: initial, session: initial},
		"shared":          {registered: sharedRegistered, session: sharedSession},
		"registered-only": {registered: registeredOnly},
		"session-only":    {session: sessionOnly},
	} {
		branch := cloneRequireBranchPlaces(t, facts, name, want)
		if !branch.AppearedAt.Equal(t1) {
			t.Errorf("branch %q AppearedAt = %v, want %v", name, branch.AppearedAt, t1)
		}
		for _, place := range branch.Places {
			if !place.ChangedAt.Equal(t1) {
				t.Errorf("branch %q place %s ChangedAt = %v, want %v", name, place.Clone, place.ChangedAt, t1)
			}
		}
	}

	t2 := t1.Add(10 * time.Second)
	f.Clock.Advance(10 * time.Second)
	cloneGit(t, repo, session, "checkout", "-q", "shared")
	sharedSession2 := repo.Commit(session, map[string]string{"shared-session-2.txt": "session2\n"})
	cloneGit(t, repo, session, "checkout", "-q", "main")
	cloneGit(t, repo, registered, "checkout", "-q", "-b", "later")
	later := repo.Commit(registered, map[string]string{"later.txt": "later\n"})
	cloneGit(t, repo, registered, "checkout", "-q", "main")
	cloneGit(t, repo, registered, "branch", "-D", "registered-only")

	if err := cloneRound(t, f, project.ID); err != nil {
		t.Fatalf("second clone round: %v", err)
	}
	facts = cloneFacts(t, f, project.ID)
	shared := cloneRequireBranchPlaces(t, facts, "shared", map[string]string{
		registered: sharedRegistered,
		session:    sharedSession2,
	})
	if !shared.AppearedAt.Equal(t1) {
		t.Errorf("shared AppearedAt = %v, want preserved %v", shared.AppearedAt, t1)
	}
	sharedPlaces := map[string]Place{}
	for _, place := range shared.Places {
		sharedPlaces[place.Clone] = place
	}
	if !sharedPlaces[registered].ChangedAt.Equal(t1) || !sharedPlaces[session].ChangedAt.Equal(t2) {
		t.Errorf("shared ChangedAt = registered %v, session %v; want %v, %v",
			sharedPlaces[registered].ChangedAt, sharedPlaces[session].ChangedAt, t1, t2)
	}
	laterBranch := cloneRequireBranchPlaces(t, facts, "later", map[string]string{registered: later})
	if !laterBranch.AppearedAt.Equal(t2) {
		t.Errorf("later AppearedAt = %v, want %v", laterBranch.AppearedAt, t2)
	}
	cloneNoBranch(t, facts, "registered-only")

	t3 := t2.Add(5 * time.Second)
	f.Clock.Advance(5 * time.Second)
	cloneGit(t, repo, registered, "branch", "registered-only", registeredOnly)
	if err := cloneRound(t, f, project.ID); err != nil {
		t.Fatalf("third clone round: %v", err)
	}
	facts = cloneFacts(t, f, project.ID)
	reappeared := cloneRequireBranchPlaces(t, facts, "registered-only", map[string]string{registered: registeredOnly})
	if !reappeared.AppearedAt.Equal(t3) {
		t.Errorf("reappeared AppearedAt = %v, want %v", reappeared.AppearedAt, t3)
	}
	if !reappeared.Places[0].ChangedAt.Equal(t3) {
		t.Errorf("reappeared ChangedAt = %v, want %v", reappeared.Places[0].ChangedAt, t3)
	}
}

// TestCloneUnpushedBranchOnlyInSessionClone checks REQ-operations-011: a branch
// that exists only, and unpushed, in a clone added by a session is in the snapshot.
func TestCloneUnpushedBranchOnlyInSessionClone(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/clone-req011"
	repo := f.Repo(projectName)
	project := f.Register(projectName)
	session := repo.Clone("clone-req011/session")
	if err := f.M.AddClone(f.DB, project.ID, session); err != nil {
		t.Fatalf("AddClone session: %v", err)
	}
	cloneGit(t, repo, session, "checkout", "-q", "-b", "work/item")
	commit := repo.Commit(session, map[string]string{"work.txt": "work\n"})
	cloneGit(t, repo, session, "checkout", "-q", "main")

	t1 := f.Clock.Now().UTC()
	if err := cloneRound(t, f, project.ID); err != nil {
		t.Fatalf("clone round: %v", err)
	}
	facts := cloneFacts(t, f, project.ID)
	branch := cloneRequireBranchPlaces(t, facts, "work/item", map[string]string{session: commit})
	if !branch.AppearedAt.Equal(t1) {
		t.Errorf("work/item AppearedAt = %v, want %v", branch.AppearedAt, t1)
	}
}

// TestCloneWorktrees checks worktrees appearing, being removed, losing their
// directory, having no checked-out branch, and being in the middle of a rebase.
func TestCloneWorktrees(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/clone-worktrees"
	repo := f.Repo(projectName)
	project := f.Register(projectName)
	clone := repo.Path()
	initial := cloneGit(t, repo, clone, "rev-parse", "main")

	t1 := f.Clock.Now().UTC()
	feature := repo.Worktree(clone, "feature/wt")
	detached := filepath.Join(t.TempDir(), "detached-wt")
	cloneGit(t, repo, clone, "worktree", "add", "--detach", "-q", detached, initial)
	rebasing := repo.Worktree(clone, "feature/rebase")
	repo.Commit(rebasing, map[string]string{"README.md": "feature\n"})
	mainCommit := repo.Commit(clone, map[string]string{"README.md": "main\n"})
	if _, err := repo.Git(rebasing, "rebase", "main"); err == nil {
		t.Fatal("precondition: rebase did not stop on a conflict")
	}

	if err := cloneRound(t, f, project.ID); err != nil {
		t.Fatalf("first clone round: %v", err)
	}
	facts := cloneFacts(t, f, project.ID)
	cloneRequireWorktrees(t, facts, map[string]Worktree{
		feature:  {Path: feature, Clone: clone, Branch: "feature/wt", Commit: initial, AppearedAt: t1},
		detached: {Path: detached, Clone: clone, Branch: "", Commit: initial, AppearedAt: t1},
		rebasing: {Path: rebasing, Clone: clone, Branch: "feature/rebase", Commit: mainCommit, AppearedAt: t1},
	})

	t2 := t1.Add(time.Minute)
	f.Clock.Advance(time.Minute)
	cloneGit(t, repo, clone, "worktree", "remove", feature)
	added := repo.Worktree(clone, "feature/added")
	var renameErr error
	repo.Edit(clone, func() {
		renameErr = os.Rename(detached, detached+".gone")
	})
	if renameErr != nil {
		t.Fatalf("move detached worktree away: %v", renameErr)
	}
	if err := cloneRound(t, f, project.ID); err != nil {
		t.Fatalf("second clone round: %v", err)
	}
	facts = cloneFacts(t, f, project.ID)
	cloneRequireWorktrees(t, facts, map[string]Worktree{
		added:    {Path: added, Clone: clone, Branch: "feature/added", Commit: initial, AppearedAt: t2},
		rebasing: {Path: rebasing, Clone: clone, Branch: "feature/rebase", Commit: mainCommit, AppearedAt: t1},
	})
	cloneBranch(t, facts, "feature/wt")

	t3 := t2.Add(time.Minute)
	f.Clock.Advance(time.Minute)
	renameErr = nil
	repo.Edit(clone, func() {
		renameErr = os.Rename(detached+".gone", detached)
	})
	if renameErr != nil {
		t.Fatalf("restore detached worktree: %v", renameErr)
	}
	if err := cloneRound(t, f, project.ID); err != nil {
		t.Fatalf("third clone round: %v", err)
	}
	facts = cloneFacts(t, f, project.ID)
	cloneRequireWorktrees(t, facts, map[string]Worktree{
		added:    {Path: added, Clone: clone, Branch: "feature/added", Commit: initial, AppearedAt: t2},
		detached: {Path: detached, Clone: clone, Branch: "", Commit: initial, AppearedAt: t3},
		rebasing: {Path: rebasing, Clone: clone, Branch: "feature/rebase", Commit: mainCommit, AppearedAt: t1},
	})
}

// TestCloneBareRepository checks a bare clone contributes its local branches,
// skips its main worktree and lists its linked, locked worktree.
func TestCloneBareRepository(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/clone-bare"
	repo := f.Repo(projectName)
	project := f.Register(projectName)
	registered := repo.Path()
	initial := cloneGit(t, repo, registered, "rev-parse", "main")

	bare := filepath.Join(t.TempDir(), "clone.git")
	cloneGit(t, repo, registered, "clone", "--bare", "-q", "https://github.com/"+projectName+".git", bare)
	cloneGit(t, repo, bare, "branch", "bare-only", initial)
	linked := filepath.Join(t.TempDir(), "bare-linked")
	cloneGit(t, repo, bare, "worktree", "add", "-q", "-b", "bare-linked", linked, initial)
	cloneGit(t, repo, bare, "worktree", "lock", linked)
	if err := f.M.AddClone(f.DB, project.ID, bare); err != nil {
		t.Fatalf("AddClone bare: %v", err)
	}

	t1 := f.Clock.Now().UTC()
	if err := cloneRound(t, f, project.ID); err != nil {
		t.Fatalf("clone round: %v", err)
	}
	facts := cloneFacts(t, f, project.ID)
	mainBranch := cloneRequireBranchPlaces(t, facts, "main", map[string]string{
		registered: initial,
		bare:       initial,
	})
	if !mainBranch.AppearedAt.Equal(t1) {
		t.Errorf("main AppearedAt = %v, want %v", mainBranch.AppearedAt, t1)
	}
	cloneRequireBranchPlaces(t, facts, "bare-only", map[string]string{bare: initial})
	cloneRequireWorktrees(t, facts, map[string]Worktree{
		linked: {Path: linked, Clone: bare, Branch: "bare-linked", Commit: initial, AppearedAt: t1},
	})
}

// TestCloneSessionCloneMissingRestoreAndNewPath checks a session clone that
// disappears is dropped automatically, returns after the session adds it again,
// and is replaced by a new path.
func TestCloneSessionCloneMissingRestoreAndNewPath(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/clone-session-missing"
	repo := f.Repo(projectName)
	project := f.Register(projectName)
	registered := repo.Path()
	initial := cloneGit(t, repo, registered, "rev-parse", "main")
	session := repo.Clone("clone-session-missing/session")
	if err := f.M.AddClone(f.DB, project.ID, session); err != nil {
		t.Fatalf("AddClone session: %v", err)
	}
	cloneGit(t, repo, session, "checkout", "-q", "-b", "session-work")
	sessionCommit := repo.Commit(session, map[string]string{"session.txt": "session\n"})
	cloneGit(t, repo, session, "checkout", "-q", "main")
	sessionWT := repo.Worktree(session, "session-wt")

	t1 := f.Clock.Now().UTC()
	if err := cloneRound(t, f, project.ID); err != nil {
		t.Fatalf("first clone round: %v", err)
	}
	facts := cloneFacts(t, f, project.ID)
	cloneRequireBranchPlaces(t, facts, "session-work", map[string]string{session: sessionCommit})
	cloneRequireWorktrees(t, facts, map[string]Worktree{
		sessionWT: {Path: sessionWT, Clone: session, Branch: "session-wt", Commit: initial, AppearedAt: t1},
	})

	if err := os.Rename(session, session+".gone"); err != nil {
		t.Fatalf("move session clone away: %v", err)
	}
	t2 := t1.Add(time.Minute)
	f.Clock.Advance(time.Minute)
	if err := cloneRound(t, f, project.ID); err != nil {
		t.Fatalf("round with missing session clone: %v", err)
	}
	facts = cloneFacts(t, f, project.ID)
	cloneNoBranch(t, facts, "session-work")
	cloneRequireBranchPlaces(t, facts, "main", map[string]string{registered: initial})
	if len(facts.Worktrees) != 0 {
		t.Errorf("worktrees = %+v, want none after session clone disappeared", facts.Worktrees)
	}
	if _, all := cloneClones(t, f, project.ID); cloneHasCloneRow(all, session) {
		t.Errorf("session clone row still present: %+v", all)
	}

	if err := os.Rename(session+".gone", session); err != nil {
		t.Fatalf("restore session clone: %v", err)
	}
	t3 := t2.Add(time.Minute)
	f.Clock.Advance(time.Minute)
	if err := cloneRound(t, f, project.ID); err != nil {
		t.Fatalf("round after restoring without AddClone: %v", err)
	}
	facts = cloneFacts(t, f, project.ID)
	cloneNoBranch(t, facts, "session-work")
	if _, all := cloneClones(t, f, project.ID); cloneHasCloneRow(all, session) {
		t.Errorf("session clone row reappeared without AddClone: %+v", all)
	}

	if err := f.M.AddClone(f.DB, project.ID, session); err != nil {
		t.Fatalf("re-add session clone: %v", err)
	}
	t4 := t3.Add(time.Minute)
	f.Clock.Advance(time.Minute)
	if err := cloneRound(t, f, project.ID); err != nil {
		t.Fatalf("round after re-adding session clone: %v", err)
	}
	facts = cloneFacts(t, f, project.ID)
	restored := cloneRequireBranchPlaces(t, facts, "session-work", map[string]string{session: sessionCommit})
	if !restored.AppearedAt.Equal(t4) {
		t.Errorf("restored session-work AppearedAt = %v, want %v", restored.AppearedAt, t4)
	}
	cloneRequireWorktrees(t, facts, map[string]Worktree{
		sessionWT: {Path: sessionWT, Clone: session, Branch: "session-wt", Commit: initial, AppearedAt: t4},
	})

	replacement := repo.Clone("clone-session-missing/replacement")
	if err := f.M.AddClone(f.DB, project.ID, replacement); err != nil {
		t.Fatalf("AddClone replacement: %v", err)
	}
	cloneGit(t, repo, replacement, "checkout", "-q", "-b", "replacement-work")
	replacementCommit := repo.Commit(replacement, map[string]string{"replacement.txt": "replacement\n"})
	cloneGit(t, repo, replacement, "checkout", "-q", "main")
	if err := os.Rename(session, session+".gone"); err != nil {
		t.Fatalf("move session clone away again: %v", err)
	}
	t5 := t4.Add(time.Minute)
	f.Clock.Advance(time.Minute)
	if err := cloneRound(t, f, project.ID); err != nil {
		t.Fatalf("round with replaced session clone: %v", err)
	}
	facts = cloneFacts(t, f, project.ID)
	cloneNoBranch(t, facts, "session-work")
	next := cloneRequireBranchPlaces(t, facts, "replacement-work", map[string]string{replacement: replacementCommit})
	if !next.AppearedAt.Equal(t5) {
		t.Errorf("replacement-work AppearedAt = %v, want %v", next.AppearedAt, t5)
	}
	cloneRequireBranchPlaces(t, facts, "main", map[string]string{registered: initial, replacement: initial})
	if _, all := cloneClones(t, f, project.ID); cloneHasCloneRow(all, session) || !cloneHasCloneRow(all, replacement) {
		t.Errorf("clones after replacement = %+v, want registered and replacement only", all)
	}
}

// TestCloneUserCloneMissingRestoreAndNewPath checks a user-registered clone
// that disappears fails the round, recovers when restored, and can be replaced
// by registering from a new path.
func TestCloneUserCloneMissingRestoreAndNewPath(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/clone-user-missing"
	repo := f.Repo(projectName)
	project := f.Register(projectName)
	registered := repo.Path()
	initial := cloneGit(t, repo, registered, "rev-parse", "main")
	session := repo.Clone("clone-user-missing/session")
	if err := f.M.AddClone(f.DB, project.ID, session); err != nil {
		t.Fatalf("AddClone session: %v", err)
	}
	cloneGit(t, repo, session, "checkout", "-q", "-b", "session-work")
	sessionCommit := repo.Commit(session, map[string]string{"session.txt": "session\n"})
	cloneGit(t, repo, session, "checkout", "-q", "main")
	cloneGit(t, repo, registered, "checkout", "-q", "-b", "registered-work")
	registeredCommit := repo.Commit(registered, map[string]string{"registered.txt": "registered\n"})
	cloneGit(t, repo, registered, "checkout", "-q", "main")

	t1 := f.Clock.Now().UTC()
	if err := cloneRound(t, f, project.ID); err != nil {
		t.Fatalf("first clone round: %v", err)
	}
	facts := cloneFacts(t, f, project.ID)
	cloneRequireBranchPlaces(t, facts, "registered-work", map[string]string{registered: registeredCommit})
	cloneRequireBranchPlaces(t, facts, "session-work", map[string]string{session: sessionCommit})

	if err := os.Rename(registered, registered+".gone"); err != nil {
		t.Fatalf("move registered clone away: %v", err)
	}
	t2 := t1.Add(time.Minute)
	f.Clock.Advance(time.Minute)
	before := dbtest.Dump(t, f.DB)
	beforeFacts := cloneFacts(t, f, project.ID)
	roundErr := cloneRound(t, f, project.ID)
	readErr := cloneRequireReadError(t, roundErr)
	if !strings.Contains(readErr.Reason, registered) {
		t.Errorf("failure reason %q does not name missing clone %s", readErr.Reason, registered)
	}
	if after := dbtest.Dump(t, f.DB); after != before {
		t.Errorf("failed clone round changed the database\nbefore:\n%s\nafter:\n%s", before, after)
	}
	if afterFacts := cloneFacts(t, f, project.ID); !reflect.DeepEqual(afterFacts, beforeFacts) {
		t.Errorf("failed clone round changed the snapshot: %+v -> %+v", beforeFacts, afterFacts)
	}

	if err := os.Rename(registered+".gone", registered); err != nil {
		t.Fatalf("restore registered clone: %v", err)
	}
	t3 := t2.Add(time.Minute)
	f.Clock.Advance(time.Minute)
	if err := cloneRound(t, f, project.ID); err != nil {
		t.Fatalf("round after restoring registered clone: %v", err)
	}
	facts = cloneFacts(t, f, project.ID)
	for name, want := range map[string]map[string]string{
		"main":            {registered: initial, session: initial},
		"registered-work": {registered: registeredCommit},
		"session-work":    {session: sessionCommit},
	} {
		branch := cloneRequireBranchPlaces(t, facts, name, want)
		if !branch.AppearedAt.Equal(t1) {
			t.Errorf("branch %q AppearedAt = %v, want preserved %v", name, branch.AppearedAt, t1)
		}
	}

	replacement := repo.Clone("clone-user-missing/replacement")
	cloneGit(t, repo, replacement, "checkout", "-q", "-b", "user-new")
	replacementCommit := repo.Commit(replacement, map[string]string{"user-new.txt": "new\n"})
	cloneGit(t, repo, replacement, "checkout", "-q", "main")
	if err := os.Rename(registered, registered+".gone"); err != nil {
		t.Fatalf("move registered clone away for replacement: %v", err)
	}
	updated, registerErr := f.M.Register(t.Context(), replacement, "")
	if registerErr != nil {
		t.Fatalf("Register replacement clone: %v", registerErr)
	}
	if updated.ID != project.ID {
		t.Fatalf("re-registered project ID = %d, want %d", updated.ID, project.ID)
	}
	t4 := t3.Add(time.Minute)
	f.Clock.Advance(time.Minute)
	if err := cloneRound(t, f, project.ID); err != nil {
		t.Fatalf("round after registering new path: %v", err)
	}
	facts = cloneFacts(t, f, project.ID)
	cloneNoBranch(t, facts, "registered-work")
	next := cloneRequireBranchPlaces(t, facts, "user-new", map[string]string{replacement: replacementCommit})
	if !next.AppearedAt.Equal(t4) {
		t.Errorf("user-new AppearedAt = %v, want %v", next.AppearedAt, t4)
	}
	cloneRequireBranchPlaces(t, facts, "main", map[string]string{replacement: initial, session: initial})
	kept := cloneRequireBranchPlaces(t, facts, "session-work", map[string]string{session: sessionCommit})
	if !kept.AppearedAt.Equal(t1) {
		t.Errorf("session-work AppearedAt = %v, want preserved %v", kept.AppearedAt, t1)
	}
	endRegistered, all := cloneClones(t, f, project.ID)
	if endRegistered != replacement {
		t.Errorf("registered clone = %q, want %q", endRegistered, replacement)
	}
	if cloneHasCloneRow(all, registered) || !cloneHasCloneRow(all, replacement) {
		t.Errorf("clones after re-registering = %+v, want replacement instead of old path", all)
	}
}

// TestCloneMissingDirectoryKinds checks not-exist, non-directory parent and
// plain-file paths count as missing: session clones are removed and user
// registered ones fail.
func TestCloneMissingDirectoryKinds(t *testing.T) {
	f := newFixture(t)
	cases := []struct {
		name string
		make func(t *testing.T) string
	}{
		{
			name: "does-not-exist",
			make: func(t *testing.T) string {
				return filepath.Join(t.TempDir(), "missing")
			},
		},
		{
			name: "parent-is-file",
			make: func(t *testing.T) string {
				parent := filepath.Join(t.TempDir(), "parent")
				if err := os.WriteFile(parent, []byte("not a directory\n"), 0o600); err != nil {
					t.Fatalf("write parent file: %v", err)
				}
				return filepath.Join(parent, "child")
			},
		},
		{
			name: "path-is-file",
			make: func(t *testing.T) string {
				path := filepath.Join(t.TempDir(), "file")
				if err := os.WriteFile(path, []byte("not a clone\n"), 0o600); err != nil {
					t.Fatalf("write clone file: %v", err)
				}
				return path
			},
		},
	}
	for i, tc := range cases {
		for _, user := range []bool{false, true} {
			origin := "session"
			if user {
				origin = "user"
			}
			t.Run(tc.name+"/"+origin, func(t *testing.T) {
				projectName := fmt.Sprintf("example/clone-missing-%d-%s", i, origin)
				repo := f.Repo(projectName)
				project := f.Register(projectName)
				registered := repo.Path()
				initial := cloneGit(t, repo, registered, "rev-parse", "main")
				path := tc.make(t)
				if err := f.M.AddClone(f.DB, project.ID, path); err != nil {
					t.Fatalf("AddClone %s: %v", path, err)
				}
				if user {
					if err := f.DB.Exec(
						`UPDATE clones SET registered_by_user = 1 WHERE project_id = ? AND path = ?`,
						project.ID, path,
					).Error; err != nil {
						t.Fatalf("mark clone user-registered: %v", err)
					}
					before := dbtest.Dump(t, f.DB)
					err := cloneRound(t, f, project.ID)
					readErr := cloneRequireReadError(t, err)
					if !strings.Contains(readErr.Reason, path) {
						t.Errorf("failure reason %q does not name path %s", readErr.Reason, path)
					}
					if after := dbtest.Dump(t, f.DB); after != before {
						t.Errorf("failed clone round changed the database\nbefore:\n%s\nafter:\n%s", before, after)
					}
					return
				}

				if err := cloneRound(t, f, project.ID); err != nil {
					t.Fatalf("round with missing session clone: %v", err)
				}
				facts := cloneFacts(t, f, project.ID)
				cloneRequireBranchPlaces(t, facts, "main", map[string]string{registered: initial})
				if _, all := cloneClones(t, f, project.ID); cloneHasCloneRow(all, path) {
					t.Errorf("missing session clone row %s was not removed: %+v", path, all)
				}
			})
		}
	}
}

// TestCloneUnreadableClonesFailAndAggregate checks unreadable clones fail for
// both origins, all failed paths appear in the error, and a failed round skips
// DeleteClones, leaving the snapshot and session clone rows untouched.
func TestCloneUnreadableClonesFailAndAggregate(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/clone-unreadable"
	repo := f.Repo(projectName)
	project := f.Register(projectName)
	session := repo.Clone("clone-unreadable/session")
	if err := f.M.AddClone(f.DB, project.ID, session); err != nil {
		t.Fatalf("AddClone session: %v", err)
	}
	cloneGit(t, repo, session, "checkout", "-q", "-b", "session-work")
	sessionCommit := repo.Commit(session, map[string]string{"session.txt": "session\n"})
	cloneGit(t, repo, session, "checkout", "-q", "main")
	if err := cloneRound(t, f, project.ID); err != nil {
		t.Fatalf("first clone round: %v", err)
	}

	emptySession := filepath.Join(t.TempDir(), "empty-session")
	if err := os.MkdirAll(emptySession, 0o750); err != nil {
		t.Fatalf("create empty directory: %v", err)
	}
	emptyUser := filepath.Join(t.TempDir(), "empty-user")
	if err := os.MkdirAll(emptyUser, 0o750); err != nil {
		t.Fatalf("create empty user directory: %v", err)
	}
	loopSession := filepath.Join(t.TempDir(), "loop-session")
	if err := os.Symlink(loopSession, loopSession); err != nil {
		t.Fatalf("create symlink loop: %v", err)
	}
	loopUser := filepath.Join(t.TempDir(), "loop-user")
	if err := os.Symlink(loopUser, loopUser); err != nil {
		t.Fatalf("create user symlink loop: %v", err)
	}
	missingSession := filepath.Join(t.TempDir(), "missing-session")
	missingUser := filepath.Join(t.TempDir(), "missing-user")
	for _, path := range []string{emptySession, emptyUser, loopSession, loopUser, missingSession, missingUser} {
		if err := f.M.AddClone(f.DB, project.ID, path); err != nil {
			t.Fatalf("AddClone %s: %v", path, err)
		}
	}
	if err := f.DB.Exec(
		`UPDATE clones SET registered_by_user = 1 WHERE project_id = ? AND path IN (?, ?, ?)`,
		project.ID, emptyUser, loopUser, missingUser,
	).Error; err != nil {
		t.Fatalf("mark user-registered clones: %v", err)
	}

	f.Clock.Advance(time.Minute)
	before := dbtest.Dump(t, f.DB)
	beforeFacts := cloneFacts(t, f, project.ID)
	roundErr := cloneRound(t, f, project.ID)
	readErr := cloneRequireReadError(t, roundErr)
	for _, path := range []string{emptySession, emptyUser, loopSession, loopUser, missingUser} {
		if !strings.Contains(readErr.Reason, path) {
			t.Errorf("failure reason %q does not name unreadable path %s", readErr.Reason, path)
		}
	}
	if strings.Contains(readErr.Reason, missingSession) {
		t.Errorf("failure reason %q names missing session clone %s, want only unreadable paths", readErr.Reason, missingSession)
	}
	if after := dbtest.Dump(t, f.DB); after != before {
		t.Errorf("failed clone round changed the database\nbefore:\n%s\nafter:\n%s", before, after)
	}
	if afterFacts := cloneFacts(t, f, project.ID); !reflect.DeepEqual(afterFacts, beforeFacts) {
		t.Errorf("failed clone round changed the snapshot: %+v -> %+v", beforeFacts, afterFacts)
	}
	if _, all := cloneClones(t, f, project.ID); !cloneHasCloneRow(all, missingSession) {
		t.Errorf("failed clone round removed missing session clone %s: %+v", missingSession, all)
	}
	facts := cloneFacts(t, f, project.ID)
	cloneRequireBranchPlaces(t, facts, "session-work", map[string]string{session: sessionCommit})
}

// TestCloneEmptyRegisteredCloneFails checks a project with no registered clone
// fails with the registration text instead of reading the remaining clones.
func TestCloneEmptyRegisteredCloneFails(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/clone-no-registered"
	repo := f.Repo(projectName)
	project := f.Register(projectName)
	registered := repo.Path()
	initial := cloneGit(t, repo, registered, "rev-parse", "main")
	session := repo.Clone("clone-no-registered/session")
	if err := f.M.AddClone(f.DB, project.ID, session); err != nil {
		t.Fatalf("AddClone session: %v", err)
	}
	cloneGit(t, repo, session, "checkout", "-q", "-b", "session-work")
	sessionCommit := repo.Commit(session, map[string]string{"session.txt": "session\n"})
	cloneGit(t, repo, session, "checkout", "-q", "main")
	if err := cloneRound(t, f, project.ID); err != nil {
		t.Fatalf("first clone round: %v", err)
	}
	facts := cloneFacts(t, f, project.ID)
	cloneRequireBranchPlaces(t, facts, "main", map[string]string{registered: initial, session: initial})
	cloneRequireBranchPlaces(t, facts, "session-work", map[string]string{session: sessionCommit})
	missingSession := filepath.Join(t.TempDir(), "missing-session")
	if err := f.M.AddClone(f.DB, project.ID, missingSession); err != nil {
		t.Fatalf("AddClone missing session: %v", err)
	}

	if err := f.DB.Exec(`UPDATE projects SET clone = '' WHERE id = ?`, project.ID).Error; err != nil {
		t.Fatalf("clear registered clone: %v", err)
	}
	if err := f.DB.Exec(`DELETE FROM clones WHERE project_id = ? AND path = ?`, project.ID, registered).Error; err != nil {
		t.Fatalf("remove registered clone row: %v", err)
	}
	f.Clock.Advance(time.Minute)
	before := dbtest.Dump(t, f.DB)
	beforeFacts := cloneFacts(t, f, project.ID)
	roundErr := cloneRound(t, f, project.ID)
	readErr := cloneRequireReadError(t, roundErr)
	wantReason := "the registered clone already belongs to another project; register it again with a new path"
	if readErr.Reason != wantReason {
		t.Errorf("failure reason = %q, want %q", readErr.Reason, wantReason)
	}
	if after := dbtest.Dump(t, f.DB); after != before {
		t.Errorf("failed clone round changed the database\nbefore:\n%s\nafter:\n%s", before, after)
	}
	if afterFacts := cloneFacts(t, f, project.ID); !reflect.DeepEqual(afterFacts, beforeFacts) {
		t.Errorf("failed clone round changed the snapshot: %+v -> %+v", beforeFacts, afterFacts)
	}
	if _, all := cloneClones(t, f, project.ID); !cloneHasCloneRow(all, missingSession) {
		t.Errorf("empty registered clone round removed session clone %s: %+v", missingSession, all)
	}
}

// TestCloneFailEachWrite checks that failing each write of a clone part round
// rolls the database back completely.
func TestCloneFailEachWrite(t *testing.T) {
	fault := dbtest.NewWriteFault()
	f := newFixture(t, snapshotFaultModule(fault))
	const projectName = "example/clone-rollback"
	repo := f.Repo(projectName)
	project := f.Register(projectName)
	registered := repo.Path()
	initial := cloneGit(t, repo, registered, "rev-parse", "main")
	session := repo.Clone("clone-rollback/session")
	if err := f.M.AddClone(f.DB, project.ID, session); err != nil {
		t.Fatalf("AddClone session: %v", err)
	}
	cloneGit(t, repo, session, "checkout", "-q", "-b", "session-branch")
	repo.Commit(session, map[string]string{"session.txt": "session\n"})
	cloneGit(t, repo, session, "checkout", "-q", "main")
	sessionWT := repo.Worktree(session, "session-wt")
	t1 := f.Clock.Now().UTC()
	if err := cloneRound(t, f, project.ID); err != nil {
		t.Fatalf("first clone round: %v", err)
	}
	facts := cloneFacts(t, f, project.ID)
	cloneRequireWorktrees(t, facts, map[string]Worktree{
		sessionWT: {Path: sessionWT, Clone: session, Branch: "session-wt", Commit: initial, AppearedAt: t1},
	})

	cloneGit(t, repo, registered, "checkout", "-q", "-b", "registered-new")
	newCommit := repo.Commit(registered, map[string]string{"new.txt": "new\n"})
	cloneGit(t, repo, registered, "checkout", "-q", "main")
	newWT := repo.Worktree(registered, "feature/new-wt")
	if err := os.Rename(session, session+".gone"); err != nil {
		t.Fatalf("move session clone away: %v", err)
	}
	t2 := t1.Add(time.Minute)
	f.Clock.Advance(time.Minute)

	dbtest.FailEachWrite(t, f.DB, fault, func() error {
		return cloneRound(t, f, project.ID)
	})

	facts = cloneFacts(t, f, project.ID)
	cloneRequireBranchPlaces(t, facts, "registered-new", map[string]string{registered: newCommit})
	cloneRequireBranchPlaces(t, facts, "main", map[string]string{registered: initial})
	cloneNoBranch(t, facts, "session-branch")
	cloneRequireWorktrees(t, facts, map[string]Worktree{
		newWT: {Path: newWT, Clone: registered, Branch: "feature/new-wt", Commit: initial, AppearedAt: t2},
	})
	if _, all := cloneClones(t, f, project.ID); cloneHasCloneRow(all, session) {
		t.Errorf("session clone row still present after successful round: %+v", all)
	}
	if err := os.Rename(session+".gone", session); err != nil {
		t.Fatalf("restore session clone: %v", err)
	}
}

func cloneShellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// TestCloneTimesOutEachClone checks a clone stops after 30 seconds on the
// injected clock and the remaining clones are still read.
func TestCloneTimesOutEachClone(t *testing.T) {
	f := newFixture(t)
	const projectName = "zz/clone-timeout"
	repo := f.Repo(projectName)
	project := f.Register(projectName)
	registered := repo.Path()
	slow := repo.Clone("aaa/slow")
	fast := repo.Clone("aab/fast")
	for _, path := range []string{slow, fast} {
		if err := f.M.AddClone(f.DB, project.ID, path); err != nil {
			t.Fatalf("AddClone %s: %v", path, err)
		}
	}

	dir := t.TempDir()
	startPath := filepath.Join(dir, "start.fifo")
	releasePath := filepath.Join(dir, "release.fifo")
	logPath := filepath.Join(dir, "git.log")
	for _, path := range []string{startPath, releasePath} {
		if err := syscall.Mkfifo(path, 0o600); err != nil {
			t.Fatalf("create fifo %s: %v", path, err)
		}
	}
	startFile, startErr := os.OpenFile(startPath, os.O_RDWR, 0)
	if startErr != nil {
		t.Fatalf("open start fifo: %v", startErr)
	}
	releaseFile, releaseErr := os.OpenFile(releasePath, os.O_RDWR, 0)
	if releaseErr != nil {
		_ = startFile.Close()
		t.Fatalf("open release fifo: %v", releaseErr)
	}
	realGit, lookPathErr := exec.LookPath("git")
	if lookPathErr != nil {
		_ = startFile.Close()
		_ = releaseFile.Close()
		t.Fatalf("look up git: %v", lookPathErr)
	}
	body := fmt.Sprintf(`#!/bin/sh
sub=
want=
dir=
for arg in "$@"; do
  if [ -n "$want" ]; then
    if [ "$want" = C ]; then dir=$arg; fi
    want=
    continue
  fi
  case "$arg" in
    -C) want=C; continue ;;
    -c) want=c; continue ;;
  esac
  if [ -z "$sub" ]; then sub=$arg; fi
done
printf '%%s %%s\n' "$sub" "$dir" >> %s
if [ "$sub" = for-each-ref ] && [ "$dir" = %s ]; then
  printf 'start\n' > %s
  IFS= read -r _ < %s
fi
exec %s "$@"
`, cloneShellQuote(logPath), cloneShellQuote(slow), cloneShellQuote(startPath), cloneShellQuote(releasePath), cloneShellQuote(realGit))
	wrapper := filepath.Join(dir, "git")
	if err := os.WriteFile(wrapper, []byte(body), 0o700); err != nil {
		_ = startFile.Close()
		_ = releaseFile.Close()
		t.Fatalf("write fake git: %v", err)
	}
	f.M.git = git.New(git.Options{Git: wrapper, GH: f.Env.GH()})

	p := clonePart(f)
	result := make(chan error, 1)
	go func() {
		ctx := context.Background()
		in, err := f.M.loadRound(ctx, project.ID)
		if err != nil {
			result <- err
			return
		}
		a, err := p.read(ctx, in)
		if err != nil {
			result <- err
			return
		}
		if a == nil {
			result <- nil
			return
		}
		result <- f.M.commitPart(ctx, project.ID, a, nil)
	}()
	resultRead := false
	t.Cleanup(func() {
		_, _ = releaseFile.WriteString("go\n")
		_ = releaseFile.Close()
		_ = startFile.Close()
		if !resultRead {
			select {
			case <-result:
			case <-time.After(5 * time.Second):
			}
		}
	})

	started := make(chan error, 1)
	go func() {
		_, err := bufio.NewReader(startFile).ReadString('\n')
		started <- err
	}()
	select {
	case err := <-started:
		if err != nil {
			t.Fatalf("read git start marker: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for the slow clone read to start")
	}

	f.Clock.Advance(29 * time.Second)
	select {
	case err := <-result:
		resultRead = true
		t.Fatalf("clone round returned before 30 seconds: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	f.Clock.Advance(time.Second)
	var roundErr error
	select {
	case roundErr = <-result:
		resultRead = true
	case <-time.After(10 * time.Second):
		t.Fatal("clone round did not return after the clone timeout")
	}
	readErr := cloneRequireReadError(t, roundErr)
	wantReason := fmt.Sprintf("reading clone %s timed out (30 seconds)", slow)
	if readErr.Reason != wantReason {
		t.Errorf("failure reason = %q, want %q", readErr.Reason, wantReason)
	}

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read git log: %v", err)
	}
	log := string(data)
	for _, path := range []string{fast, registered} {
		if !strings.Contains(log, "for-each-ref "+path+"\n") {
			t.Errorf("git log does not show %s read after %s timed out:\n%s", path, slow, log)
		}
	}
}

func TestCloneReadLimitConstant(t *testing.T) {
	if cloneReadLimit != 30*time.Second {
		t.Errorf("cloneReadLimit = %s, want 30s", cloneReadLimit)
	}
}

// TestCloneRestoredSessionCloneKept checks that a session clone restored while
// the round is read is not deleted at commit time, while one still missing is.
func TestCloneRestoredSessionCloneKept(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/clone-restored-session"
	repo := f.Repo(projectName)
	project := f.Register(projectName)
	registered := repo.Path()
	initial := cloneGit(t, repo, registered, "rev-parse", "main")
	session := repo.Clone("clone-restored-session/session")
	if err := f.M.AddClone(f.DB, project.ID, session); err != nil {
		t.Fatalf("AddClone session: %v", err)
	}
	cloneGit(t, repo, session, "checkout", "-q", "-b", "session-work")
	sessionCommit := repo.Commit(session, map[string]string{"session.txt": "session\n"})
	cloneGit(t, repo, session, "checkout", "-q", "main")
	sessionWT := repo.Worktree(session, "session-wt")
	stillMissing := filepath.Join(t.TempDir(), "still-missing")
	if err := f.M.AddClone(f.DB, project.ID, stillMissing); err != nil {
		t.Fatalf("AddClone stillMissing: %v", err)
	}
	if err := os.Rename(session, session+".gone"); err != nil {
		t.Fatalf("move session clone away: %v", err)
	}

	ctx := t.Context()
	in, err := f.M.loadRound(ctx, project.ID)
	if err != nil {
		t.Fatalf("loadRound: %v", err)
	}
	a, err := f.M.readClonePart(ctx, in)
	if err != nil {
		t.Fatalf("readClonePart: %v", err)
	}
	if a == nil {
		t.Fatal("readClonePart returned no apply")
	}
	if err := os.Rename(session+".gone", session); err != nil {
		t.Fatalf("restore session clone: %v", err)
	}
	if err := f.M.AddClone(f.DB, project.ID, session); err != nil {
		t.Fatalf("AddClone restored session clone: %v", err)
	}
	if err := f.M.commitPart(ctx, project.ID, a, nil); err != nil {
		t.Fatalf("commitPart: %v", err)
	}
	_, all := cloneClones(t, f, project.ID)
	if !cloneHasCloneRow(all, session) {
		t.Errorf("restored session clone row was removed: %+v", all)
	}
	if cloneHasCloneRow(all, stillMissing) {
		t.Errorf("still-missing session clone row remains: %+v", all)
	}

	f.Clock.Advance(time.Minute)
	if err := cloneRound(t, f, project.ID); err != nil {
		t.Fatalf("round after restore: %v", err)
	}
	facts := cloneFacts(t, f, project.ID)
	cloneRequireBranchPlaces(t, facts, "main", map[string]string{registered: initial, session: initial})
	cloneRequireBranchPlaces(t, facts, "session-work", map[string]string{session: sessionCommit})
	nextTime := fixtureStart.Add(time.Minute)
	cloneRequireWorktrees(t, facts, map[string]Worktree{
		sessionWT: {Path: sessionWT, Clone: session, Branch: "session-wt", Commit: initial, AppearedAt: nextTime},
	})
}

func cloneSubmoduleSetup(t *testing.T, f *fixture, projectName string) (*sandbox.Repo, Project, string, string, string) {
	t.Helper()
	repo := f.Repo(projectName)
	project := f.Register(projectName)
	registered := repo.Path()
	super := t.TempDir()
	sub := originMakeSubmodule(t, repo, super)
	subGit := originRealPath(t, filepath.Join(super, ".git", "modules", "sub"))
	if err := f.M.AddClone(f.DB, project.ID, subGit); err != nil {
		t.Fatalf("AddClone submodule: %v", err)
	}
	return repo, project, registered, sub, subGit
}

// TestCloneSubmoduleCheckout covers a submodule clone with its checkout present
// and with its checkout directory removed, for session and registered clones.
func TestCloneSubmoduleCheckout(t *testing.T) {
	t.Run("present", func(t *testing.T) {
		f := newFixture(t)
		const projectName = "example/clone-submodule-present"
		repo, project, registered, sub, subGit := cloneSubmoduleSetup(t, f, projectName)
		initial := cloneGit(t, repo, registered, "rev-parse", "main")
		cloneGit(t, repo, sub, "checkout", "-q", "-b", "sub-work")
		subCommit := repo.Commit(sub, map[string]string{"sub.txt": "sub\n"})
		cloneGit(t, repo, sub, "checkout", "-q", "main")
		cloneGit(t, repo, sub, "branch", "sub-wt-branch", initial)
		subWT := filepath.Join(t.TempDir(), "sub-wt")
		cloneGit(t, repo, sub, "worktree", "add", "-q", subWT, "sub-wt-branch")

		t1 := f.Clock.Now().UTC()
		if err := cloneRound(t, f, project.ID); err != nil {
			t.Fatalf("clone round: %v", err)
		}
		facts := cloneFacts(t, f, project.ID)
		cloneRequireBranchPlaces(t, facts, "main", map[string]string{registered: initial, subGit: initial})
		cloneRequireBranchPlaces(t, facts, "sub-work", map[string]string{subGit: subCommit})
		cloneRequireWorktrees(t, facts, map[string]Worktree{
			subWT: {Path: subWT, Clone: subGit, Branch: "sub-wt-branch", Commit: initial, AppearedAt: t1},
		})
	})

	t.Run("session checkout removed", func(t *testing.T) {
		f := newFixture(t)
		const projectName = "example/clone-submodule-session"
		repo, project, registered, sub, subGit := cloneSubmoduleSetup(t, f, projectName)
		initial := cloneGit(t, repo, registered, "rev-parse", "main")
		cloneGit(t, repo, sub, "checkout", "-q", "-b", "sub-work")
		subCommit := repo.Commit(sub, map[string]string{"sub.txt": "sub\n"})
		cloneGit(t, repo, sub, "checkout", "-q", "main")
		subWT := filepath.Join(t.TempDir(), "sub-wt")
		cloneGit(t, repo, sub, "worktree", "add", "-q", "-b", "sub-wt-branch", subWT, initial)
		if err := cloneRound(t, f, project.ID); err != nil {
			t.Fatalf("first clone round: %v", err)
		}
		facts := cloneFacts(t, f, project.ID)
		cloneRequireBranchPlaces(t, facts, "sub-work", map[string]string{subGit: subCommit})

		repo.Edit(filepath.Dir(sub), func() {
			if err := os.Rename(sub, sub+".gone"); err != nil {
				t.Fatalf("remove submodule checkout: %v", err)
			}
		})
		f.Clock.Advance(time.Minute)
		if err := cloneRound(t, f, project.ID); err != nil {
			t.Fatalf("clone round with missing submodule checkout: %v", err)
		}
		facts = cloneFacts(t, f, project.ID)
		cloneNoBranch(t, facts, "sub-work")
		cloneRequireBranchPlaces(t, facts, "main", map[string]string{registered: initial})
		if len(facts.Worktrees) != 0 {
			t.Errorf("worktrees = %+v, want none after submodule checkout removed", facts.Worktrees)
		}
		if _, all := cloneClones(t, f, project.ID); cloneHasCloneRow(all, subGit) {
			t.Errorf("submodule clone row still present: %+v", all)
		}
	})

	t.Run("registered checkout removed", func(t *testing.T) {
		f := newFixture(t)
		const projectName = "example/clone-submodule-user"
		repo := f.Repo(projectName)
		super := t.TempDir()
		sub := originMakeSubmodule(t, repo, super)
		if _, err := repo.Git(sub, "config", "remote.origin.url", "https://github.com/"+projectName+".git"); err != nil {
			t.Fatalf("configure submodule origin: %v", err)
		}
		project, err := f.M.Register(t.Context(), sub, "")
		if err != nil {
			t.Fatalf("Register submodule: %v", err)
		}
		subGit := originRealPath(t, filepath.Join(super, ".git", "modules", "sub"))
		repo.Edit(super, func() {
			if err := os.Rename(sub, sub+".gone"); err != nil {
				t.Fatalf("remove submodule checkout: %v", err)
			}
		})
		before := dbtest.Dump(t, f.DB)
		roundErr := cloneRound(t, f, project.ID)
		readErr := cloneRequireReadError(t, roundErr)
		if !strings.Contains(readErr.Reason, subGit) || !strings.Contains(readErr.Reason, "checkout directory") {
			t.Errorf("failure reason = %q, want clone %s and missing checkout", readErr.Reason, subGit)
		}
		if after := dbtest.Dump(t, f.DB); after != before {
			t.Errorf("failed clone round changed the database")
		}
	})
}
