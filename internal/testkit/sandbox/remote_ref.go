package sandbox

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

type refUpdateErrorKind int

const (
	refUpdateNotFastForward refUpdateErrorKind = iota + 1
	refUpdateNotFound
	refUpdateFailed
)

// RefUpdateError reports why a remote ref update or deletion failed.
// It satisfies fakegithub.RefUpdateFailure structurally.
type RefUpdateError struct {
	ref     string
	current string
	sha     string
	kind    refUpdateErrorKind
	detail  string
}

// Error returns a description of the failed remote ref operation.
func (e *RefUpdateError) Error() string {
	if e == nil {
		return "<nil>"
	}
	switch e.kind {
	case refUpdateNotFastForward:
		return fmt.Sprintf("sandbox.Repo: remote ref %s cannot fast-forward from %s to %s", e.ref, e.current, e.sha)
	case refUpdateNotFound:
		if e.detail == "" {
			return fmt.Sprintf("sandbox.Repo: remote ref %s not found", e.ref)
		}
		return fmt.Sprintf("sandbox.Repo: remote ref %s not found: %s", e.ref, e.detail)
	default:
		if e.detail == "" {
			return fmt.Sprintf("sandbox.Repo: remote ref %s update failed", e.ref)
		}
		return fmt.Sprintf("sandbox.Repo: remote ref %s update failed: %s", e.ref, e.detail)
	}
}

// IsNotFastForward reports whether the update would discard commits from the remote branch.
func (e *RefUpdateError) IsNotFastForward() bool {
	return e != nil && e.kind == refUpdateNotFastForward
}

// IsRefNotFound reports whether the remote branch or commit does not exist.
func (e *RefUpdateError) IsRefNotFound() bool {
	return e != nil && e.kind == refUpdateNotFound
}

// UpdateRemoteRef fast-forwards the branch ref in the bare remote to sha. ref
// accepts a branch name or refs/heads/<branch>. A missing branch or commit
// returns a *RefUpdateError with IsRefNotFound, a non-fast-forward update one
// with IsNotFastForward, and other failures one with neither classification.
// It is safe for concurrent use; clones and their snapshots are not touched.
// While the remote is broken it returns an error without changing state.
func (r *Repo) UpdateRemoteRef(ref, sha string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	date := repoDate(r.seq)
	full, branch, ok := r.remoteRefName(ref, date)
	if !ok {
		return &RefUpdateError{ref: full, sha: sha, kind: refUpdateFailed, detail: remoteRefErrorDetail(ref)}
	}
	sha = strings.TrimSpace(sha)
	if r.broken {
		return &RefUpdateError{ref: full, sha: sha, kind: refUpdateFailed, detail: errRemoteUnavailable.Error()}
	}
	current, ok, err := r.resolveRemoteCommit(full, date)
	if err != nil {
		return &RefUpdateError{ref: full, sha: sha, kind: refUpdateFailed, detail: err.Error()}
	}
	if !ok {
		return &RefUpdateError{ref: full, sha: sha, kind: refUpdateNotFound, detail: "branch does not exist"}
	}
	if sha != "" && !validRemoteCommitArg(sha) {
		return &RefUpdateError{ref: full, current: current, sha: sha, kind: refUpdateFailed, detail: "invalid commit"}
	}
	target, found, err := r.resolveRemoteCommit(sha, date)
	if err != nil {
		return &RefUpdateError{ref: full, current: current, sha: sha, kind: refUpdateFailed, detail: err.Error()}
	}
	if !found {
		target, found, err = r.fetchRemoteCommitFromProject(sha, date)
		if err != nil {
			return &RefUpdateError{ref: full, current: current, sha: sha, kind: refUpdateFailed, detail: err.Error()}
		}
	}
	if !found {
		return &RefUpdateError{
			ref: full, current: current, sha: sha, kind: refUpdateNotFound,
			detail: fmt.Sprintf("commit %s does not exist", sha),
		}
	}
	if target == current {
		r.recordRemoteHead(branch, current, date)
		return nil
	}
	ff, err := r.isAncestor(current, target, date)
	if err != nil {
		return &RefUpdateError{ref: full, current: current, sha: target, kind: refUpdateFailed, detail: err.Error()}
	}
	if !ff {
		return &RefUpdateError{ref: full, current: current, sha: target, kind: refUpdateNotFastForward}
	}
	args := []string{"update-ref", full, target, current}
	if _, stderr, err := r.execGitBare(date, args...); err != nil {
		return &RefUpdateError{
			ref: full, current: current, sha: target, kind: refUpdateFailed,
			detail: repoGitErr(args, r.barePath, err, stderr).Error(),
		}
	}
	r.recordRemoteHead(branch, target, date)
	return nil
}

// DeleteRemoteRef deletes the branch ref in the bare remote. ref accepts a
// branch name or refs/heads/<branch>. A missing branch returns a
// *RefUpdateError with IsRefNotFound; other failures return one with neither
// classification. It is safe for concurrent use; clones and their snapshots
// are not touched. While the remote is broken it returns an error without
// changing state.
func (r *Repo) DeleteRemoteRef(ref string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	date := repoDate(r.seq)
	full, branch, ok := r.remoteRefName(ref, date)
	if !ok {
		return &RefUpdateError{ref: full, kind: refUpdateFailed, detail: remoteRefErrorDetail(ref)}
	}
	if r.broken {
		return &RefUpdateError{ref: full, kind: refUpdateFailed, detail: errRemoteUnavailable.Error()}
	}
	current, found, err := r.resolveRemoteCommit(full, date)
	if err != nil {
		return &RefUpdateError{ref: full, kind: refUpdateFailed, detail: err.Error()}
	}
	if !found {
		return &RefUpdateError{ref: full, kind: refUpdateNotFound, detail: "branch does not exist"}
	}
	args := []string{"update-ref", "-d", full, current}
	if _, stderr, err := r.execGitBare(date, args...); err != nil {
		return &RefUpdateError{
			ref: full, current: current, kind: refUpdateFailed,
			detail: repoGitErr(args, r.barePath, err, stderr).Error(),
		}
	}
	r.forgetRemoteHead(branch, date)
	return nil
}

