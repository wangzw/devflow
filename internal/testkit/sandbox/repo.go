package sandbox

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	repoMainBranch  = "main"
	repoOriginURL   = "https://github.com/"
	repoStartUnix   = int64(1767225600) // 2026-01-01T00:00:00Z
	repoInitialFile = "README.md"
)

type repoClone struct {
	owner      *Repo
	root       string
	commonDir  string
	base       Snapshot
	unopenable bool
	gone       bool
	editDepth  int
}

type envRepoStore struct {
	mu     sync.Mutex
	snapMu sync.Mutex
	repos  map[string]*Repo
	clones []*repoClone
}

// Repo is a bare remote repository with real git clones for one project.
type Repo struct {
	env            *Env
	project        string
	barePath       string
	hiddenBarePath string
	firstClone     string

	mu           sync.Mutex
	seq          int
	nextWorktree int
	broken       bool
	lastHeads    map[string]string
	writable     atomic.Bool

	historyMu         sync.Mutex
	remoteHeadHistory map[string]map[string]struct{}
}

// SetWritable marks the repository as a writable train project for clone
// read-only checks. Writable repositories allow remote-tracking updates under
// refs/remotes/origin/ for the target branch and branches observed on the bare
// remote, only at commits those branches pointed to on the bare remote, along
// with the reflogs and the objects reachable from those commits. Worktree
// files, the index, local branches, tags, FETCH_HEAD and other changes still
// fail.
func (r *Repo) SetWritable(writable bool) {
	r.writable.Store(writable)
}

// Repo returns the repository for project, creating its bare remote and first
// clone on the first call. Repeated calls with the same project return the same
// Repo.
func (e *Env) Repo(project string) *Repo {
	e.repoStore.mu.Lock()
	defer e.repoStore.mu.Unlock()
	if r, ok := e.repoStore.repos[project]; ok {
		return r
	}
	if e.repoStore.repos == nil {
		e.repoStore.repos = make(map[string]*Repo)
	}
	r := e.newRepo(project)
	e.repoStore.repos[project] = r
	return r
}

func (e *Env) newRepo(project string) *Repo {
	barePath := filepath.Join(e.bareDir, filepath.FromSlash(project)+".git")
	hiddenPath := filepath.Join(e.root, "offline", filepath.FromSlash(project)+".git")
	r := &Repo{
		env:            e,
		project:        project,
		barePath:       barePath,
		hiddenBarePath: hiddenPath,
	}
	date := repoDate(1)
	if err := os.MkdirAll(filepath.Dir(barePath), 0o750); err != nil {
		e.t.Fatalf("sandbox.Repo: create %s: %v", filepath.Dir(barePath), err)
	}
	r.mustGit(e.root, date, "init", "--bare", "-q", "-b", repoMainBranch, barePath)
	if err := repoDisableAutoMaintenance(filepath.Join(barePath, "config")); err != nil {
		e.t.Fatalf("sandbox.Repo: disable auto maintenance in %s: %v", barePath, err)
	}

	clonePath := filepath.Join(e.root, "clones", filepath.FromSlash(project), "origin")
	if err := os.MkdirAll(clonePath, 0o750); err != nil {
		e.t.Fatalf("sandbox.Repo: create %s: %v", clonePath, err)
	}
	r.mustGit(clonePath, date, "init", "-q", "-b", repoMainBranch)
	if err := repoDisableAutoMaintenance(filepath.Join(clonePath, ".git", "config")); err != nil {
		e.t.Fatalf("sandbox.Repo: disable auto maintenance in %s: %v", clonePath, err)
	}
	if err := repoAppendRemoteOrigin(filepath.Join(clonePath, ".git", "config"), repoOriginURLFor(project)); err != nil {
		e.t.Fatalf("sandbox.Repo: configure origin: %v", err)
	}
	if err := os.WriteFile(filepath.Join(clonePath, repoInitialFile), []byte("initial\n"), 0o600); err != nil {
		e.t.Fatalf("sandbox.Repo: write initial file: %v", err)
	}
	r.mustGit(clonePath, date, "add", repoInitialFile)
	r.mustGit(clonePath, date, "commit", "-q", "-m", "commit 1")
	r.mustGit(clonePath, date, "push", "-q", "-u", "origin", repoMainBranch)
	initial := r.headCommit(clonePath, date)

	r.firstClone = clonePath
	r.seq = 1
	r.lastHeads = map[string]string{repoMainBranch: initial}
	r.recordRemoteBranchHead(repoMainBranch, initial)
	e.repoStore.clones = append(e.repoStore.clones, r.makeCloneRecord(clonePath))
	return r
}

// Path returns the absolute path of the first clone.
func (r *Repo) Path() string {
	return r.firstClone
}

// Clone creates another clone of the project's remote in dir. A relative dir is
// placed under the sandbox temporary directory for this project; an absolute
// dir is used as is. Cloning into an already recorded path replaces that path's
// record. It returns the absolute path of the clone.
func (r *Repo) Clone(dir string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var target string
	if filepath.IsAbs(dir) {
		target = dir
	} else {
		target = filepath.Join(r.env.root, "clones", filepath.FromSlash(r.project), "clones", filepath.FromSlash(dir))
	}
	abs, err := filepath.Abs(target)
	if err != nil {
		r.env.t.Fatalf("sandbox.Repo: resolve clone dir %s: %v", dir, err)
	}
	target = filepath.Clean(abs)
	if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
		r.env.t.Fatalf("sandbox.Repo: create %s: %v", filepath.Dir(target), err)
	}
	date := repoDate(r.seq)
	r.mustGit(r.env.root, date, "clone", "-q", repoOriginURLFor(r.project), target)
	if err := repoDisableAutoMaintenance(filepath.Join(target, ".git", "config")); err != nil {
		r.env.t.Fatalf("sandbox.Repo: disable auto maintenance in %s: %v", target, err)
	}
	clone := r.makeCloneRecord(target)
	r.env.repoStore.mu.Lock()
	clones := make([]*repoClone, 0, len(r.env.repoStore.clones)+1)
	for _, existing := range r.env.repoStore.clones {
		if existing.root == clone.root || existing.commonDir == clone.commonDir {
			continue
		}
		clones = append(clones, existing)
	}
	r.env.repoStore.clones = append(clones, clone)
	r.env.repoStore.mu.Unlock()
	return target
}

