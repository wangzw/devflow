package sandbox

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestRemoteHead(t *testing.T) {
	env := Setup(t)
	r := env.Repo("remote/head")
	clone := r.Path()
	initial := repoLocalHead(t, clone, "HEAD")

	if sha, ok := r.RemoteHead("main"); !ok || sha != initial {
		t.Errorf("RemoteHead(main) = %q, %v, want %s, true", sha, ok, initial)
	}
	if sha, ok := r.RemoteHead("refs/heads/main"); !ok || sha != initial {
		t.Errorf("RemoteHead(refs/heads/main) = %q, %v, want %s, true", sha, ok, initial)
	}
	if sha, ok := r.RemoteHead("missing"); ok || sha != "" {
		t.Errorf("RemoteHead(missing) = %q, %v, want \"\", false", sha, ok)
	}
	for _, ref := range []string{"", "refs/heads/"} {
		if sha, ok := r.RemoteHead(ref); ok || sha != "" {
			t.Errorf("RemoteHead(%q) = %q, %v, want \"\", false", ref, sha, ok)
		}
	}

	if _, err := r.Git(clone, "checkout", "-q", "-b", "feature"); err != nil {
		t.Fatalf("checkout feature: %v", err)
	}
	feature := r.Commit(clone, map[string]string{"feature.txt": "feature\n"})
	r.Push(clone, "feature")
	if sha, ok := r.RemoteHead("feature"); !ok || sha != feature {
		t.Errorf("RemoteHead(feature) = %q, %v, want %s, true", sha, ok, feature)
	}
	if sha, ok := r.RemoteHead("refs/heads/feature"); !ok || sha != feature {
		t.Errorf("RemoteHead(refs/heads/feature) = %q, %v, want %s, true", sha, ok, feature)
	}

	repoMustRawGit(t, env.root, "--git-dir", r.barePath, "update-ref", "refs/heads/main", feature)
	if sha, ok := r.RemoteHead("main"); !ok || sha != feature {
		t.Errorf("RemoteHead(main) after external update = %q, %v, want %s, true", sha, ok, feature)
	}

	tree := repoMustRawGit(t, env.root, "--git-dir", r.barePath, "rev-parse", "main^{tree}")
	for _, ref := range []string{
		"main~1", "main^", "main^{tree}", "refs/heads/main~1", "refs/heads/main^{tree}",
		"feature~1", "HEAD", "refs/tags/main", "bad..name", "-main", "main@{0}",
	} {
		if sha, ok := r.RemoteHead(ref); ok || sha != "" {
			t.Errorf("RemoteHead(%q) = %q, %v, want \"\", false", ref, sha, ok)
		}
	}
	if _, ok := r.RemoteHead("main^{tree}"); ok {
		t.Errorf("RemoteHead(main^{tree}) resolved tree %s", tree)
	}

	r.Break()
	if sha, ok := r.RemoteHead("main"); !ok || sha != feature {
		t.Errorf("RemoteHead(main) while broken = %q, %v, want %s, true", sha, ok, feature)
	}
	if sha, ok := r.RemoteHead("refs/heads/feature"); !ok || sha != feature {
		t.Errorf("RemoteHead(refs/heads/feature) while broken = %q, %v, want %s, true", sha, ok, feature)
	}
	if sha, ok := r.RemoteHead("missing"); ok || sha != "" {
		t.Errorf("RemoteHead(missing) while broken = %q, %v, want \"\", false", sha, ok)
	}
	for _, ref := range []string{"main~1", "main^{tree}", "refs/heads/main~1"} {
		if sha, ok := r.RemoteHead(ref); ok || sha != "" {
			t.Errorf("RemoteHead(%q) while broken = %q, %v, want \"\", false", ref, sha, ok)
		}
	}
	r.Break()
	if sha, ok := r.RemoteHead("main"); !ok || sha != feature {
		t.Errorf("RemoteHead(main) after restore = %q, %v, want %s, true", sha, ok, feature)
	}
}

