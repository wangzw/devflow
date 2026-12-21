package sandbox

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

type remoteRefBridge interface {
	RemoteHead(ref string) (sha string, ok bool)
	UpdateRemoteRef(ref, sha string) error
	DeleteRemoteRef(ref string) error
}

type remoteRefFailure interface {
	error
	IsNotFastForward() bool
	IsRefNotFound() bool
}

var (
	_ remoteRefBridge  = (*Repo)(nil)
	_ remoteRefFailure = (*RefUpdateError)(nil)
)

func requireRefUpdateError(t *testing.T, err error) *RefUpdateError {
	t.Helper()
	if err == nil {
		t.Fatalf("expected *RefUpdateError, got nil")
	}
	var target *RefUpdateError
	if !errors.As(err, &target) {
		t.Fatalf("error %T %v is not *RefUpdateError", err, err)
	}
	if target.Error() == "" {
		t.Fatalf("RefUpdateError has an empty message")
	}
	return target
}

func refUpdateAssertBare(t testing.TB, r *Repo, want map[string]string) {
	t.Helper()
	out := repoMustRawGit(t, r.barePath, "for-each-ref", "--format=%(refname)%09%(objectname)", "refs/heads")
	got := make(map[string]string)
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			continue
		}
		ref, object, ok := strings.Cut(line, "\t")
		if !ok || !strings.HasPrefix(ref, "refs/heads/") {
			t.Fatalf("malformed bare ref line %q", line)
		}
		got[strings.TrimPrefix(ref, "refs/heads/")] = object
	}
	if !maps.Equal(got, want) {
		t.Errorf("bare heads = %v, want %v", got, want)
	}
	if tags := repoMustRawGit(t, r.barePath, "for-each-ref", "--format=%(refname)", "refs/tags"); tags != "" {
		t.Errorf("bare tags = %q, want none", tags)
	}
	if _, err := os.Stat(filepath.Join(r.barePath, "FETCH_HEAD")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("bare FETCH_HEAD stat error = %v, want not exist", err)
	}
}

func refUpdateCachedHead(r *Repo, branch string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	sha, ok := r.lastHeads[branch]
	return sha, ok
}

