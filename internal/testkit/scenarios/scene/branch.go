package scene

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/testkit"
)

func (u *Unit) repo() *testkit.SandboxRepo {
	return u.h.Repo(u.project)
}

func (u *Unit) workBranchName() string {
	if u.Issue > 0 {
		return fmt.Sprintf("feature/%d-unit", u.Issue)
	}
	return fmt.Sprintf("feature/unit-%s", u.ID)
}

func (u *Unit) startWorkBranch() (string, string, error) {
	repo := u.repo()
	u.h.Settle()
	if u.started && u.Branch != "" {
		cur, _ := currentBranch(repo, u.dir)
		if cur != u.Branch {
			if _, err := repo.Git(u.dir, "checkout", "-q", u.Branch); err != nil {
				return "", "", fmt.Errorf("checking out work branch %s: %w", u.Branch, err)
			}
		}
		head, err := branchHeadOf(repo, u.dir, u.Branch)
		if err != nil {
			return "", "", fmt.Errorf("reading work branch %s: %w", u.Branch, err)
		}
		return u.Branch, head, nil
	}

	if err := fetchTarget(repo, u.dir, u.target); err != nil {
		return "", "", err
	}
	base, err := remoteTargetHead(repo, u.target)
	if err != nil {
		return "", "", err
	}
	linked, err := isLinkedWorktree(repo, u.dir)
	if err != nil {
		return "", "", err
	}
	branchName := u.workBranchName()
	cur, _ := currentBranch(repo, u.dir)
	adopt := false
	if linked && cur != "" && cur != u.target {
		branchName = cur
		adopt = true
	}
	if !adopt && cur != branchName {
		exists, existsErr := localBranchExists(repo, u.dir, branchName)
		if existsErr != nil {
			return "", "", existsErr
		}
		if exists {
			if _, err := repo.Git(u.dir, "checkout", "-q", branchName); err != nil {
				return "", "", fmt.Errorf("checking out existing work branch %s: %w", branchName, err)
			}
		} else if _, err := repo.Git(u.dir, "checkout", "-q", "-b", branchName, base); err != nil {
			return "", "", fmt.Errorf("creating work branch %s from %s: %w", branchName, base, err)
		}
	}
	commit := repo.Commit(u.dir, map[string]string{
		fmt.Sprintf("unit-%s.txt", u.ID): "unit " + u.ID + "\n",
	})
	u.Branch = branchName
	u.started = true
	return branchName, commit, nil
}

func (u *Unit) branchHead() (string, error) {
	if u.Branch == "" {
		return "", nil
	}
	return branchHeadOf(u.repo(), u.dir, u.Branch)
}

func (u *Unit) buildSegment() (segment, tip, base string, err error) {
	if u.Branch == "" {
		return "", "", "", fmt.Errorf("boarding needs a work branch")
	}
	repo := u.repo()
	u.h.Settle()
	if fetchErr := fetchTarget(repo, u.dir, u.target); fetchErr != nil {
		return "", "", "", fetchErr
	}
	base, err = remoteTargetHead(repo, u.target)
	if err != nil {
		return "", "", "", err
	}
	workTip, err := branchHeadOf(repo, u.dir, u.Branch)
	if err != nil {
		return "", "", "", fmt.Errorf("reading work branch %s: %w", u.Branch, err)
	}
	u.Commit = workTip
	// Compute the starting commit at boarding time: the target may have moved
	// or the work branch been rebased since the unit started.
	startAt := ""
	if out, mbErr := repo.Git(u.dir, "merge-base", base, workTip); mbErr == nil {
		startAt = strings.TrimSpace(out)
	}
	if startAt == base {
		tip = workTip
	} else {
		if startAt == "" {
			return "", "", "", fmt.Errorf("finding the merge base of %s and %s", base, u.Branch)
		}
		tip, err = u.replaySegmentCommits(repo, base, startAt, workTip)
		if err != nil {
			return "", "", "", err
		}
	}

	segment, err = u.newSegmentName(repo)
	if err != nil {
		return "", "", "", err
	}
	if _, err := repo.Git(u.dir, "branch", "-f", segment, tip); err != nil {
		return "", "", "", fmt.Errorf("creating merge segment branch %s: %w", segment, err)
	}
	repo.Push(u.dir, segment)
	return segment, tip, base, nil
}