func TestRemoteHeadMissingRemote(t *testing.T) {
	env := Setup(t)
	r := env.Repo("remote/head-missing")
	clone := r.Path()
	initial := repoLocalHead(t, clone, "HEAD")

	moved := filepath.Join(env.root, "head-remote-removed.git")
	if err := os.Rename(r.barePath, moved); err != nil {
		t.Fatalf("move bare repository: %v", err)
	}
	if sha, ok := r.RemoteHead("main"); ok || sha != "" {
		t.Errorf("RemoteHead(main) with missing remote = %q, %v, want \"\", false", sha, ok)
	}
	if r.RemoteCommitExists(initial) {
		t.Errorf("RemoteCommitExists with missing remote = true, want false")
	}
	if err := os.Rename(moved, r.barePath); err != nil {
		t.Fatalf("restore bare repository: %v", err)
	}
	if sha, ok := r.RemoteHead("main"); !ok || sha != initial {
		t.Errorf("RemoteHead(main) after restore = %q, %v, want %s, true", sha, ok, initial)
	}
}

func TestRemoteHeadCommitExists(t *testing.T) {
	env := Setup(t)
	r := env.Repo("remote/commit-exists")
	clone := r.Path()
	initial := repoLocalHead(t, clone, "HEAD")

	if !r.RemoteCommitExists(initial) {
		t.Errorf("RemoteCommitExists(initial) = false, want true")
	}
	for _, sha := range []string{"", strings.Repeat("0", 40), "main", "refs/heads/main", "main~1", "main^{tree}", "HEAD"} {
		if r.RemoteCommitExists(sha) {
			t.Errorf("RemoteCommitExists(%q) = true, want false", sha)
		}
	}

	if _, err := r.Git(clone, "checkout", "-q", "-b", "feature"); err != nil {
		t.Fatalf("checkout feature: %v", err)
	}
	feature := r.Commit(clone, map[string]string{"feature.txt": "feature\n"})
	if r.RemoteCommitExists(feature) {
		t.Errorf("RemoteCommitExists(unpushed feature) = true, want false")
	}
	r.Push(clone, "feature")
	if !r.RemoteCommitExists(feature) {
		t.Errorf("RemoteCommitExists(pushed feature) = false, want true")
	}

	r.Break()
	if r.RemoteCommitExists(feature) {
		t.Errorf("RemoteCommitExists while broken = true, want false")
	}
	r.Break()
	if !r.RemoteCommitExists(feature) {
		t.Errorf("RemoteCommitExists after restore = false, want true")
	}
}