// Worktree adds a worktree for branch in clone and returns its absolute path.
// When the branch does not exist locally, it is created from the clone's
// origin/main. The service must not be fetching the same clone when Worktree
// is called; let it settle first.
func (r *Repo) Worktree(clone, branch string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nextWorktree++
	wtPath := filepath.Join(r.env.root, "worktrees", filepath.FromSlash(r.project), fmt.Sprintf("wt-%d", r.nextWorktree))
	abs, err := filepath.Abs(wtPath)
	if err != nil {
		r.env.t.Fatalf("sandbox.Repo: resolve worktree dir %s: %v", wtPath, err)
	}
	wtPath = filepath.Clean(abs)
	date := repoDate(r.seq)
	r.env.editAt(r, clone, func() {
		if err := os.MkdirAll(filepath.Dir(wtPath), 0o750); err != nil {
			r.env.t.Fatalf("sandbox.Repo: create %s: %v", filepath.Dir(wtPath), err)
		}
		exists, err := r.refExists(clone, date, "refs/heads/"+branch)
		if err != nil {
			r.env.t.Fatalf("sandbox.Repo: %v", err)
		}
		if exists {
			r.mustGit(clone, date, "worktree", "add", "-q", wtPath, branch)
		} else {
			r.mustGit(clone, date, "worktree", "add", "-q", "-b", branch, wtPath, "origin/"+repoMainBranch)
		}
	})
	return wtPath
}

// Commit writes files to dir, stages all changes, and commits them with the
// next fixed identity timestamp and message. It returns the full commit hash.
// The service must not be fetching the same clone when Commit is called; let it
// settle first.
func (r *Repo) Commit(dir string, files map[string]string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	seq := r.seq
	date := repoDate(seq)
	r.env.editAt(r, dir, func() {
		names := make([]string, 0, len(files))
		for name := range files {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			path := filepath.Join(dir, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
				r.env.t.Fatalf("sandbox.Repo: create %s: %v", filepath.Dir(path), err)
			}
			if err := os.WriteFile(path, []byte(files[name]), 0o600); err != nil {
				r.env.t.Fatalf("sandbox.Repo: write %s: %v", path, err)
			}
		}
		r.mustGit(dir, date, "add", "-A")
		r.mustGit(dir, date, "commit", "-q", "--allow-empty", "-m", fmt.Sprintf("commit %d", seq))
	})
	return r.headCommit(dir, date)
}

// Push pushes branch from dir to origin. It fails the test while the remote is
// broken by Break. The service must not be fetching the same clone when Push is
// called; let it settle first.
func (r *Repo) Push(dir, branch string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requireRemote()
	date := repoDate(r.seq)
	r.env.editAt(r, dir, func() {
		r.mustGit(dir, date, "push", "-q", "origin", "refs/heads/"+branch+":refs/heads/"+branch)
	})
	r.refreshHeads()
}

// Land updates the remote main branch to segment by fast-forwarding it.
// segment is a branch name or commit found in any clone of this repository. It
// fails the test while the remote is broken by Break, when the name resolves
// to different commits in different clones, or when the move is not a
// fast-forward. Land does not take a clone snapshot and may be called while the
// service is fetching.
func (r *Repo) Land(segment string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requireRemote()
	date := repoDate(r.seq)
	commit, source := r.resolveCommit(segment)
	r.fetchIntoBare(source, commit, date)
	old := r.mustGitBare(date, "rev-parse", "--verify", "refs/heads/"+repoMainBranch)
	ok, err := r.isAncestor(old, commit, date)
	if err != nil {
		r.env.t.Fatalf("sandbox.Repo: Land(%s): %v", segment, err)
	}
	if !ok {
		r.env.t.Fatalf("sandbox.Repo: Land(%s): %s is not a fast-forward of %s", segment, commit, old)
	}
	r.mustGitBare(date, "update-ref", "refs/heads/"+repoMainBranch, commit)
	r.refreshHeads()
}

// FetchRemote refreshes refs/remotes/origin/<branch> in every clone of this
// repository from the bare remote without changing the bare remote, local
// branches or worktrees. ref accepts a branch name or refs/heads/<branch>. It
// records the resulting state in each clone's snapshot baseline and fails the
// test when ref is invalid, the remote is broken or git fetch fails. It is safe
// for concurrent use.
func (r *Repo) FetchRemote(ref string) {
	r.env.t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requireRemote()
	date := repoDate(r.seq)
	_, branch, ok := r.remoteRefName(ref, date)
	if !ok {
		r.env.t.Fatalf("sandbox.Repo: FetchRemote: invalid ref %q", ref)
		return
	}
	fetched := false
	for _, clone := range r.cloneRecordsForSelf() {
		if _, err := os.Stat(clone.root); err != nil {
			continue
		}
		fetched = true
		r.env.editAt(r, clone.root, func() {
			r.mustGit(clone.root, date, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head",
				"origin", "+refs/heads/"+branch+":refs/remotes/origin/"+branch)
		})
	}
	if !fetched {
		r.env.t.Fatalf("sandbox.Repo: FetchRemote(%s): no clone found", ref)
	}
}

// ResetTarget forces the remote main branch to commit. It fails the test while
// the remote is broken by Break or when commit resolves to different commits
// in different clones. ResetTarget does not take a clone snapshot and may be
// called while the service is fetching.
func (r *Repo) ResetTarget(commit string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requireRemote()
	date := repoDate(r.seq)
	resolved, source := r.resolveCommit(commit)
	r.fetchIntoBare(source, resolved, date)
	r.mustGitBare(date, "update-ref", "refs/heads/"+repoMainBranch, resolved)
	r.refreshHeads()
}

// Break makes the remote unavailable and moves its bare repository aside.
// Calling Break again restores it. Until it is called again, Push, Land and
// ResetTarget fail the test. Break does not take a clone snapshot and may be
// called while the service is fetching.
func (r *Repo) Break() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.broken {
		r.refreshHeads()
		if err := os.MkdirAll(filepath.Dir(r.hiddenBarePath), 0o750); err != nil {
			r.env.t.Fatalf("sandbox.Repo: create %s: %v", filepath.Dir(r.hiddenBarePath), err)
		}
		if err := os.Rename(r.barePath, r.hiddenBarePath); err != nil {
			r.env.t.Fatalf("sandbox.Repo: break remote: %v", err)
		}
		r.broken = true
		return
	}
	if err := os.Rename(r.hiddenBarePath, r.barePath); err != nil {
		r.env.t.Fatalf("sandbox.Repo: restore remote: %v", err)
	}
	r.broken = false
	r.refreshHeads()
}