// replaySegmentCommits cherry-picks each unit commit in startAt..workTip onto
// base in a temporary worktree, in order, and returns the replayed tip. It
// leaves the work branch, worktree and base untouched.
func (u *Unit) replaySegmentCommits(repo *testkit.SandboxRepo, base, startAt, workTip string) (string, error) {
	out, err := repo.Git(u.dir, "rev-list", "--reverse", startAt+".."+workTip)
	if err != nil {
		return "", fmt.Errorf("listing unit commits %s..%s: %w", startAt, workTip, err)
	}
	commits := strings.Fields(out)
	if len(commits) == 0 {
		return base, nil
	}
	tempRoot, err := os.MkdirTemp("", "devflow-scene-segment-")
	if err != nil {
		return "", fmt.Errorf("creating a temporary directory for replay: %w", err)
	}
	defer func() { _ = os.RemoveAll(tempRoot) }()
	worktree := filepath.Join(tempRoot, "worktree")
	if _, addErr := repo.Git(u.dir, "worktree", "add", "-q", "--detach", worktree, base); addErr != nil {
		return "", fmt.Errorf("checking out %s to replay unit commits: %w", base, addErr)
	}
	cleanup := func() error {
		if _, removeErr := repo.Git(u.dir, "worktree", "remove", worktree); removeErr != nil {
			return fmt.Errorf("removing the temporary replay worktree: %w", removeErr)
		}
		return nil
	}
	args := append([]string{"cherry-pick"}, commits...)
	if _, pickErr := repo.Git(worktree, args...); pickErr != nil {
		// Abort a conflicted cherry-pick so the worktree is clean for plain
		// removal instead of forcing its deletion.
		_, _ = repo.Git(worktree, "cherry-pick", "--abort")
		if cleanupErr := cleanup(); cleanupErr != nil {
			return "", fmt.Errorf("replaying unit commits onto %s: %w (cleanup: %w)", base, pickErr, cleanupErr)
		}
		return "", fmt.Errorf("replaying unit commits onto %s: %w", base, pickErr)
	}
	tipOut, err := repo.Git(worktree, "rev-parse", "HEAD")
	if err != nil {
		if cleanupErr := cleanup(); cleanupErr != nil {
			return "", fmt.Errorf("reading the replayed tip: %w (cleanup: %w)", err, cleanupErr)
		}
		return "", fmt.Errorf("reading the replayed tip: %w", err)
	}
	tip := strings.TrimSpace(tipOut)
	if err := cleanup(); err != nil {
		return "", err
	}
	return tip, nil
}

func (u *Unit) newSegmentName(repo *testkit.SandboxRepo) (string, error) {
	heads := repo.RemoteHeads()
	now := u.h.Clock().Now().UTC()
	for i := 0; i < 3600; i++ {
		name := "train/" + u.target + "/" + now.Add(time.Duration(i)*time.Second).Format("20060102T150405")
		if _, ok := heads[name]; ok {
			continue
		}
		if u.segmentNameUsed(name) {
			continue
		}
		exists, err := localBranchExists(repo, u.dir, name)
		if err != nil {
			return "", err
		}
		if exists {
			continue
		}
		return name, nil
	}
	return "", fmt.Errorf("no free merge segment branch name")
}

