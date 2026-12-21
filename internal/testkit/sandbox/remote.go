package sandbox

import (
	"errors"
	"os/exec"
	"strings"
)

// RemoteHead returns the commit SHA of the branch ref in the bare remote and
// whether the branch exists. ref accepts a branch name or refs/heads/<branch>.
// While the remote is broken it returns the cached head recorded before Break.
// It is safe for concurrent use and does not touch clones or their snapshots.
func (r *Repo) RemoteHead(ref string) (sha string, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	full, branch, valid := remoteBranchRef(ref)
	if !valid {
		return "", false
	}
	if r.broken {
		cached, ok := r.lastHeads[branch]
		return cached, ok
	}
	date := repoDate(r.seq)
	out, _, err := r.execGitBare(date, "rev-parse", "--verify", "--quiet", full)
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			delete(r.lastHeads, branch)
		}
		return "", false
	}
	sha = strings.TrimSpace(out)
	if sha == "" {
		return "", false
	}
	if r.lastHeads == nil {
		r.lastHeads = make(map[string]string)
	}
	r.lastHeads[branch] = sha
	return sha, true
}

// RemoteCommitExists reports whether sha resolves to a commit in the bare
// remote. It is safe for concurrent use and does not touch clones or their
// snapshots.
func (r *Repo) RemoteCommitExists(sha string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.broken {
		return false
	}
	_, ok, err := r.lookupRemoteCommit(sha, repoDate(r.seq))
	return err == nil && ok
}

// CompareRemoteCommits reports how head relates to base in the bare remote:
// "identical", "ahead", "behind" or "diverged". base and head accept commits
// or refs known to the bare remote. found is false when base or head is
// missing or empty. An error is returned while the remote is broken or when
// git cannot inspect the remote. It is safe for concurrent use and does not
// touch clones or their snapshots.
func (r *Repo) CompareRemoteCommits(base, head string) (relation string, found bool, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.broken {
		return "", false, errRemoteUnavailable
	}
	date := repoDate(r.seq)
	baseSHA, baseOK, err := r.lookupRemoteCommit(base, date)
	if err != nil || !baseOK {
		return "", false, err
	}
	headSHA, headOK, err := r.lookupRemoteCommit(head, date)
	if err != nil || !headOK {
		return "", false, err
	}
	if baseSHA == headSHA {
		return "identical", true, nil
	}
	ahead, err := r.isAncestor(baseSHA, headSHA, date)
	if err != nil {
		return "", false, err
	}
	if ahead {
		return "ahead", true, nil
	}
	behind, err := r.isAncestor(headSHA, baseSHA, date)
	if err != nil {
		return "", false, err
	}
	if behind {
		return "behind", true, nil
	}
	return "diverged", true, nil
}

// remoteBranchRef normalizes ref into the full head ref and branch name. It
// accepts a branch name or refs/heads/<branch>.
func remoteBranchRef(ref string) (full, branch string, ok bool) {
	if ref == "" {
		return "", "", false
	}
	branch = strings.TrimPrefix(ref, "refs/heads/")
	if branch == "" {
		return "", "", false
	}
	return "refs/heads/" + branch, branch, true
}

func (r *Repo) lookupRemoteCommit(rev, date string) (string, bool, error) {
	rev = strings.TrimSpace(rev)
	if rev == "" {
		return "", false, nil
	}
	arg := rev + "^{commit}"
	out, stderr, err := r.execGitBare(date, "rev-parse", "--verify", "--quiet", arg)
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return "", false, nil
		}
		return "", false, repoGitErr([]string{"rev-parse", arg}, r.barePath, err, stderr)
	}
	sha := strings.TrimSpace(out)
	if sha == "" {
		return "", false, nil
	}
	return sha, true, nil
}