// RemoteHeads returns the remote branch names without the refs/heads/ prefix
// mapped to their full commit hashes. It is safe for concurrent use and does
// not take a clone snapshot, so it may be called while the service is fetching.
// While the remote is broken it returns the last result read before Break. It
// reports errors with t.Errorf and returns an empty map.
func (r *Repo) RemoteHeads() map[string]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.broken {
		return repoCopyHeads(r.lastHeads)
	}
	date := repoDate(r.seq)
	out, stderr, err := r.execGitBare(date, "for-each-ref", "--format=%(refname)%09%(objectname)", "refs/heads")
	if err != nil {
		r.env.t.Errorf("sandbox.Repo: RemoteHeads: %v", repoGitErr([]string{"for-each-ref"}, r.barePath, err, stderr))
		return map[string]string{}
	}
	heads, err := repoParseHeads(out)
	if err != nil {
		r.env.t.Errorf("sandbox.Repo: RemoteHeads: %v", err)
		return map[string]string{}
	}
	r.lastHeads = heads
	r.recordRemoteBranchHeads(heads)
	return repoCopyHeads(heads)
}

// Git runs git with args in dir using the fixed author and the timestamp of the
// current commit sequence, without advancing it. It returns git's standard
// output, and its error includes standard error. When dir belongs to a clone,
// the change is checked against and refreshed into that clone's baseline. When
// dir is a git repository not recorded yet, such as a moved clone or a clone
// created through Git, it is recorded with a baseline taken after the change;
// bare remotes managed by Repo are excluded. The service must not be fetching
// the same clone when Git is called; let it settle first.
func (r *Repo) Git(dir string, args ...string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	date := repoDate(r.seq)
	var stdout string
	var gitErr error
	r.env.editAt(r, dir, func() {
		var stderr string
		stdout, stderr, gitErr = r.execGit(dir, date, args...)
		if gitErr != nil {
			gitErr = repoGitErr(args, dir, gitErr, stderr)
		}
	})
	return stdout, gitErr
}

// Edit runs change against the clone containing dir after checking it against
// the baseline, then records the resulting state as the new baseline. When dir
// is a git repository not recorded yet, it is recorded after change. Methods
// called on the same clone from inside an outer Edit skip the baseline
// comparison, and the outermost Edit refreshes the baseline even when change
// stops the test. The service must not be fetching the same clone when Edit is
// called; let it settle first.
func (r *Repo) Edit(dir string, change func()) {
	r.env.editAt(r, dir, change)
}

func (e *Env) editAt(owner *Repo, dir string, change func()) {
	clone := e.findClone(dir)
	if clone == nil {
		defer e.recordUnrecordedClone(owner, dir)
		change()
		return
	}
	outer := e.beginCloneEdit(clone)
	if outer {
		ok, err := e.assertCloneUnchanged(clone)
		if err != nil {
			e.endCloneEdit(clone)
			e.t.Fatalf("sandbox: %v", err)
			return
		}
		if !ok {
			e.endCloneEdit(clone)
			e.t.Fatalf("sandbox: clone %s changed outside sandbox methods", clone.root)
			return
		}
	}
	defer func() {
		if e.endCloneEdit(clone) {
			e.refreshClone(clone)
		}
	}()
	change()
}

func (e *Env) beginCloneEdit(clone *repoClone) bool {
	e.repoStore.mu.Lock()
	defer e.repoStore.mu.Unlock()
	if clone.editDepth > 0 {
		clone.editDepth++
		return false
	}
	clone.editDepth = 1
	return true
}

func (e *Env) endCloneEdit(clone *repoClone) bool {
	e.repoStore.mu.Lock()
	defer e.repoStore.mu.Unlock()
	if clone.editDepth > 0 {
		clone.editDepth--
	}
	return clone.editDepth == 0
}

func (e *Env) cloneBaseline(clone *repoClone) (Snapshot, bool, bool) {
	e.repoStore.mu.Lock()
	defer e.repoStore.mu.Unlock()
	return clone.base, clone.unopenable, clone.gone
}

func (e *Env) setCloneBaseline(clone *repoClone, base Snapshot, unopenable, gone bool) {
	e.repoStore.mu.Lock()
	defer e.repoStore.mu.Unlock()
	clone.base = base
	clone.unopenable = unopenable
	clone.gone = gone
}

func (e *Env) assertCloneUnchanged(clone *repoClone) (bool, error) {
	if _, err := os.Stat(clone.root); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return true, nil
		}
		return false, fmt.Errorf("stat clone %s: %w", clone.root, err)
	}
	base, baseUnopenable, gone := e.cloneBaseline(clone)
	current, currentOpenable, errs := e.captureSnapshot(clone.root)
	if len(errs) > 0 {
		return false, fmt.Errorf("snapshot clone %s: %s", clone.root, strings.Join(errs, "; "))
	}
	rec := &repoDiffTB{TB: e.t}
	switch {
	case gone || base == nil:
		rec.Errorf("read-only check: clone %s: before <absent>, after present", clone.root)
	case !baseUnopenable && !currentOpenable:
		rec.Errorf("read-only check: clone %s: before openable, after unopenable", clone.root)
	case baseUnopenable && currentOpenable:
		rec.Errorf("read-only check: clone %s: before unopenable, after openable", clone.root)
	default:
		rec = e.cloneDiffTB(clone.root)
		assertCloneReadOnly(rec, base, current, repoMainBranch, clone)
	}
	return !rec.failed, nil
}

func assertCloneReadOnly(t testing.TB, before, after Snapshot, target string, clone *repoClone) {
	t.Helper()
	if clone.owner != nil && clone.owner.writable.Load() {
		allowed := clone.owner.remoteTrackingAllowance()
		allowed.addSnapshot(before)
		assertWritableReadOnly(t, before, after, target, allowed)
		return
	}
	AssertReadOnly(t, before, after, target)
}

type remoteTrackingAllowance struct {
	branches map[string]map[string]struct{}
}

func newRemoteTrackingAllowance() *remoteTrackingAllowance {
	return &remoteTrackingAllowance{branches: make(map[string]map[string]struct{})}
}

func (a *remoteTrackingAllowance) addBranch(branch string) {
	if branch == "" || branch == "HEAD" {
		return
	}
	if a.branches[branch] == nil {
		a.branches[branch] = make(map[string]struct{})
	}
}

func (a *remoteTrackingAllowance) addHead(branch, sha string) {
	if !snapshotIsHexSHA(sha) || strings.Trim(sha, "0") == "" {
		return
	}
	a.addBranch(branch)
	a.branches[branch][sha] = struct{}{}
}

func (a *remoteTrackingAllowance) allowsBranch(branch string) bool {
	_, ok := a.branches[branch]
	return ok
}

func (a *remoteTrackingAllowance) allowsHead(branch, sha string) bool {
	if a.branches[branch] == nil {
		return false
	}
	_, ok := a.branches[branch][sha]
	return ok
}