func (r *Repo) remoteRefName(ref, date string) (full, branch string, ok bool) {
	if ref == "" || ref == "refs/heads/" {
		return "", "", false
	}
	if strings.HasPrefix(ref, "refs/") && !strings.HasPrefix(ref, "refs/heads/") {
		return ref, "", false
	}
	full, branch, ok = remoteBranchRef(ref)
	if !ok || strings.HasPrefix(branch, "-") {
		return full, branch, false
	}
	if !r.validRemoteRefName(full, date) {
		return full, branch, false
	}
	return full, branch, true
}

func (r *Repo) validRemoteRefName(full, date string) bool {
	cmd := exec.Command(r.env.gitBin(), "check-ref-format", full) //nolint:gosec // Runs git on a test repository.
	cmd.Env = repoGitEnv(date)
	return cmd.Run() == nil
}

func remoteRefErrorDetail(ref string) string {
	if ref == "" || ref == "refs/heads/" {
		return "empty ref"
	}
	return "invalid ref"
}

func validRemoteCommitArg(sha string) bool {
	if strings.HasPrefix(sha, "-") {
		return false
	}
	for _, ch := range sha {
		if ch <= ' ' || ch == 0x7f {
			return false
		}
	}
	return true
}

func (r *Repo) resolveRemoteCommit(rev, date string) (string, bool, error) {
	rev = strings.TrimSpace(rev)
	if rev == "" {
		return "", false, nil
	}
	arg := rev + "^{commit}"
	out, stderr, err := r.execGitBare(date, "rev-parse", "--verify", "--quiet", "--end-of-options", arg)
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

func (r *Repo) fetchRemoteCommitFromProject(sha, date string) (string, bool, error) {
	sha = strings.TrimSpace(sha)
	if sha == "" {
		return "", false, nil
	}
	type candidate struct {
		root   string
		commit string
	}
	var candidates []candidate
	for _, clone := range r.cloneRecordsForSelf() {
		if _, err := os.Stat(clone.root); err != nil {
			continue
		}
		out, _, err := r.execGit(clone.root, date, "rev-parse", "--verify", "--quiet", "--end-of-options", sha+"^{commit}")
		if err != nil {
			continue
		}
		commit := strings.TrimSpace(out)
		if commit == "" {
			continue
		}
		for _, other := range candidates {
			if other.commit != commit {
				return "", false, fmt.Errorf("commit %s resolves to different commits in project clones", sha)
			}
		}
		candidates = append(candidates, candidate{root: clone.root, commit: commit})
	}
	if len(candidates) == 0 {
		return "", false, nil
	}
	source := candidates[0].root
	commit := candidates[0].commit
	if r.bareHasCommit(commit, date) {
		return commit, true, nil
	}
	out, stderr, err := r.execGit(source, date, "for-each-ref", "--format=%(refname)", "--contains="+commit, "refs/heads", "refs/tags")
	if err != nil {
		return "", false, repoGitErr([]string{"for-each-ref"}, source, err, stderr)
	}
	var lastErr error
	for _, ref := range strings.Split(out, "\n") {
		ref = strings.TrimSpace(ref)
		if ref == "" {
			continue
		}
		args := []string{"fetch", "--no-write-fetch-head", "--no-tags", "--quiet", source, ref}
		_, fetchStderr, fetchErr := r.execGitBare(date, args...)
		if fetchErr == nil && r.bareHasCommit(commit, date) {
			return commit, true, nil
		}
		if fetchErr != nil {
			lastErr = repoGitErr(args, r.barePath, fetchErr, fetchStderr)
		}
	}
	args := []string{"fetch", "--no-write-fetch-head", "--no-tags", "--quiet", source, commit}
	_, fetchStderr, fetchErr := r.execGitBare(date, args...)
	if fetchErr == nil && r.bareHasCommit(commit, date) {
		return commit, true, nil
	}
	if fetchErr != nil {
		lastErr = repoGitErr(args, r.barePath, fetchErr, fetchStderr)
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("commit %s not present in remote after fetch", commit)
	}
	return "", false, lastErr
}

func (r *Repo) recordRemoteHead(branch, sha, date string) {
	if r.lastHeads == nil {
		r.lastHeads = make(map[string]string)
	}
	r.lastHeads[branch] = sha
	r.refreshRemoteHeadsCache(date)
}

func (r *Repo) forgetRemoteHead(branch, date string) {
	delete(r.lastHeads, branch)
	r.refreshRemoteHeadsCache(date)
}

func (r *Repo) refreshRemoteHeadsCache(date string) {
	out, _, err := r.execGitBare(date, "for-each-ref", "--format=%(refname)%09%(objectname)", "refs/heads")
	if err != nil {
		return
	}
	heads, err := repoParseHeads(out)
	if err != nil {
		return
	}
	r.lastHeads = heads
}