func (u *Unit) landSegment() error {
	if u.Segment == "" || u.Tip == "" {
		return fmt.Errorf("landing needs a boarded merge segment")
	}
	repo := u.repo()
	u.h.Settle()
	if err := fetchTarget(repo, u.dir, u.target); err != nil {
		return err
	}
	targetHead, err := remoteTargetHead(repo, u.target)
	if err != nil {
		return err
	}
	already, err := isAncestor(repo, u.dir, u.Tip, targetHead)
	if err != nil {
		return err
	}
	if !already {
		repo.Land(u.Segment)
	}
	ext := testkit.Resolve[external.Service](u.h)
	if refreshErr := ext.Refresh(context.Background(), u.projectID); refreshErr != nil {
		return fmt.Errorf("observing after landing: %w", refreshErr)
	}
	u.h.Settle()
	led := testkit.Resolve[ledger.Service](u.h)
	var item ledger.Item
	err = dbtx.Read(context.Background(), u.h.DB(), func(tx *gorm.DB) error {
		var getErr error
		item, getErr = led.Get(tx, u.itemID)
		return getErr
	})
	if err != nil {
		return fmt.Errorf("reading the unit after landing: %w", err)
	}
	if item.Status != ledger.EventLanded {
		return fmt.Errorf("the service did not record landing; status is %s", item.Status)
	}
	return nil
}

func (u *Unit) segmentNameUsed(name string) bool {
	if u.Segment == name {
		return true
	}
	for _, used := range u.usedSegments {
		if used == name {
			return true
		}
	}
	return false
}

// retireSegments deletes every merge segment branch this unit created earlier
// and clears the current segment fields. Re-boarding and unboarding use it so
// abandoned segments do not stay on the clone or the remote.
func (u *Unit) retireSegments() error {
	branches := make([]string, 0, len(u.segments)+1)
	seen := make(map[string]bool, len(u.segments)+1)
	add := func(name string) {
		if name == "" || seen[name] {
			return
		}
		seen[name] = true
		branches = append(branches, name)
	}
	for _, name := range u.segments {
		add(name)
	}
	add(u.Segment)
	if len(branches) == 0 {
		return nil
	}
	if err := u.deleteBranches(branches, false); err != nil {
		return err
	}
	u.Segment, u.Tip, u.Base = "", "", ""
	u.segments = nil
	return nil
}

func (u *Unit) cleanupAfterEnd() error {
	branches := make([]string, 0, len(u.segments)+2)
	seen := make(map[string]bool, len(u.segments)+2)
	add := func(name string) {
		if name == "" || seen[name] {
			return
		}
		seen[name] = true
		branches = append(branches, name)
	}
	for _, name := range u.segments {
		add(name)
	}
	add(u.Segment)
	add(u.Branch)
	if len(branches) == 0 {
		return nil
	}
	if err := u.deleteBranches(branches, true); err != nil {
		return err
	}
	u.segments = nil
	return nil
}

func (u *Unit) deleteBranches(branches []string, removeWorktree bool) error {
	repo := u.repo()
	u.h.Settle()
	if err := fetchTarget(repo, u.dir, u.target); err != nil {
		return err
	}
	mainPath, linked, err := repoMainPath(repo, u.dir)
	if err != nil {
		return err
	}
	dir := u.dir
	if linked {
		if removeWorktree {
			if _, err := repo.Git(mainPath, "worktree", "remove", u.dir); err != nil {
				return fmt.Errorf("removing worktree %s: %w", u.dir, err)
			}
		}
		dir = mainPath
	}
	heads := repo.RemoteHeads()
	for _, branch := range branches {
		if branch == "" {
			continue
		}
		if _, ok := heads[branch]; !ok {
			continue
		}
		if _, err := repo.Git(dir, "push", "-q", "origin", "--delete", branch); err != nil {
			return fmt.Errorf("deleting remote branch %s: %w", branch, err)
		}
	}
	targetRef := "origin/" + u.target
	for _, branch := range branches {
		if branch == "" {
			continue
		}
		exists, err := localBranchExists(repo, dir, branch)
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		cur, _ := currentBranch(repo, dir)
		if cur == branch {
			if _, err := repo.Git(dir, "checkout", "-q", u.target); err != nil {
				if _, detachErr := repo.Git(dir, "checkout", "-q", "--detach"); detachErr != nil {
					return fmt.Errorf("leaving branch %s before deleting it: %w", branch, err)
				}
			}
		}
		if err := u.deleteLocalBranch(repo, dir, targetRef, branch); err != nil {
			return err
		}
	}
	return nil
}