func (a *remoteTrackingAllowance) roots() []string {
	seen := make(map[string]struct{})
	for _, heads := range a.branches {
		for sha := range heads {
			seen[sha] = struct{}{}
		}
	}
	roots := make([]string, 0, len(seen))
	for sha := range seen {
		roots = append(roots, sha)
	}
	sort.Strings(roots)
	return roots
}

func (a *remoteTrackingAllowance) addSnapshot(snapshot Snapshot) {
	commonDir := snapshot[snapshotKeyID(snapshotKeyMeta, "common_dir")]
	for key, value := range snapshot {
		parts := snapshotKeyParts(key)
		if len(parts) != 2 {
			continue
		}
		switch parts[0] {
		case snapshotKeyRef:
			branch, ok := strings.CutPrefix(parts[1], "refs/remotes/origin/")
			if !ok || branch == "" || branch == "HEAD" {
				continue
			}
			a.addBranch(branch)
			a.addHead(branch, value)
		case snapshotKeyGitFile:
			if commonDir == "" {
				continue
			}
			path := filepath.Clean(parts[1])
			if branch, isLog := repoRemoteTrackingGitPath(commonDir, path, "logs/refs/remotes/origin"); isLog && branch != "HEAD" {
				if content, ok := snapshotRegularContent(value); ok {
					a.addReflogContent(branch, content)
				}
			} else if branch, isRef := repoRemoteTrackingGitPath(commonDir, path, "refs/remotes/origin"); isRef && branch != "HEAD" {
				if content, ok := snapshotRegularContent(value); ok {
					a.addHead(branch, strings.TrimSpace(content))
				}
			}
		}
	}
}

func (a *remoteTrackingAllowance) addReflogContent(branch, content string) {
	for _, line := range strings.Split(content, "\n") {
		if line == "" {
			continue
		}
		beforeTab, _, _ := strings.Cut(line, "\t")
		fields := strings.Fields(beforeTab)
		if len(fields) < 2 {
			continue
		}
		a.addHead(branch, fields[0])
		a.addHead(branch, fields[1])
	}
}

func reflogAllowedForBranch(beforeContent, content string, allowed *remoteTrackingAllowance, branch string) bool {
	if beforeContent != "" && !strings.HasPrefix(content, beforeContent) {
		return false
	}
	for _, line := range strings.Split(content, "\n") {
		if line == "" {
			continue
		}
		beforeTab, _, _ := strings.Cut(line, "\t")
		fields := strings.Fields(beforeTab)
		if len(fields) < 2 {
			return false
		}
		for _, sha := range fields[:2] {
			if snapshotIsHexSHA(sha) && strings.Trim(sha, "0") == "" {
				continue
			}
			if !allowed.allowsHead(branch, sha) {
				return false
			}
		}
	}
	return true
}

func assertWritableReadOnly(t testing.TB, before, after Snapshot, target string, allowed *remoteTrackingAllowance) {
	t.Helper()
	commonDir := after[snapshotKeyID(snapshotKeyMeta, "common_dir")]
	if commonDir == "" {
		commonDir = before[snapshotKeyID(snapshotKeyMeta, "common_dir")]
	}
	beforeCopy := copySnapshot(before)
	afterCopy := copySnapshot(after)
	extraRoots := allowed.roots()
	addRoot := func(sha string) {
		sha = strings.TrimSpace(sha)
		if snapshotIsHexSHA(sha) && strings.Trim(sha, "0") != "" {
			extraRoots = append(extraRoots, sha)
		}
	}
	for _, key := range snapshotUnionKeys(before, after) {
		parts := snapshotKeyParts(key)
		switch parts[0] {
		case snapshotKeyRef:
			if len(parts) != 2 {
				continue
			}
			branch, ok := strings.CutPrefix(parts[1], "refs/remotes/origin/")
			if !ok || branch == "" || branch == "HEAD" || branch == target {
				continue
			}
			if !allowed.allowsBranch(branch) {
				continue
			}
			bv, bok := before[key]
			av, aok := after[key]
			if bok == aok && bv == av {
				continue
			}
			if !aok || strings.HasPrefix(av, "symref:") || !allowed.allowsHead(branch, av) {
				continue
			}
			addRoot(av)
			if bok {
				afterCopy[key] = bv
			} else {
				delete(afterCopy, key)
			}
		case snapshotKeyGitFile:
			if len(parts) != 2 || commonDir == "" {
				continue
			}
			path := filepath.Clean(parts[1])
			refBranch, isRef := repoRemoteTrackingGitPath(commonDir, path, "refs/remotes/origin")
			logBranch, isLog := repoRemoteTrackingGitPath(commonDir, path, "logs/refs/remotes/origin")
			branch := refBranch
			if !isRef {
				branch = logBranch
			}
			if (!isRef && !isLog) || branch == "HEAD" || branch == target {
				continue
			}
			if !allowed.allowsBranch(branch) {
				continue
			}
			bv, bok := before[key]
			av, aok := after[key]
			if bok == aok && bv == av {
				continue
			}
			if !aok {
				continue
			}
			content, ok := snapshotRegularContent(av)
			if !ok {
				continue
			}
			if isRef {
				sha := strings.TrimSpace(content)
				if !allowed.allowsHead(branch, sha) {
					continue
				}
				addRoot(sha)
			} else {
				beforeContent := ""
				if bok {
					if beforeState, ok := snapshotRegularContent(bv); ok {
						beforeContent = beforeState
					}
				}
				if !reflogAllowedForBranch(beforeContent, content, allowed, branch) {
					continue
				}
				addReflogRoots(content, addRoot)
			}
			if bok {
				afterCopy[key] = bv
			} else {
				delete(afterCopy, key)
			}
		}
	}
	if len(extraRoots) > 0 && commonDir != "" {
		targetReflog := filepath.Clean(filepath.Join(commonDir, "logs", "refs", "remotes", "origin", filepath.FromSlash(target)))
		key := snapshotKeyID(snapshotKeyGitFile, targetReflog)
		content := ""
		if state, ok := afterCopy[key]; ok {
			if parsed, ok := snapshotRegularContent(state); ok {
				content = parsed
			}
		}
		var b strings.Builder
		b.WriteString(content)
		newline := strings.HasSuffix(content, "\n")
		for _, sha := range extraRoots {
			if b.Len() > 0 && !newline {
				b.WriteByte('\n')
			}
			b.WriteString("0000000000000000000000000000000000000000 ")
			b.WriteString(sha)
			b.WriteString("\tfake\t\n")
			newline = true
		}
		afterCopy[key] = "file:0644:" + b.String()
	}
	AssertReadOnly(t, beforeCopy, afterCopy, target)
}

