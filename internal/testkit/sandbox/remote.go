package sandbox

import (
	"errors"
	"os/exec"
	"strings"
)

// RemoteHead returns the commit SHA of the branch ref in the bare remote and
// whether the branch exists. ref accepts a branch name or refs/heads/<branch>
// and must be a valid branch ref, not a revision expression. While the remote
// is broken it returns the cached head recorded before Break. It is safe for
// concurrent use and does not touch clones or their snapshots.
func (r *Repo) RemoteHead(ref string) (sha string, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	date := repoDate(r.seq)
	full, branch, valid := r.remoteRefName(ref, date)
	if !valid {
		return "", false
	}
	if r.broken {
		cached, ok := r.lastHeads[branch]
		return cached, ok
	}
	sha, found, err := r.lookupExactBranchRef(full, date)
	if err != nil {
		return "", false
	}
	if !found {
		delete(r.lastHeads, branch)
		return "", false
	}
	if r.lastHeads == nil {
		r.lastHeads = make(map[string]string)
	}
	r.lastHeads[branch] = sha
	r.recordRemoteBranchHead(branch, sha)
	return sha, true
}

// RemoteCommitExists reports whether sha is a commit ID present in the bare
// remote. It is safe for concurrent use and does not touch clones or their
// snapshots.
func (r *Repo) RemoteCommitExists(sha string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.broken {
		return false
	}
	sha = strings.TrimSpace(sha)
	if !validRemoteCommitArg(sha) {
		return false
	}
	_, ok, err := r.lookupExactCommitID(sha, repoDate(r.seq))
	return err == nil && ok
}

// CompareRemoteCommits reports how head relates to base in the bare remote:
// "identical", "ahead", "behind" or "diverged". base and head accept a valid
// branch ref (branch name or refs/heads/<branch>) or a full commit ID known to
// the bare remote; revision expressions are rejected. found is false when base
// or head is missing, empty or invalid. An error is returned while the remote
// is broken or when git cannot inspect the remote. It is safe for concurrent
// use and does not touch clones or their snapshots.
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
// accepts a branch name or refs/heads/<branch>. Callers validate the resulting
// ref format before asking git to resolve it.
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

// validRemoteCommitArg reports whether sha is a full hexadecimal commit ID.
// Branch names and revision expressions are not commit IDs.
func validRemoteCommitArg(sha string) bool {
	if len(sha) != 40 && len(sha) != 64 {
		return false
	}
	for i := 0; i < len(sha); i++ {
		c := sha[i]
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f', c >= 'A' && c <= 'F':
		default:
			return false
		}
	}
	return true
}

func (r *Repo) lookupRemoteCommit(rev, date string) (string, bool, error) {
	rev = strings.TrimSpace(rev)
	if rev == "" {
		return "", false, nil
	}
	if validRemoteCommitArg(rev) {
		return r.lookupExactCommitID(rev, date)
	}
	full, _, ok := r.remoteRefName(rev, date)
	if !ok {
		return "", false, nil
	}
	return r.lookupExactBranchRef(full, date)
}

func (r *Repo) lookupExactBranchRef(full, date string) (string, bool, error) {
	existsArgs := []string{"show-ref", "--verify", "--quiet", full}
	_, stderr, err := r.execGitBare(date, existsArgs...)
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return "", false, nil
		}
		return "", false, repoGitErr(existsArgs, r.barePath, err, stderr)
	}
	args := []string{"rev-parse", "--verify", "--quiet", "--end-of-options", full + "^{commit}"}
	out, stderr, err := r.execGitBare(date, args...)
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return "", false, nil
		}
		return "", false, repoGitErr(args, r.barePath, err, stderr)
	}
	sha := strings.TrimSpace(out)
	if sha == "" {
		return "", false, nil
	}
	return sha, true, nil
}

func (r *Repo) lookupExactCommitID(sha, date string) (string, bool, error) {
	arg := sha + "^{commit}"
	args := []string{"rev-parse", "--verify", "--quiet", "--end-of-options", arg}
	out, stderr, err := r.execGitBare(date, args...)
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return "", false, nil
		}
		return "", false, repoGitErr(args, r.barePath, err, stderr)
	}
	commit := strings.TrimSpace(out)
	if commit == "" || !strings.EqualFold(commit, sha) {
		return "", false, nil
	}
	return commit, true, nil
}