func TestUpdateRemoteRef(t *testing.T) {
	env := Setup(t)
	r := env.Repo("remote/ref-update")
	clone := r.Path()
	initial := repoLocalHead(t, clone, "HEAD")

	if _, err := r.Git(clone, "checkout", "-q", "-b", "feature"); err != nil {
		t.Fatalf("checkout feature: %v", err)
	}
	feature := r.Commit(clone, map[string]string{"feature.txt": "feature\n"})
	r.Push(clone, "feature")
	before := remoteSnapshot(t, env, clone)

	if err := r.UpdateRemoteRef("main", feature); err != nil {
		t.Fatalf("fast-forward UpdateRemoteRef failed: %v", err)
	}
	if sha, ok := r.RemoteHead("main"); !ok || sha != feature {
		t.Errorf("RemoteHead(main) = %q, %v, want %s, true", sha, ok, feature)
	}
	if sha, ok := r.RemoteHead("refs/heads/main"); !ok || sha != feature {
		t.Errorf("RemoteHead(refs/heads/main) = %q, %v, want %s, true", sha, ok, feature)
	}
	if cached, ok := refUpdateCachedHead(r, "main"); !ok || cached != feature {
		t.Errorf("cached main = %q, %v, want %s, true", cached, ok, feature)
	}
	wantHeads := map[string]string{"main": feature, "feature": feature}
	if heads := r.RemoteHeads(); !maps.Equal(heads, wantHeads) {
		t.Errorf("RemoteHeads = %v, want %v", heads, wantHeads)
	}
	refUpdateAssertBare(t, r, wantHeads)
	remoteAssertUnchanged(t, before, remoteSnapshot(t, env, clone))

	if err := r.UpdateRemoteRef("refs/heads/main", feature); err != nil {
		t.Errorf("same-head UpdateRemoteRef failed: %v", err)
	}
	refUpdateAssertBare(t, r, wantHeads)
	remoteAssertUnchanged(t, before, remoteSnapshot(t, env, clone))

	notFF := requireRefUpdateError(t, r.UpdateRemoteRef("main", initial))
	if !notFF.IsNotFastForward() || notFF.IsRefNotFound() {
		t.Errorf("non-fast-forward error flags = (notFF=%v, notFound=%v)", notFF.IsNotFastForward(), notFF.IsRefNotFound())
	}
	if sha, ok := r.RemoteHead("main"); !ok || sha != feature {
		t.Errorf("RemoteHead(main) after rejected update = %q, %v, want %s, true", sha, ok, feature)
	}
	refUpdateAssertBare(t, r, wantHeads)

	missingRef := requireRefUpdateError(t, r.UpdateRemoteRef("missing", feature))
	if !missingRef.IsRefNotFound() || missingRef.IsNotFastForward() {
		t.Errorf("missing ref error flags = (notFF=%v, notFound=%v)", missingRef.IsNotFastForward(), missingRef.IsRefNotFound())
	}
	missingCommit := requireRefUpdateError(t, r.UpdateRemoteRef("main", strings.Repeat("0", 40)))
	if !missingCommit.IsRefNotFound() || missingCommit.IsNotFastForward() {
		t.Errorf("missing commit error flags = (notFF=%v, notFound=%v)", missingCommit.IsNotFastForward(), missingCommit.IsRefNotFound())
	}
	emptyCommit := requireRefUpdateError(t, r.UpdateRemoteRef("main", ""))
	if !emptyCommit.IsRefNotFound() || emptyCommit.IsNotFastForward() {
		t.Errorf("empty commit error flags = (notFF=%v, notFound=%v)", emptyCommit.IsNotFastForward(), emptyCommit.IsRefNotFound())
	}

	for _, ref := range []string{"", "refs/heads/", "refs/tags/v1", "bad..name", "-main", "--help", "bad name"} {
		got := requireRefUpdateError(t, r.UpdateRemoteRef(ref, feature))
		if got.IsNotFastForward() || got.IsRefNotFound() {
			t.Errorf("UpdateRemoteRef(%q) flags = (notFF=%v, notFound=%v), want both false", ref, got.IsNotFastForward(), got.IsRefNotFound())
		}
	}
	for _, sha := range []string{
		"-main", "--help", "bad sha", "main\n--help",
		"main~1", "main^", "main^{tree}", "refs/heads/main~1",
		"feature", "HEAD", "refs/heads/main", feature[:12],
	} {
		got := requireRefUpdateError(t, r.UpdateRemoteRef("main", sha))
		if got.IsNotFastForward() || got.IsRefNotFound() {
			t.Errorf("UpdateRemoteRef(main, %q) flags = (notFF=%v, notFound=%v), want both false", sha, got.IsNotFastForward(), got.IsRefNotFound())
		}
		if !strings.Contains(got.Error(), "invalid commit") {
			t.Errorf("UpdateRemoteRef(main, %q) error = %q, want invalid commit", sha, got.Error())
		}
	}
	if sha, ok := r.RemoteHead("main"); !ok || sha != feature {
		t.Errorf("RemoteHead(main) after invalid inputs = %q, %v, want %s, true", sha, ok, feature)
	}
	refUpdateAssertBare(t, r, wantHeads)
	remoteAssertUnchanged(t, before, remoteSnapshot(t, env, clone))

	if _, err := r.Git(clone, "checkout", "-q", "-b", "local-only", feature); err != nil {
		t.Fatalf("checkout local-only: %v", err)
	}
	localOnly := r.Commit(clone, map[string]string{"local.txt": "local\n"})
	if r.RemoteCommitExists(localOnly) {
		t.Errorf("RemoteCommitExists(local-only) = true, want false before update")
	}
	beforeLocal := remoteSnapshot(t, env, clone)
	branchName := requireRefUpdateError(t, r.UpdateRemoteRef("main", "local-only"))
	if branchName.IsNotFastForward() || branchName.IsRefNotFound() {
		t.Errorf("UpdateRemoteRef(main, local-only) flags = (notFF=%v, notFound=%v), want both false", branchName.IsNotFastForward(), branchName.IsRefNotFound())
	}
	if sha, ok := r.RemoteHead("main"); !ok || sha != feature {
		t.Errorf("RemoteHead(main) after branch-name sha = %q, %v, want %s, true", sha, ok, feature)
	}
	if err := r.UpdateRemoteRef("main", localOnly); err != nil {
		t.Fatalf("UpdateRemoteRef from project-local commit failed: %v", err)
	}
	if sha, ok := r.RemoteHead("main"); !ok || sha != localOnly {
		t.Errorf("RemoteHead(main) after local commit update = %q, %v, want %s, true", sha, ok, localOnly)
	}
	if !r.RemoteCommitExists(localOnly) {
		t.Errorf("RemoteCommitExists(local-only) = false, want true after update")
	}
	wantLocal := map[string]string{"main": localOnly, "feature": feature}
	refUpdateAssertBare(t, r, wantLocal)
	remoteAssertUnchanged(t, beforeLocal, remoteSnapshot(t, env, clone))

	if _, err := r.Git(clone, "checkout", "-q", "-b", "train/main/1", localOnly); err != nil {
		t.Fatalf("checkout slash branch: %v", err)
	}
	slashTarget := r.Commit(clone, map[string]string{"slash.txt": "slash\n"})
	r.Push(clone, "train/main/1")
	beforeSlash := remoteSnapshot(t, env, clone)
	if err := r.UpdateRemoteRef("refs/heads/main", slashTarget); err != nil {
		t.Fatalf("UpdateRemoteRef with full ref failed: %v", err)
	}
	if sha, ok := r.RemoteHead("main"); !ok || sha != slashTarget {
		t.Errorf("RemoteHead(main) after slash update = %q, %v, want %s, true", sha, ok, slashTarget)
	}
	if cached, ok := refUpdateCachedHead(r, "main"); !ok || cached != slashTarget {
		t.Errorf("cached main = %q, %v, want %s, true", cached, ok, slashTarget)
	}
	wantSlash := map[string]string{"main": slashTarget, "feature": feature, "train/main/1": slashTarget}
	refUpdateAssertBare(t, r, wantSlash)
	remoteAssertUnchanged(t, beforeSlash, remoteSnapshot(t, env, clone))

	r.Break()
	if sha, ok := r.RemoteHead("main"); !ok || sha != slashTarget {
		t.Errorf("RemoteHead(main) while broken = %q, %v, want %s, true", sha, ok, slashTarget)
	}
	brokenUpdate := requireRefUpdateError(t, r.UpdateRemoteRef("main", feature))
	if brokenUpdate.IsNotFastForward() || brokenUpdate.IsRefNotFound() {
		t.Errorf("broken remote update flags = (notFF=%v, notFound=%v), want both false", brokenUpdate.IsNotFastForward(), brokenUpdate.IsRefNotFound())
	}
	if !strings.Contains(brokenUpdate.Error(), "unavailable") {
		t.Errorf("broken remote update error = %q, want it to mention unavailable", brokenUpdate.Error())
	}
	brokenDelete := requireRefUpdateError(t, r.DeleteRemoteRef("feature"))
	if brokenDelete.IsNotFastForward() || brokenDelete.IsRefNotFound() {
		t.Errorf("broken remote delete flags = (notFF=%v, notFound=%v), want both false", brokenDelete.IsNotFastForward(), brokenDelete.IsRefNotFound())
	}
	if sha, ok := r.RemoteHead("main"); !ok || sha != slashTarget {
		t.Errorf("RemoteHead(main) after broken attempt = %q, %v, want %s, true", sha, ok, slashTarget)
	}
	if sha, ok := r.RemoteHead("feature"); !ok || sha != feature {
		t.Errorf("RemoteHead(feature) after broken delete = %q, %v, want %s, true", sha, ok, feature)
	}
	r.Break()
	if sha, ok := r.RemoteHead("main"); !ok || sha != slashTarget {
		t.Errorf("RemoteHead(main) after restore = %q, %v, want %s, true", sha, ok, slashTarget)
	}
	refUpdateAssertBare(t, r, wantSlash)
	remoteAssertUnchanged(t, beforeSlash, remoteSnapshot(t, env, clone))
}