func copySnapshot(s Snapshot) Snapshot {
	copied := make(Snapshot, len(s))
	for key, value := range s {
		copied[key] = value
	}
	return copied
}

func repoRemoteTrackingGitPath(commonDir, path, prefixDir string) (string, bool) {
	base := filepath.Clean(filepath.Join(commonDir, filepath.FromSlash(prefixDir)))
	rel, err := filepath.Rel(base, filepath.Clean(path))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", false
	}
	branch := filepath.ToSlash(rel)
	if branch == "" || branch == "HEAD" {
		return "", false
	}
	return branch, true
}

func addReflogRoots(content string, add func(string)) {
	for _, line := range strings.Split(content, "\n") {
		if line == "" {
			continue
		}
		beforeTab, _, _ := strings.Cut(line, "\t")
		fields := strings.Fields(beforeTab)
		if len(fields) >= 2 {
			add(fields[0])
			add(fields[1])
		}
	}
}

func (e *Env) cloneDiffTB(root string) *repoDiffTB {
	return &repoDiffTB{TB: &repoCloneTB{TB: e.t, root: root}}
}

func (e *Env) refreshClone(clone *repoClone) {
	if _, err := os.Stat(clone.root); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			e.setCloneBaseline(clone, nil, false, true)
			return
		}
		e.t.Errorf("sandbox: stat clone %s: %v", clone.root, err)
		return
	}
	current, openable, errs := e.captureSnapshot(clone.root)
	if len(errs) > 0 {
		e.t.Errorf("sandbox: snapshot clone %s: %s", clone.root, strings.Join(errs, "; "))
		return
	}
	e.setCloneBaseline(clone, current, !openable, false)
}

func (e *Env) checkClones() {
	e.repoStore.mu.Lock()
	clones := append([]*repoClone(nil), e.repoStore.clones...)
	e.repoStore.mu.Unlock()
	for _, clone := range clones {
		e.checkClone(clone)
	}
}

func (e *Env) checkClone(clone *repoClone) {
	if _, err := os.Stat(clone.root); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		e.t.Errorf("sandbox: stat clone %s: %v", clone.root, err)
		return
	}
	base, baseUnopenable, gone := e.cloneBaseline(clone)
	current, currentOpenable, errs := e.captureSnapshot(clone.root)
	if len(errs) > 0 {
		e.t.Errorf("sandbox: snapshot clone %s: %s", clone.root, strings.Join(errs, "; "))
		return
	}
	switch {
	case gone || base == nil:
		e.t.Errorf("sandbox: clone %s reappeared after being removed", clone.root)
	case !baseUnopenable && currentOpenable, baseUnopenable && !currentOpenable:
		assertCloneReadOnly(&repoCloneTB{TB: e.t, root: clone.root}, base, current, repoMainBranch, clone)
	case baseUnopenable && currentOpenable:
		e.t.Errorf("sandbox: clone %s was unopenable at baseline and is now a git repository", clone.root)
	case !baseUnopenable && !currentOpenable:
		e.t.Errorf("sandbox: clone %s was a git repository at baseline and is now unopenable", clone.root)
	}
}

func (e *Env) findClone(dir string) *repoClone {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil
	}
	abs = filepath.Clean(abs)
	absCanon := sandboxCanonicalPath(abs)
	type candidate struct {
		clone     *repoClone
		root      string
		commonDir string
		worktrees []string
	}
	e.repoStore.mu.Lock()
	candidates := make([]candidate, 0, len(e.repoStore.clones))
	for _, clone := range e.repoStore.clones {
		candidates = append(candidates, candidate{
			clone:     clone,
			root:      clone.root,
			commonDir: clone.commonDir,
			worktrees: repoWorktreePaths(clone.base),
		})
	}
	e.repoStore.mu.Unlock()
	for _, c := range candidates {
		if sandboxPathWithin(absCanon, sandboxCanonicalPath(c.root)) {
			return c.clone
		}
		for _, wt := range c.worktrees {
			if sandboxPathWithin(absCanon, sandboxCanonicalPath(wt)) {
				return c.clone
			}
		}
	}
	common, err := repoCommonDir(e.gitBin(), abs)
	if err != nil {
		return nil
	}
	commonCanon := sandboxCanonicalPath(common)
	for _, c := range candidates {
		if commonCanon == sandboxCanonicalPath(c.commonDir) {
			return c.clone
		}
	}
	return nil
}

func repoWorktreePaths(base Snapshot) []string {
	var paths []string
	for key := range base {
		if snapshotKeyKind(key) != snapshotKeyWorktree {
			continue
		}
		path, ok := strings.CutPrefix(key, snapshotKeyWorktree+snapshotKeySep)
		if ok && path != "" {
			paths = append(paths, filepath.Clean(path))
		}
	}
	return paths
}

func (e *Env) recordUnrecordedClone(owner *Repo, dir string) {
	common, err := repoCommonDir(e.gitBin(), dir)
	if err != nil {
		return
	}
	common = sandboxCanonicalPath(common)
	if e.isBareRemote(common) {
		return
	}
	root, err := repoRootForCommon(e.gitBin(), common, dir)
	if err != nil {
		return
	}
	root = e.displayPath(root)
	if e.isBareRemote(root) {
		return
	}
	e.repoStore.mu.Lock()
	var existing *repoClone
	existingDepth := 0
	for _, clone := range e.repoStore.clones {
		if sandboxCanonicalPath(clone.root) == sandboxCanonicalPath(root) || sandboxCanonicalPath(clone.commonDir) == common {
			existing = clone
			existingDepth = clone.editDepth
			break
		}
	}
	e.repoStore.mu.Unlock()
	if existing != nil {
		if existingDepth == 0 {
			e.refreshClone(existing)
		}
		return
	}
	if err := repoDisableAutoMaintenance(filepath.Join(common, "config")); err != nil {
		e.t.Fatalf("sandbox: disable auto maintenance in %s: %v", root, err)
	}
	snap, openable, errs := e.captureSnapshot(root)
	if len(errs) > 0 {
		e.t.Errorf("sandbox: snapshot repository %s: %s", root, strings.Join(errs, "; "))
		return
	}
	if !openable {
		e.t.Errorf("sandbox: snapshot repository %s: not openable as a git repository", root)
		return
	}
	record := &repoClone{
		owner:     owner,
		root:      root,
		commonDir: common,
		base:      snap,
	}
	e.repoStore.mu.Lock()
	for _, clone := range e.repoStore.clones {
		if sandboxCanonicalPath(clone.root) == sandboxCanonicalPath(root) || sandboxCanonicalPath(clone.commonDir) == common {
			e.repoStore.mu.Unlock()
			return
		}
	}
	e.repoStore.clones = append(e.repoStore.clones, record)
	e.repoStore.mu.Unlock()
}