func (u *Unit) deleteLocalBranch(repo *testkit.SandboxRepo, dir, targetRef, branch string) error {
	_, delErr := repo.Git(dir, "branch", "-d", branch)
	if delErr == nil {
		return nil
	}
	cherryOut, cherryErr := repo.Git(dir, "cherry", targetRef, branch)
	if cherryErr != nil {
		return fmt.Errorf("checking unlanded commits on local branch %s: %w", branch, cherryErr)
	}
	unlanded := false
	for _, line := range strings.Split(cherryOut, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "+") {
			unlanded = true
			break
		}
	}
	if unlanded && !u.discardUnlanded {
		return fmt.Errorf("deleting local branch %s would discard commits not on %s; set Options.DiscardUnlanded to allow it: %w", branch, u.target, delErr)
	}
	if _, err := repo.Git(dir, "branch", "-D", branch); err != nil {
		return fmt.Errorf("deleting local branch %s: %w", branch, err)
	}
	return nil
}

func fetchTarget(repo *testkit.SandboxRepo, dir, target string) error {
	_, err := repo.Git(dir, "fetch", "--no-write-fetch-head", "-q", "origin",
		"+refs/heads/"+target+":refs/remotes/origin/"+target)
	if err != nil {
		return fmt.Errorf("fetching target branch %s: %w", target, err)
	}
	return nil
}

func remoteTargetHead(repo *testkit.SandboxRepo, target string) (string, error) {
	heads := repo.RemoteHeads()
	head := heads[target]
	if head == "" {
		return "", fmt.Errorf("target branch %q has no remote head", target)
	}
	return head, nil
}

func currentBranch(repo *testkit.SandboxRepo, dir string) (string, error) {
	out, err := repo.Git(dir, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func branchHeadOf(repo *testkit.SandboxRepo, dir, branch string) (string, error) {
	out, err := repo.Git(dir, "rev-parse", "--verify", "refs/heads/"+branch)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func localBranchExists(repo *testkit.SandboxRepo, dir, branch string) (bool, error) {
	out, err := repo.Git(dir, "branch", "--list", branch)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) != "", nil
}

func isAncestor(repo *testkit.SandboxRepo, dir, ancestor, descendant string) (bool, error) {
	out, err := repo.Git(dir, "merge-base", ancestor, descendant)
	if err != nil {
		return false, nil
	}
	return strings.TrimSpace(out) == ancestor, nil
}

func isLinkedWorktree(repo *testkit.SandboxRepo, dir string) (bool, error) {
	_, linked, err := repoMainPath(repo, dir)
	return linked, err
}

func repoMainPath(repo *testkit.SandboxRepo, dir string) (string, bool, error) {
	out, err := repo.Git(dir, "worktree", "list", "--porcelain")
	if err != nil {
		return "", false, fmt.Errorf("listing worktrees of %s: %w", dir, err)
	}
	var mainPath string
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "worktree ") {
			mainPath = strings.TrimSpace(strings.TrimPrefix(line, "worktree "))
			break
		}
	}
	if mainPath == "" {
		return "", false, fmt.Errorf("listing worktrees of %s returned no main worktree", dir)
	}
	return mainPath, !samePath(mainPath, dir), nil
}

func samePath(a, b string) bool {
	cleanA := filepath.Clean(a)
	cleanB := filepath.Clean(b)
	if resolved, err := filepath.EvalSymlinks(cleanA); err == nil {
		cleanA = resolved
	}
	if resolved, err := filepath.EvalSymlinks(cleanB); err == nil {
		cleanB = resolved
	}
	return cleanA == cleanB
}