func TestRemoteHeadConcurrentAndSnapshotUnchanged(t *testing.T) {
	env := Setup(t)
	r := env.Repo("remote/head-concurrent")
	clone := r.Path()
	initial := repoLocalHead(t, clone, "HEAD")
	if _, err := r.Git(clone, "checkout", "-q", "-b", "feature"); err != nil {
		t.Fatalf("checkout feature: %v", err)
	}
	feature := r.Commit(clone, map[string]string{"feature.txt": "feature\n"})
	r.Push(clone, "feature")
	before := remoteSnapshot(t, env, clone)

	const workers = 6
	errCh := make(chan string, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				if sha, ok := r.RemoteHead("main"); !ok || sha != initial {
					errCh <- fmt.Sprintf("RemoteHead(main) = %q, %v, want %s, true", sha, ok, initial)
					return
				}
				if sha, ok := r.RemoteHead("refs/heads/feature"); !ok || sha != feature {
					errCh <- fmt.Sprintf("RemoteHead(refs/heads/feature) = %q, %v, want %s, true", sha, ok, feature)
					return
				}
				if _, ok := r.RemoteHead("missing"); ok {
					errCh <- "RemoteHead(missing) returned ok"
					return
				}
				if !r.RemoteCommitExists(feature) {
					errCh <- "RemoteCommitExists(feature) = false"
					return
				}
				if rel, found, err := r.CompareRemoteCommits(initial, feature); err != nil || !found || rel != "ahead" {
					errCh <- fmt.Sprintf("CompareRemoteCommits(initial, feature) = %q, %v, %v, want ahead, true, nil", rel, found, err)
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for msg := range errCh {
		t.Error(msg)
	}
	remoteAssertUnchanged(t, before, remoteSnapshot(t, env, clone))
}

func TestCompareRemoteCommits(t *testing.T) {
	env := Setup(t)
	r := env.Repo("remote/compare")
	clone := r.Path()
	initial := repoLocalHead(t, clone, "HEAD")

	mainA := r.Commit(clone, map[string]string{"main-a.txt": "main-a\n"})
	r.Push(clone, "main")
	if _, err := r.Git(clone, "checkout", "-q", "-b", "feature", initial); err != nil {
		t.Fatalf("checkout feature: %v", err)
	}
	feature := r.Commit(clone, map[string]string{"feature.txt": "feature\n"})
	r.Push(clone, "feature")

	second := r.Clone("second")
	if _, err := r.Git(second, "checkout", "-q", "-b", "cross", initial); err != nil {
		t.Fatalf("checkout cross: %v", err)
	}
	cross := r.Commit(second, map[string]string{"cross.txt": "cross\n"})
	if r.RemoteCommitExists(cross) {
		t.Errorf("RemoteCommitExists(unpushed cross) = true, want false")
	}
	if rel, found, err := r.CompareRemoteCommits(mainA, cross); err != nil || found || rel != "" {
		t.Errorf("CompareRemoteCommits(mainA, unpushed cross) = %q, %v, %v, want \"\", false, nil", rel, found, err)
	}
	r.Push(second, "cross")
	if !r.RemoteCommitExists(cross) {
		t.Errorf("RemoteCommitExists(pushed cross) = false, want true")
	}

	cases := []struct {
		name      string
		base      string
		head      string
		wantRel   string
		wantFound bool
	}{
		{"identical commits", mainA, mainA, "identical", true},
		{"identical branches", "main", "refs/heads/main", "identical", true},
		{"ahead", initial, mainA, "ahead", true},
		{"ahead feature", initial, feature, "ahead", true},
		{"behind", mainA, initial, "behind", true},
		{"behind feature", feature, initial, "behind", true},
		{"diverged", mainA, feature, "diverged", true},
		{"diverged reverse", feature, mainA, "diverged", true},
		{"diverged branches", "main", "feature", "diverged", true},
		{"diverged cross clone", mainA, cross, "diverged", true},
		{"ahead cross clone", initial, cross, "ahead", true},
		{"missing base", strings.Repeat("0", 40), mainA, "", false},
		{"missing head", mainA, strings.Repeat("1", 40), "", false},
		{"empty base", "", mainA, "", false},
		{"empty head", mainA, "", "", false},
		{"revision base", "main~1", "main", "", false},
		{"revision head", "main", "feature~1", "", false},
		{"tree expression base", "main^{tree}", "main", "", false},
		{"tree expression head", "main", "feature^{tree}", "", false},
		{"full revision ref", "refs/heads/main~1", "main", "", false},
		{"invalid ref", "bad..name", "main", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rel, found, err := r.CompareRemoteCommits(tc.base, tc.head)
			if err != nil {
				t.Fatalf("CompareRemoteCommits(%s, %s) error: %v", tc.base, tc.head, err)
			}
			if rel != tc.wantRel || found != tc.wantFound {
				t.Errorf("CompareRemoteCommits(%s, %s) = %q, %v, want %q, %v", tc.base, tc.head, rel, found, tc.wantRel, tc.wantFound)
			}
		})
	}

	r.Break()
	rel, found, err := r.CompareRemoteCommits(mainA, feature)
	if !errors.Is(err, errRemoteUnavailable) || found || rel != "" {
		t.Errorf("CompareRemoteCommits while broken = %q, %v, %v, want \"\", false, unavailable", rel, found, err)
	}
	r.Break()
	if rel, found, err := r.CompareRemoteCommits(mainA, feature); err != nil || !found || rel != "diverged" {
		t.Errorf("CompareRemoteCommits after restore = %q, %v, %v, want diverged, true, nil", rel, found, err)
	}
}

func TestCompareRemoteCommitsMissingRemote(t *testing.T) {
	env := Setup(t)
	r := env.Repo("remote/compare-missing")
	clone := r.Path()
	commit := repoLocalHead(t, clone, "HEAD")

	moved := filepath.Join(env.root, "compare-remote-removed.git")
	if err := os.Rename(r.barePath, moved); err != nil {
		t.Fatalf("move bare repository: %v", err)
	}
	rel, found, err := r.CompareRemoteCommits(commit, commit)
	if err == nil || found || rel != "" {
		t.Errorf("CompareRemoteCommits with missing remote = %q, %v, %v, want \"\", false, error", rel, found, err)
	}
	if err := os.Rename(moved, r.barePath); err != nil {
		t.Fatalf("restore bare repository: %v", err)
	}
	if rel, found, err := r.CompareRemoteCommits(commit, commit); err != nil || !found || rel != "identical" {
		t.Errorf("CompareRemoteCommits after restore = %q, %v, %v, want identical, true, nil", rel, found, err)
	}
}

func TestCompareRemoteCommitsConcurrentAndSnapshotUnchanged(t *testing.T) {
	env := Setup(t)
	r := env.Repo("remote/compare-concurrent")
	clone := r.Path()
	initial := repoLocalHead(t, clone, "HEAD")
	mainA := r.Commit(clone, map[string]string{"main-a.txt": "main-a\n"})
	r.Push(clone, "main")
	if _, err := r.Git(clone, "checkout", "-q", "-b", "feature", initial); err != nil {
		t.Fatalf("checkout feature: %v", err)
	}
	feature := r.Commit(clone, map[string]string{"feature.txt": "feature\n"})
	r.Push(clone, "feature")
	before := remoteSnapshot(t, env, clone)

	const workers = 6
	errCh := make(chan string, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				for _, tc := range []struct {
					base, head, want string
				}{
					{initial, mainA, "ahead"},
					{mainA, initial, "behind"},
					{mainA, feature, "diverged"},
					{mainA, mainA, "identical"},
				} {
					rel, found, err := r.CompareRemoteCommits(tc.base, tc.head)
					if err != nil || !found || rel != tc.want {
						errCh <- fmt.Sprintf("CompareRemoteCommits(%s, %s) = %q, %v, %v, want %q, true, nil", tc.base, tc.head, rel, found, err, tc.want)
						return
					}
				}
				if rel, found, err := r.CompareRemoteCommits(mainA, strings.Repeat("0", 40)); err != nil || found || rel != "" {
					errCh <- fmt.Sprintf("CompareRemoteCommits(missing) = %q, %v, %v, want \"\", false, nil", rel, found, err)
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for msg := range errCh {
		t.Error(msg)
	}
	remoteAssertUnchanged(t, before, remoteSnapshot(t, env, clone))
}

func remoteSnapshot(t *testing.T, env *Env, clone string) Snapshot {
	t.Helper()
	snap, openable, errs := env.captureSnapshot(clone)
	if len(errs) > 0 {
		t.Fatalf("snapshot %s: %s", clone, strings.Join(errs, "; "))
	}
	if !openable {
		t.Fatalf("snapshot %s: repository is not openable", clone)
	}
	return snap
}

func remoteAssertUnchanged(t *testing.T, before, after Snapshot) {
	t.Helper()
	if maps.Equal(before, after) {
		return
	}
	t.Errorf("remote read operations changed the clone snapshot")
	AssertReadOnly(t, before, after, repoMainBranch)
}