func (e *Env) isBareRemote(path string) bool {
	path = sandboxCanonicalPath(path)
	for _, dir := range []string{e.bareDir, filepath.Join(e.root, "offline")} {
		base := sandboxCanonicalPath(dir)
		if path == base || strings.HasPrefix(path, base+string(os.PathSeparator)) {
			return true
		}
	}
	e.repoStore.mu.Lock()
	defer e.repoStore.mu.Unlock()
	for _, r := range e.repoStore.repos {
		if r == nil {
			continue
		}
		if path == sandboxCanonicalPath(r.barePath) || path == sandboxCanonicalPath(r.hiddenBarePath) {
			return true
		}
	}
	return false
}

func repoRootForCommon(gitPath, commonDir, dir string) (string, error) {
	out, stderr, err := snapshotExecGit(gitPath, dir, "", "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return "", fmt.Errorf("git worktree list in %s: %w\n%s", dir, err, strings.TrimSpace(stderr))
	}
	worktrees := snapshotParseWorktrees(out)
	if len(worktrees) == 0 || worktrees[0].path == "" {
		return "", fmt.Errorf("no worktrees listed for %s", dir)
	}
	first := worktrees[0]
	root := filepath.Clean(first.path)
	if !first.bare && sandboxCanonicalPath(root) == sandboxCanonicalPath(commonDir) {
		if real, err := repoWorktreeRoot(gitPath, dir); err == nil {
			root = real
		}
	}
	return root, nil
}

func repoWorktreeRoot(gitPath, dir string) (string, error) {
	out, stderr, err := snapshotExecGit(gitPath, dir, "", "rev-parse", "--path-format=absolute", "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("git rev-parse --show-toplevel in %s: %w\n%s", dir, err, strings.TrimSpace(stderr))
	}
	path := strings.TrimSpace(out)
	if path == "" {
		return "", fmt.Errorf("empty worktree root for %s", dir)
	}
	return filepath.Clean(path), nil
}

func sandboxPathWithin(path, base string) bool {
	return path == base || strings.HasPrefix(path, base+string(os.PathSeparator))
}

func (e *Env) displayPath(path string) string {
	canonical := sandboxCanonicalPath(path)
	canonRoot := sandboxCanonicalPath(e.root)
	rel, err := filepath.Rel(canonRoot, canonical)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return canonical
	}
	candidate := filepath.Clean(filepath.Join(e.root, rel))
	if sandboxCanonicalPath(candidate) == canonical {
		return candidate
	}
	return canonical
}

func (e *Env) captureSnapshot(dir string) (Snapshot, bool, []string) {
	e.repoStore.snapMu.Lock()
	snap, errs := takeSnapshotSafely(dir, e.gitBin())
	e.repoStore.snapMu.Unlock()
	if len(errs) == 0 {
		return snap, true, nil
	}
	if _, err := repoCommonDir(e.gitBin(), dir); err != nil {
		dirSnap, dirErrs := takeDirectorySnapshotSafely(dir)
		return dirSnap, false, dirErrs
	}
	return nil, true, errs
}

type repoTakeTB struct {
	testing.TB
	mu       sync.Mutex
	messages []string
	failed   bool
}

func (r *repoTakeTB) record(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failed = true
	r.messages = append(r.messages, fmt.Sprintf(format, args...))
}

func (r *repoTakeTB) Helper() {}

func (r *repoTakeTB) Error(args ...any) {
	r.record("%s", fmt.Sprint(args...))
}

func (r *repoTakeTB) Errorf(format string, args ...any) {
	r.record(format, args...)
}

func (r *repoTakeTB) Fatal(args ...any) {
	r.record("%s", fmt.Sprint(args...))
	runtime.Goexit()
}

func (r *repoTakeTB) Fatalf(format string, args ...any) {
	r.record(format, args...)
	runtime.Goexit()
}

func (r *repoTakeTB) Fail() {
	r.record("Fail called")
}

func (r *repoTakeTB) FailNow() {
	r.record("FailNow called")
	runtime.Goexit()
}

func (r *repoTakeTB) didFail() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.failed
}

func (r *repoTakeTB) failureMessages() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.messages...)
}

func takeSnapshotSafely(dir, gitPath string) (Snapshot, []string) {
	rec := &repoTakeTB{}
	var snap Snapshot
	done := make(chan struct{})
	go func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				rec.record("panic: %v", recovered)
			}
			close(done)
		}()
		snap = takeSnapshotWithGit(rec, dir, gitPath)
	}()
	<-done
	if rec.didFail() {
		return nil, rec.failureMessages()
	}
	return snap, nil
}

func takeDirectorySnapshotSafely(dir string) (Snapshot, []string) {
	rec := &repoTakeTB{}
	var snap Snapshot
	done := make(chan struct{})
	go func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				rec.record("panic: %v", recovered)
			}
			close(done)
		}()
		snap = make(Snapshot)
		root := filepath.Clean(dir)
		snap[snapshotKeyID(snapshotKeyWorktree, root)] = "present"
		snapshotAddDirectoryFiles(rec, snap, root)
	}()
	<-done
	if rec.didFail() {
		return nil, rec.failureMessages()
	}
	return snap, nil
}