func TestUpdateRemoteRefAtomicFailure(t *testing.T) {
	env := Setup(t)
	r := env.Repo("remote/ref-update-atomic")
	clone := r.Path()
	initial := repoLocalHead(t, clone, "HEAD")

	if _, err := r.Git(clone, "checkout", "-q", "-b", "feature"); err != nil {
		t.Fatalf("checkout feature: %v", err)
	}
	feature := r.Commit(clone, map[string]string{"feature.txt": "feature\n"})
	r.Push(clone, "feature")
	before := remoteSnapshot(t, env, clone)

	lock := filepath.Join(r.barePath, "refs", "heads", "main.lock")
	repoWriteFile(t, lock, "locked\n")
	failed := requireRefUpdateError(t, r.UpdateRemoteRef("main", feature))
	if failed.IsNotFastForward() || failed.IsRefNotFound() {
		t.Errorf("atomic failure flags = (notFF=%v, notFound=%v), want both false", failed.IsNotFastForward(), failed.IsRefNotFound())
	}
	if !strings.Contains(failed.Error(), "update failed") {
		t.Errorf("atomic failure error = %q, want update failed", failed.Error())
	}
	if sha, ok := r.RemoteHead("main"); !ok || sha != initial {
		t.Errorf("RemoteHead(main) after atomic failure = %q, %v, want %s, true", sha, ok, initial)
	}
	want := map[string]string{"main": initial, "feature": feature}
	refUpdateAssertBare(t, r, want)
	remoteAssertUnchanged(t, before, remoteSnapshot(t, env, clone))

	if err := os.Remove(lock); err != nil {
		t.Fatalf("remove lock file: %v", err)
	}
	if err := r.UpdateRemoteRef("main", feature); err != nil {
		t.Fatalf("UpdateRemoteRef after removing lock failed: %v", err)
	}
	if sha, ok := r.RemoteHead("main"); !ok || sha != feature {
		t.Errorf("RemoteHead(main) after retry = %q, %v, want %s, true", sha, ok, feature)
	}
	refUpdateAssertBare(t, r, map[string]string{"main": feature, "feature": feature})
	remoteAssertUnchanged(t, before, remoteSnapshot(t, env, clone))
}