func repoAppendRemoteOrigin(configPath, url string) error {
	file, err := os.OpenFile(configPath, os.O_APPEND|os.O_WRONLY, 0o600) //nolint:gosec // Writes a test repository's git config.
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(file, "[remote \"origin\"]\n\turl = %s\n\tfetch = +refs/heads/*:refs/remotes/origin/*\n", url); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

func repoDisableAutoMaintenance(configPath string) error {
	file, err := os.OpenFile(configPath, os.O_APPEND|os.O_WRONLY, 0o600) //nolint:gosec // Writes a test repository's git config.
	if err != nil {
		return err
	}
	if _, err := fmt.Fprint(file, "[maintenance]\n\tauto = false\n[gc]\n\tauto = 0\n"); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

func (r *Repo) makeCloneRecord(root string) *repoClone {
	abs, err := filepath.Abs(root)
	if err != nil {
		r.env.t.Fatalf("sandbox.Repo: resolve %s: %v", root, err)
	}
	root = filepath.Clean(abs)
	common := filepath.Join(sandboxCanonicalPath(root), ".git")
	if info, err := os.Stat(common); err != nil || !info.IsDir() {
		common, err = repoCommonDir(r.env.gitBin(), root)
		if err != nil {
			r.env.t.Fatalf("sandbox.Repo: common dir of %s: %v", root, err)
		}
	}
	common = sandboxCanonicalPath(common)
	snap, openable, errs := r.env.captureSnapshot(root)
	if len(errs) > 0 {
		r.env.t.Fatalf("sandbox.Repo: snapshot %s: %s", root, strings.Join(errs, "; "))
	}
	if !openable {
		r.env.t.Fatalf("sandbox.Repo: snapshot %s: not openable as a git repository", root)
	}
	return &repoClone{
		owner:     r,
		root:      root,
		commonDir: common,
		base:      snap,
	}
}

func (r *Repo) cloneRecordsForSelf() []*repoClone {
	r.env.repoStore.mu.Lock()
	defer r.env.repoStore.mu.Unlock()
	var clones []*repoClone
	for _, clone := range r.env.repoStore.clones {
		if clone.owner == r {
			clones = append(clones, clone)
		}
	}
	return clones
}

func (r *Repo) resolveCommit(rev string) (string, string) {
	date := repoDate(r.seq)
	type resolved struct {
		root   string
		commit string
	}
	var found []resolved
	for _, clone := range r.cloneRecordsForSelf() {
		if _, err := os.Stat(clone.root); err != nil {
			continue
		}
		out, _, err := r.execGit(clone.root, date, "rev-parse", "--verify", "--quiet", rev+"^{commit}")
		if err != nil {
			continue
		}
		commit := strings.TrimSpace(out)
		if commit == "" {
			continue
		}
		found = append(found, resolved{root: clone.root, commit: commit})
	}
	if len(found) > 0 {
		distinct := false
		for _, candidate := range found[1:] {
			if candidate.commit != found[0].commit {
				distinct = true
				break
			}
		}
		if distinct {
			parts := make([]string, 0, len(found))
			for _, candidate := range found {
				parts = append(parts, fmt.Sprintf("%s=%s", candidate.root, candidate.commit))
			}
			r.env.t.Fatalf("sandbox.Repo: %q resolves to different commits in clones: %s", rev, strings.Join(parts, ", "))
			return "", ""
		}
		return found[0].commit, found[0].root
	}
	out, _, err := r.execGitBare(date, "rev-parse", "--verify", "--quiet", rev+"^{commit}")
	if err == nil {
		if commit := strings.TrimSpace(out); commit != "" {
			return commit, ""
		}
	}
	r.env.t.Fatalf("sandbox.Repo: cannot resolve %q in any clone", rev)
	return "", ""
}

func (r *Repo) fetchIntoBare(source, commit, date string) {
	if source == "" || r.bareHasCommit(commit, date) {
		return
	}
	out, stderr, err := r.execGit(source, date, "for-each-ref", "--format=%(refname)", "--contains="+commit, "refs/heads", "refs/tags")
	if err != nil {
		r.env.t.Fatalf("sandbox.Repo: list refs containing %s: %v", commit, repoGitErr([]string{"for-each-ref"}, source, err, stderr))
	}
	var refs []string
	for _, line := range strings.Split(out, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			refs = append(refs, line)
		}
	}
	var lastErr error
	for _, ref := range refs {
		_, fetchStderr, fetchErr := r.execGitBare(date, "fetch", "--no-write-fetch-head", "--no-tags", source, ref)
		if fetchErr == nil {
			if r.bareHasCommit(commit, date) {
				return
			}
			lastErr = fmt.Errorf("commit %s not present after fetching %s from %s", commit, ref, source)
			continue
		}
		lastErr = repoGitErr([]string{"fetch", source, ref}, r.barePath, fetchErr, fetchStderr)
	}
	_, fetchStderr, fetchErr := r.execGitBare(date, "fetch", "--no-write-fetch-head", "--no-tags", source, commit)
	if fetchErr == nil && r.bareHasCommit(commit, date) {
		return
	}
	if fetchErr != nil {
		lastErr = repoGitErr([]string{"fetch", source, commit}, r.barePath, fetchErr, fetchStderr)
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("commit %s not present in remote after fetch", commit)
	}
	r.env.t.Fatalf("sandbox.Repo: bring %s into the remote: %v", commit, lastErr)
}

func (r *Repo) bareHasCommit(commit, date string) bool {
	_, _, err := r.execGitBare(date, "cat-file", "-e", commit+"^{commit}")
	return err == nil
}

func (r *Repo) isAncestor(ancestor, descendant, date string) (bool, error) {
	_, stderr, err := r.execGitBare(date, "merge-base", "--is-ancestor", ancestor, descendant)
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false, nil
	}
	return false, repoGitErr([]string{"merge-base", "--is-ancestor", ancestor, descendant}, r.barePath, err, stderr)
}

func (r *Repo) refExists(dir, date, ref string) (bool, error) {
	args := []string{"show-ref", "--verify", "--quiet", ref}
	_, stderr, err := r.execGit(dir, date, args...)
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false, nil
	}
	return false, repoGitErr(args, dir, err, stderr)
}

// errRemoteUnavailable reports a remote operation attempted while Break keeps
// the bare remote out of place.
var errRemoteUnavailable = errors.New("sandbox.Repo: remote is unavailable until Break is called again")

func (r *Repo) requireRemote() {
	if r.broken {
		r.env.t.Fatalf("%v", errRemoteUnavailable)
	}
}

func (r *Repo) recordRemoteBranchHead(branch, sha string) {
	if branch == "" || branch == "HEAD" || !snapshotIsHexSHA(sha) || strings.Trim(sha, "0") == "" {
		return
	}
	r.historyMu.Lock()
	defer r.historyMu.Unlock()
	if r.remoteHeadHistory == nil {
		r.remoteHeadHistory = make(map[string]map[string]struct{})
	}
	heads := r.remoteHeadHistory[branch]
	if heads == nil {
		heads = make(map[string]struct{})
		r.remoteHeadHistory[branch] = heads
	}
	heads[sha] = struct{}{}
}

func (r *Repo) recordRemoteBranchHeads(heads map[string]string) {
	for branch, sha := range heads {
		r.recordRemoteBranchHead(branch, sha)
	}
}