func TestUpdateRemoteRefConcurrent(t *testing.T) {
	env := Setup(t)
	r := env.Repo("remote/ref-update-concurrent")
	clone := r.Path()
	initial := repoLocalHead(t, clone, "HEAD")

	if _, err := r.Git(clone, "checkout", "-q", "-b", "feature"); err != nil {
		t.Fatalf("checkout feature: %v", err)
	}
	feature := r.Commit(clone, map[string]string{"feature.txt": "feature\n"})
	r.Push(clone, "feature")
	if _, err := r.Git(clone, "checkout", "-q", "-b", "temp", initial); err != nil {
		t.Fatalf("checkout temp: %v", err)
	}
	r.Commit(clone, map[string]string{"temp.txt": "temp\n"})
	r.Push(clone, "temp")
	before := remoteSnapshot(t, env, clone)

	const workers = 8
	const iterations = 4
	var deleted atomic.Int32
	errCh := make(chan string, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				if err := r.UpdateRemoteRef("main", feature); err != nil {
					errCh <- fmt.Sprintf("UpdateRemoteRef(main, feature) failed: %v", err)
					return
				}
				if sha, ok := r.RemoteHead("main"); !ok || sha != feature {
					errCh <- fmt.Sprintf("RemoteHead(main) = %q, %v, want %s, true", sha, ok, feature)
					return
				}
				if rel, found, err := r.CompareRemoteCommits(initial, feature); err != nil || !found || rel != "ahead" {
					errCh <- fmt.Sprintf("CompareRemoteCommits(initial, feature) = %q, %v, %v, want ahead, true, nil", rel, found, err)
					return
				}
				if err := r.DeleteRemoteRef("temp"); err != nil {
					var failure *RefUpdateError
					if !errors.As(err, &failure) || !failure.IsRefNotFound() || failure.IsNotFastForward() {
						errCh <- fmt.Sprintf("DeleteRemoteRef(temp) = %v, want not-found RefUpdateError", err)
						return
					}
				} else {
					deleted.Add(1)
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for msg := range errCh {
		t.Error(msg)
	}
	if got := deleted.Load(); got != 1 {
		t.Errorf("successful deletes = %d, want 1", got)
	}
	if sha, ok := r.RemoteHead("temp"); ok || sha != "" {
		t.Errorf("RemoteHead(temp) after concurrent deletes = %q, %v, want \"\", false", sha, ok)
	}
	if sha, ok := r.RemoteHead("refs/heads/main"); !ok || sha != feature {
		t.Errorf("RemoteHead(refs/heads/main) = %q, %v, want %s, true", sha, ok, feature)
	}
	want := map[string]string{"main": feature, "feature": feature}
	refUpdateAssertBare(t, r, want)
	remoteAssertUnchanged(t, before, remoteSnapshot(t, env, clone))
}

func TestDeleteRemoteRef(t *testing.T) {
	env := Setup(t)
	r := env.Repo("remote/ref-delete")
	clone := r.Path()
	initial := repoLocalHead(t, clone, "HEAD")

	if _, err := r.Git(clone, "checkout", "-q", "-b", "train/main/2026-01-01"); err != nil {
		t.Fatalf("checkout slash branch: %v", err)
	}
	slash := r.Commit(clone, map[string]string{"slash.txt": "slash\n"})
	r.Push(clone, "train/main/2026-01-01")
	before := remoteSnapshot(t, env, clone)

	if err := r.DeleteRemoteRef("train/main/2026-01-01"); err != nil {
		t.Fatalf("DeleteRemoteRef(slash) failed: %v", err)
	}
	if _, ok := refUpdateCachedHead(r, "train/main/2026-01-01"); ok {
		t.Errorf("cached slash branch still present after delete")
	}
	if sha, ok := r.RemoteHead("train/main/2026-01-01"); ok || sha != "" {
		t.Errorf("RemoteHead(slash) after delete = %q, %v, want \"\", false", sha, ok)
	}
	if heads := r.RemoteHeads(); !maps.Equal(heads, map[string]string{"main": initial}) {
		t.Errorf("RemoteHeads after delete = %v, want only main at %s", heads, initial)
	}
	if got := repoLocalHead(t, clone, "refs/heads/train/main/2026-01-01"); got != slash {
		t.Errorf("local slash branch = %q, want %q", got, slash)
	}
	refUpdateAssertBare(t, r, map[string]string{"main": initial})
	remoteAssertUnchanged(t, before, remoteSnapshot(t, env, clone))

	if _, err := r.Git(clone, "checkout", "-q", "-b", "release/v1", initial); err != nil {
		t.Fatalf("checkout release branch: %v", err)
	}
	release := r.Commit(clone, map[string]string{"release.txt": "release\n"})
	r.Push(clone, "release/v1")
	beforeRelease := remoteSnapshot(t, env, clone)
	if err := r.DeleteRemoteRef("refs/heads/release/v1"); err != nil {
		t.Fatalf("DeleteRemoteRef with full ref failed: %v", err)
	}
	if sha, ok := r.RemoteHead("release/v1"); ok || sha != "" {
		t.Errorf("RemoteHead(release/v1) after delete = %q, %v, want \"\", false", sha, ok)
	}
	if got := repoLocalHead(t, clone, "refs/heads/release/v1"); got != release {
		t.Errorf("local release branch = %q, want %q", got, release)
	}
	refUpdateAssertBare(t, r, map[string]string{"main": initial})
	remoteAssertUnchanged(t, beforeRelease, remoteSnapshot(t, env, clone))

	missingDelete := requireRefUpdateError(t, r.DeleteRemoteRef("missing"))
	if !missingDelete.IsRefNotFound() || missingDelete.IsNotFastForward() {
		t.Errorf("missing delete error flags = (notFF=%v, notFound=%v)", missingDelete.IsNotFastForward(), missingDelete.IsRefNotFound())
	}
	for _, ref := range []string{"", "refs/heads/", "refs/tags/v1", "bad..name", "-main", "--help", "bad name"} {
		got := requireRefUpdateError(t, r.DeleteRemoteRef(ref))
		if got.IsRefNotFound() || got.IsNotFastForward() {
			t.Errorf("DeleteRemoteRef(%q) flags = (notFF=%v, notFound=%v), want both false", ref, got.IsNotFastForward(), got.IsRefNotFound())
		}
	}
	refUpdateAssertBare(t, r, map[string]string{"main": initial})

	r.Break()
	brokenDelete := requireRefUpdateError(t, r.DeleteRemoteRef("main"))
	if brokenDelete.IsRefNotFound() || brokenDelete.IsNotFastForward() {
		t.Errorf("broken remote delete flags = (notFF=%v, notFound=%v), want both false", brokenDelete.IsNotFastForward(), brokenDelete.IsRefNotFound())
	}
	if sha, ok := r.RemoteHead("main"); !ok || sha != initial {
		t.Errorf("RemoteHead(main) while broken = %q, %v, want %s, true", sha, ok, initial)
	}
	r.Break()
	if sha, ok := r.RemoteHead("main"); !ok || sha != initial {
		t.Errorf("RemoteHead(main) after restore = %q, %v, want %s, true", sha, ok, initial)
	}
	refUpdateAssertBare(t, r, map[string]string{"main": initial})

	lock := filepath.Join(r.barePath, "refs", "heads", "main.lock")
	repoWriteFile(t, lock, "locked\n")
	beforeLock := remoteSnapshot(t, env, clone)
	failed := requireRefUpdateError(t, r.DeleteRemoteRef("main"))
	if failed.IsRefNotFound() || failed.IsNotFastForward() {
		t.Errorf("atomic delete failure flags = (notFF=%v, notFound=%v), want both false", failed.IsNotFastForward(), failed.IsRefNotFound())
	}
	if sha, ok := r.RemoteHead("main"); !ok || sha != initial {
		t.Errorf("RemoteHead(main) after atomic delete failure = %q, %v, want %s, true", sha, ok, initial)
	}
	refUpdateAssertBare(t, r, map[string]string{"main": initial})
	remoteAssertUnchanged(t, beforeLock, remoteSnapshot(t, env, clone))
	if err := os.Remove(lock); err != nil {
		t.Fatalf("remove lock file: %v", err)
	}

	if err := r.DeleteRemoteRef("main"); err != nil {
		t.Fatalf("DeleteRemoteRef(main) failed: %v", err)
	}
	if sha, ok := r.RemoteHead("main"); ok || sha != "" {
		t.Errorf("RemoteHead(main) after delete = %q, %v, want \"\", false", sha, ok)
	}
	if got := repoLocalHead(t, clone, "refs/heads/main"); got != initial {
		t.Errorf("local main branch = %q, want %q", got, initial)
	}
	refUpdateAssertBare(t, r, map[string]string{})
	remoteAssertUnchanged(t, beforeLock, remoteSnapshot(t, env, clone))
}

func TestRefUpdateMissingRemote(t *testing.T) {
	env := Setup(t)
	r := env.Repo("remote/ref-update-missing")
	clone := r.Path()
	initial := repoLocalHead(t, clone, "HEAD")
	if _, err := r.Git(clone, "checkout", "-q", "-b", "feature"); err != nil {
		t.Fatalf("checkout feature: %v", err)
	}
	feature := r.Commit(clone, map[string]string{"feature.txt": "feature\n"})
	r.Push(clone, "feature")

	moved := filepath.Join(env.root, "ref-update-remote-removed.git")
	if err := os.Rename(r.barePath, moved); err != nil {
		t.Fatalf("move bare repository: %v", err)
	}
	updateErr := requireRefUpdateError(t, r.UpdateRemoteRef("main", feature))
	if updateErr.IsNotFastForward() || updateErr.IsRefNotFound() {
		t.Errorf("missing remote update flags = (notFF=%v, notFound=%v), want both false", updateErr.IsNotFastForward(), updateErr.IsRefNotFound())
	}
	deleteErr := requireRefUpdateError(t, r.DeleteRemoteRef("main"))
	if deleteErr.IsNotFastForward() || deleteErr.IsRefNotFound() {
		t.Errorf("missing remote delete flags = (notFF=%v, notFound=%v), want both false", deleteErr.IsNotFastForward(), deleteErr.IsRefNotFound())
	}
	if err := os.Rename(moved, r.barePath); err != nil {
		t.Fatalf("restore bare repository: %v", err)
	}
	if sha, ok := r.RemoteHead("main"); !ok || sha != initial {
		t.Errorf("RemoteHead(main) after restore = %q, %v, want %s, true", sha, ok, initial)
	}
	if err := r.UpdateRemoteRef("main", feature); err != nil {
		t.Fatalf("UpdateRemoteRef after restore failed: %v", err)
	}
	if sha, ok := r.RemoteHead("main"); !ok || sha != feature {
		t.Errorf("RemoteHead(main) after update = %q, %v, want %s, true", sha, ok, feature)
	}
}

func TestRefUpdateErrorClassification(t *testing.T) {
	var nilErr *RefUpdateError
	if nilErr.IsNotFastForward() || nilErr.IsRefNotFound() {
		t.Errorf("nil RefUpdateError classification = (notFF=%v, notFound=%v), want both false", nilErr.IsNotFastForward(), nilErr.IsRefNotFound())
	}
	if nilErr.Error() == "" {
		t.Errorf("nil RefUpdateError message is empty")
	}

	env := Setup(t)
	r := env.Repo("remote/ref-error-classification")
	clone := r.Path()
	initial := repoLocalHead(t, clone, "HEAD")
	if _, err := r.Git(clone, "checkout", "-q", "-b", "feature"); err != nil {
		t.Fatalf("checkout feature: %v", err)
	}
	feature := r.Commit(clone, map[string]string{"feature.txt": "feature\n"})
	r.Push(clone, "feature")
	if err := r.UpdateRemoteRef("main", feature); err != nil {
		t.Fatalf("setup fast-forward failed: %v", err)
	}

	notFF := requireRefUpdateError(t, r.UpdateRemoteRef("main", initial))
	if !notFF.IsNotFastForward() || notFF.IsRefNotFound() {
		t.Errorf("non-fast-forward error flags = (notFF=%v, notFound=%v)", notFF.IsNotFastForward(), notFF.IsRefNotFound())
	}
	missingBranch := requireRefUpdateError(t, r.UpdateRemoteRef("missing", feature))
	if !missingBranch.IsRefNotFound() || missingBranch.IsNotFastForward() {
		t.Errorf("missing branch error flags = (notFF=%v, notFound=%v)", missingBranch.IsNotFastForward(), missingBranch.IsRefNotFound())
	}
	missingCommit := requireRefUpdateError(t, r.UpdateRemoteRef("main", strings.Repeat("1", 40)))
	if !missingCommit.IsRefNotFound() || missingCommit.IsNotFastForward() {
		t.Errorf("missing commit error flags = (notFF=%v, notFound=%v)", missingCommit.IsNotFastForward(), missingCommit.IsRefNotFound())
	}
	missingDelete := requireRefUpdateError(t, r.DeleteRemoteRef("missing"))
	if !missingDelete.IsRefNotFound() || missingDelete.IsNotFastForward() {
		t.Errorf("missing delete error flags = (notFF=%v, notFound=%v)", missingDelete.IsNotFastForward(), missingDelete.IsRefNotFound())
	}
	for _, err := range []error{
		r.UpdateRemoteRef("bad..name", feature),
		r.UpdateRemoteRef("--help", feature),
		r.UpdateRemoteRef("main", "--help"),
		r.DeleteRemoteRef(""),
		r.DeleteRemoteRef("refs/tags/v1"),
	} {
		failed := requireRefUpdateError(t, err)
		if failed.IsNotFastForward() || failed.IsRefNotFound() {
			t.Errorf("unclassified failure flags = (notFF=%v, notFound=%v), want both false", failed.IsNotFastForward(), failed.IsRefNotFound())
		}
	}
}