func (r *Repo) remoteTrackingAllowance() *remoteTrackingAllowance {
	allowed := newRemoteTrackingAllowance()
	allowed.addBranch(repoMainBranch)
	r.historyMu.Lock()
	for branch, heads := range r.remoteHeadHistory {
		allowed.addBranch(branch)
		for sha := range heads {
			allowed.addHead(branch, sha)
		}
	}
	r.historyMu.Unlock()
	for _, dir := range []string{r.barePath, r.hiddenBarePath} {
		if _, err := os.Stat(dir); err != nil {
			continue
		}
		cmd := exec.Command(r.env.gitBin(), "--git-dir", dir, "for-each-ref", "--format=%(refname)%09%(objectname)", "refs/heads") //nolint:gosec // Reads a test repository.
		cmd.Env = repoGitEnv(repoDate(1))
		out, _, err := repoRunCmd(cmd)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(out, "\n") {
			line = strings.TrimSpace(line)
			ref, object, ok := strings.Cut(line, "\t")
			if !ok {
				continue
			}
			if branch, ok := strings.CutPrefix(ref, "refs/heads/"); ok && branch != "" {
				allowed.addHead(branch, object)
				r.recordRemoteBranchHead(branch, object)
			}
		}
	}
	return allowed
}

func (r *Repo) refreshHeads() {
	date := repoDate(r.seq)
	out, stderr, err := r.execGitBare(date, "for-each-ref", "--format=%(refname)%09%(objectname)", "refs/heads")
	if err != nil {
		r.env.t.Fatalf("sandbox.Repo: read remote heads: %v", repoGitErr([]string{"for-each-ref"}, r.barePath, err, stderr))
	}
	heads, err := repoParseHeads(out)
	if err != nil {
		r.env.t.Fatalf("sandbox.Repo: read remote heads: %v", err)
	}
	r.lastHeads = heads
	r.recordRemoteBranchHeads(heads)
}

func (e *Env) gitBin() string {
	if e.gitPath == "" {
		return "git"
	}
	if filepath.IsAbs(e.gitPath) {
		return e.gitPath
	}
	if abs, err := filepath.Abs(e.gitPath); err == nil {
		return abs
	}
	return e.gitPath
}

func (r *Repo) execGit(dir, date string, args ...string) (string, string, error) {
	cmd := exec.Command(r.env.gitBin(), append([]string{"-C", dir}, args...)...) //nolint:gosec // Runs git on a test repository.
	cmd.Env = repoGitEnv(date)
	return repoRunCmd(cmd)
}

func (r *Repo) execGitBare(date string, args ...string) (string, string, error) {
	cmd := exec.Command(r.env.gitBin(), append([]string{"--git-dir", r.barePath}, args...)...) //nolint:gosec // Runs git on a test repository.
	cmd.Env = repoGitEnv(date)
	return repoRunCmd(cmd)
}

func repoRunCmd(cmd *exec.Cmd) (string, string, error) {
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

func (r *Repo) mustGit(dir, date string, args ...string) string {
	out, stderr, err := r.execGit(dir, date, args...)
	if err != nil {
		r.env.t.Fatalf("sandbox.Repo: %v", repoGitErr(args, dir, err, stderr))
	}
	return strings.TrimSpace(out)
}

func (r *Repo) mustGitBare(date string, args ...string) string {
	out, stderr, err := r.execGitBare(date, args...)
	if err != nil {
		r.env.t.Fatalf("sandbox.Repo: %v", repoGitErr(args, r.barePath, err, stderr))
	}
	return strings.TrimSpace(out)
}

func repoGitErr(args []string, dir string, err error, stderr string) error {
	if s := strings.TrimSpace(stderr); s != "" {
		return fmt.Errorf("git %s in %s: %w\n%s", strings.Join(args, " "), dir, err, s)
	}
	return fmt.Errorf("git %s in %s: %w", strings.Join(args, " "), dir, err)
}

func repoCommonDir(gitPath, dir string) (string, error) {
	cmd := exec.Command(gitPath, "-C", dir, "rev-parse", "--path-format=absolute", "--git-common-dir") //nolint:gosec // Runs git on a test repository.
	cmd.Env = snapshotGitEnv()
	out, stderr, err := repoRunCmd(cmd)
	if err != nil {
		return "", fmt.Errorf("git common dir in %s: %w\n%s", dir, err, strings.TrimSpace(stderr))
	}
	path := strings.TrimSpace(out)
	if path == "" {
		return "", fmt.Errorf("empty git common dir in %s", dir)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.Clean(abs), nil
}

func (r *Repo) headCommit(dir, date string) string {
	return r.mustGit(dir, date, "rev-parse", "HEAD")
}

func repoDate(seq int) string {
	return time.Unix(repoStartUnix+int64(seq-1), 0).UTC().Format(time.RFC3339)
}

func repoOriginURLFor(project string) string {
	return repoOriginURL + project + ".git"
}

func repoParseHeads(out string) (map[string]string, error) {
	heads := make(map[string]string)
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			continue
		}
		ref, object, ok := strings.Cut(line, "\t")
		if !ok || !strings.HasPrefix(ref, "refs/heads/") {
			return nil, fmt.Errorf("malformed remote head %q", line)
		}
		heads[strings.TrimPrefix(ref, "refs/heads/")] = object
	}
	return heads, nil
}

func repoCopyHeads(heads map[string]string) map[string]string {
	copied := make(map[string]string, len(heads))
	for name, commit := range heads {
		copied[name] = commit
	}
	return copied
}

func repoGitEnv(date string) []string {
	kept := map[string]bool{
		"GIT_CONFIG_GLOBAL":       true,
		"GIT_CONFIG_NOSYSTEM":     true,
		"GIT_ALLOW_PROTOCOL":      true,
		"GIT_TEMPLATE_DIR":        true,
		"GIT_CEILING_DIRECTORIES": true,
	}
	env := make([]string, 0, len(os.Environ())+10)
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "GIT_") && !kept[name] {
			continue
		}
		env = append(env, entry)
	}
	return append(env,
		"GIT_AUTHOR_NAME="+envAuthorName,
		"GIT_AUTHOR_EMAIL="+envAuthorEmail,
		"GIT_COMMITTER_NAME="+envAuthorName,
		"GIT_COMMITTER_EMAIL="+envAuthorEmail,
		"GIT_AUTHOR_DATE="+date,
		"GIT_COMMITTER_DATE="+date,
		"GIT_EDITOR=true",
		"GIT_SEQUENCE_EDITOR=true",
		"GIT_TERMINAL_PROMPT=0",
		"LC_ALL=C",
		"LANG=C",
	)
}

type repoCloneTB struct {
	testing.TB
	root string
}

func (r *repoCloneTB) Errorf(format string, args ...any) {
	r.TB.Errorf("clone %s: %s", r.root, fmt.Sprintf(format, args...))
}

type repoDiffTB struct {
	testing.TB
	failed bool
}

func (r *repoDiffTB) Errorf(format string, args ...any) {
	r.failed = true
	r.TB.Errorf(format, args...)
}
