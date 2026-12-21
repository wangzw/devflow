package sandbox

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRepoFetchRemote(t *testing.T) {
	env := Setup(t)
	r := env.Repo("fetch/remote")
	first := r.Path()
	second := r.Clone("second")
	initial := repoLocalHead(t, first, "HEAD")

	var landed string
	repoRun(func() {
		if _, err := r.Git(second, "checkout", "-q", "-b", "work"); err != nil {
			t.Fatalf("checkout work: %v", err)
		}
		landed = r.Commit(second, map[string]string{"work.txt": "work\n"})
		r.Land("work")
	})
	if got := repoOriginMain(t, first); got != initial {
		t.Fatalf("origin/main before FetchRemote = %s, want %s", got, initial)
	}
	beforeBare := repoLSRemote(t, first)

	r.FetchRemote("main")

	for _, dir := range []string{first, second} {
		if got := repoOriginMain(t, dir); got != landed {
			t.Errorf("origin/main in %s after FetchRemote = %s, want %s", dir, got, landed)
		}
		if _, err := os.Stat(filepath.Join(dir, ".git", "FETCH_HEAD")); !os.IsNotExist(err) {
			t.Errorf("FetchRemote wrote FETCH_HEAD in %s: %v", dir, err)
		}
		if got := repoMustRawGit(t, dir, "status", "--porcelain"); got != "" {
			t.Errorf("worktree in %s is dirty after FetchRemote: %q", dir, got)
		}
	}
	if got := repoLocalHead(t, first, "refs/heads/main"); got != initial {
		t.Errorf("local main in %s after FetchRemote = %s, want %s", first, got, initial)
	}
	if got := repoLocalHead(t, second, "refs/heads/work"); got != landed {
		t.Errorf("local work in %s after FetchRemote = %s, want %s", second, got, landed)
	}
	if got := repoLSRemote(t, first); !maps.Equal(got, beforeBare) {
		t.Errorf("bare remote heads after FetchRemote = %v, want %v", got, beforeBare)
	}

	var segment string
	repoRun(func() {
		if _, err := r.Git(second, "checkout", "-q", "-b", "segment"); err != nil {
			t.Fatalf("checkout segment: %v", err)
		}
		segment = r.Commit(second, map[string]string{"segment.txt": "segment\n"})
		r.Push(second, "segment")
	})
	r.FetchRemote("refs/heads/segment")
	for _, dir := range []string{first, second} {
		if got := repoMustRawGit(t, dir, "rev-parse", "refs/remotes/origin/segment"); got != segment {
			t.Errorf("origin/segment in %s = %s, want %s", dir, got, segment)
		}
	}
}

func TestRepoFetchRemoteFailures(t *testing.T) {
	t.Run("broken remote", func(t *testing.T) {
		obs, env := repoSetupObserved(t)
		r := env.Repo("fetch/broken")
		r.Break()
		repoRun(func() { r.FetchRemote("main") })
		if !obs.didFail() {
			t.Fatalf("FetchRemote while broken did not fail the test")
		}
		if joined := strings.Join(obs.failureMessages(), "\n"); !strings.Contains(joined, "unavailable") {
			t.Errorf("FetchRemote failure %q does not mention unavailable", joined)
		}
		repoRun(func() { r.Break() })
		before := len(obs.failureMessages())
		repoRun(func() { obs.runCleanups() })
		if messages := obs.failureMessages(); len(messages) != before {
			t.Errorf("cleanup after restoring the remote reported failures: %v", messages[before:])
		}
	})

	t.Run("invalid ref", func(t *testing.T) {
		obs, env := repoSetupObserved(t)
		r := env.Repo("fetch/invalid")
		for _, ref := range []string{"", "refs/heads/", "refs/tags/v1", "-bad"} {
			repoRun(func() { r.FetchRemote(ref) })
			if !obs.didFail() {
				t.Fatalf("FetchRemote(%q) did not fail the test", ref)
			}
		}
		if joined := strings.Join(obs.failureMessages(), "\n"); !strings.Contains(joined, "invalid ref") {
			t.Errorf("FetchRemote invalid ref failures %q do not mention invalid ref", joined)
		}
		repoRun(func() { obs.runCleanups() })
	})

	t.Run("missing branch", func(t *testing.T) {
		obs, env := repoSetupObserved(t)
		r := env.Repo("fetch/missing")
		repoRun(func() { r.FetchRemote("missing") })
		if !obs.didFail() {
			t.Fatalf("FetchRemote for a missing branch did not fail the test")
		}
		if joined := strings.Join(obs.failureMessages(), "\n"); !strings.Contains(joined, "missing") {
			t.Errorf("FetchRemote failure %q does not mention the missing branch", joined)
		}
		repoRun(func() { obs.runCleanups() })
	})
}

// TestRepoWriteCleanupAllowsExpectedChanges checks that writable projects allow
// remote-tracking fetches for the target and pushed segment branches.
func TestRepoWriteCleanupAllowsExpectedChanges(t *testing.T) {
	t.Run("target fetch", func(t *testing.T) {
		obs, env := repoSetupObserved(t)
		r := env.Repo("writable/target")
		r.SetWritable(true)
		first := r.Path()
		second := r.Clone("second")
		var work string
		repoRun(func() {
			if _, err := r.Git(second, "checkout", "-q", "-b", "work"); err != nil {
				t.Fatalf("checkout work: %v", err)
			}
			work = r.Commit(second, map[string]string{"work.txt": "work\n"})
			r.Land("work")
		})
		repoMustRawGit(t, first, "fetch", "-q", "--no-tags", "--no-write-fetch-head",
			"origin", "+refs/heads/main:refs/remotes/origin/main")
		if got := repoOriginMain(t, first); got != work {
			t.Fatalf("origin/main after fetch = %s, want %s", got, work)
		}
		repoRun(func() { obs.runCleanups() })
		if obs.didFail() {
			t.Errorf("writable target fetch failed cleanup: %v", obs.failureMessages())
		}
	})

	t.Run("all remote heads fetch", func(t *testing.T) {
		obs, env := repoSetupObserved(t)
		r := env.Repo("writable/heads")
		r.SetWritable(true)
		first := r.Path()
		second := r.Clone("second")
		var segment string
		repoRun(func() {
			if _, err := r.Git(second, "checkout", "-q", "-b", "segment"); err != nil {
				t.Fatalf("checkout segment: %v", err)
			}
			segment = r.Commit(second, map[string]string{"segment.txt": "segment\n"})
			r.Push(second, "segment")
		})
		repoMustRawGit(t, first, "fetch", "-q", "--no-tags", "--no-write-fetch-head",
			"origin", "+refs/heads/*:refs/remotes/origin/*")
		if got := repoMustRawGit(t, first, "rev-parse", "refs/remotes/origin/segment"); got != segment {
			t.Fatalf("origin/segment after fetch = %s, want %s", got, segment)
		}
		repoRun(func() { obs.runCleanups() })
		if obs.didFail() {
			t.Errorf("writable remote heads fetch failed cleanup: %v", obs.failureMessages())
		}
	})

	t.Run("commit fetch by sha", func(t *testing.T) {
		obs, env := repoSetupObserved(t)
		r := env.Repo("writable/sha")
		r.SetWritable(true)
		first := r.Path()
		second := r.Clone("second")
		var segment string
		repoRun(func() {
			if _, err := r.Git(second, "checkout", "-q", "-b", "segment"); err != nil {
				t.Fatalf("checkout segment: %v", err)
			}
			segment = r.Commit(second, map[string]string{"segment.txt": "segment\n"})
			r.Push(second, "segment")
		})
		repoMustRawGit(t, first, "fetch", "-q", "--no-tags", "--no-write-fetch-head", "origin", segment)
		repoMustRawGit(t, first, "cat-file", "-e", segment+"^{commit}")
		if _, _, err := repoRawGit(t, first, "show-ref", "--verify", "--quiet", "refs/remotes/origin/segment"); err == nil {
			t.Fatalf("fetching the segment commit by sha created origin/segment")
		}
		repoRun(func() { obs.runCleanups() })
		if obs.didFail() {
			t.Errorf("writable commit fetch by sha failed cleanup: %v", obs.failureMessages())
		}
	})

	t.Run("read-only rejects remote heads fetch", func(t *testing.T) {
		obs, env := repoSetupObserved(t)
		r := env.Repo("readonly/heads")
		first := r.Path()
		second := r.Clone("second")
		repoRun(func() {
			if _, err := r.Git(second, "checkout", "-q", "-b", "segment"); err != nil {
				t.Fatalf("checkout segment: %v", err)
			}
			r.Commit(second, map[string]string{"segment.txt": "segment\n"})
			r.Push(second, "segment")
		})
		repoMustRawGit(t, first, "fetch", "-q", "--no-tags", "--no-write-fetch-head",
			"origin", "+refs/heads/*:refs/remotes/origin/*")
		repoRun(func() { obs.runCleanups() })
		if !obs.didFail() {
			t.Fatalf("read-only project accepted a non-target remote-tracking branch fetch")
		}
		if joined := strings.Join(obs.failureMessages(), "\n"); !strings.Contains(joined, "refs/remotes/origin/segment") {
			t.Errorf("cleanup report %q does not mention refs/remotes/origin/segment", joined)
		}
	})
}

// TestRepoWriteCleanupRejectsOutOfScopeChanges checks that writable projects
// still reject worktree, local branch, FETCH_HEAD and unrelated ref changes.
func TestRepoWriteCleanupRejectsOutOfScopeChanges(t *testing.T) {
	cases := []struct {
		name   string
		want   string
		change func(t *testing.T, r *Repo, head string)
	}{
		{
			name: "worktree file",
			want: "README.md",
			change: func(t *testing.T, r *Repo, _ string) {
				repoWriteFile(t, filepath.Join(r.Path(), "README.md"), "changed\n")
			},
		},
		{
			name: "local branch",
			want: "refs/heads/extra",
			change: func(t *testing.T, r *Repo, _ string) {
				repoMustRawGit(t, r.Path(), "branch", "extra")
			},
		},
		{
			name: "FETCH_HEAD",
			want: "FETCH_HEAD",
			change: func(t *testing.T, r *Repo, _ string) {
				repoMustRawGit(t, r.Path(), "fetch", "-q", "--no-tags", "origin", "main")
			},
		},
		{
			name: "unknown remote-tracking branch",
			want: "refs/remotes/origin/rogue",
			change: func(t *testing.T, r *Repo, head string) {
				repoMustRawGit(t, r.Path(), "update-ref", "refs/remotes/origin/rogue", head)
			},
		},
		{
			name: "tag",
			want: "refs/tags/v1",
			change: func(t *testing.T, r *Repo, head string) {
				repoMustRawGit(t, r.Path(), "tag", "v1", head)
			},
		},
		{
			name: "index",
			want: "stage 0 README.md",
			change: func(t *testing.T, r *Repo, _ string) {
				path := filepath.Join(r.Path(), "README.md")
				repoWriteFile(t, path, "staged\n")
				repoMustRawGit(t, r.Path(), "add", "README.md")
				repoWriteFile(t, path, "initial\n")
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			obs, env := repoSetupObserved(t)
			r := env.Repo("writable/reject")
			r.SetWritable(true)
			head := repoLocalHead(t, r.Path(), "HEAD")
			tc.change(t, r, head)
			if obs.didFail() {
				t.Fatalf("unexpected failure before cleanup: %v", obs.failureMessages())
			}
			repoRun(func() { obs.runCleanups() })
			if !obs.didFail() {
				t.Fatalf("writable cleanup did not report %s", tc.name)
			}
			if joined := strings.Join(obs.failureMessages(), "\n"); !strings.Contains(joined, tc.want) {
				t.Errorf("cleanup report %q does not contain %q", joined, tc.want)
			}
		})
	}
}

// TestRepoWriteCleanupAllowsDeletedRemoteBranchTracking checks that a
// remote-tracking ref fetched for a branch that was later deleted from the bare
// remote is still accepted during writable cleanup.
func TestRepoWriteCleanupAllowsDeletedRemoteBranchTracking(t *testing.T) {
	obs, env := repoSetupObserved(t)
	r := env.Repo("writable/deleted-branch")
	r.SetWritable(true)
	clone := r.Path()
	var segment string
	repoRun(func() {
		if _, err := r.Git(clone, "checkout", "-q", "-b", "segment"); err != nil {
			t.Fatalf("checkout segment: %v", err)
		}
		segment = r.Commit(clone, map[string]string{"segment.txt": "segment\n"})
		r.Push(clone, "segment")
	})
	repoMustRawGit(t, clone, "fetch", "-q", "--no-tags", "--no-write-fetch-head",
		"origin", "+refs/heads/*:refs/remotes/origin/*")
	if got := repoMustRawGit(t, clone, "rev-parse", "refs/remotes/origin/segment"); got != segment {
		t.Fatalf("origin/segment after fetch = %s, want %s", got, segment)
	}
	if err := r.DeleteRemoteRef("segment"); err != nil {
		t.Fatalf("DeleteRemoteRef(segment): %v", err)
	}
	if got := repoMustRawGit(t, clone, "rev-parse", "refs/remotes/origin/segment"); got != segment {
		t.Fatalf("origin/segment after remote delete = %s, want %s", got, segment)
	}
	if _, ok := r.RemoteHead("segment"); ok {
		t.Fatalf("remote segment still exists after delete")
	}
	repoRun(func() { obs.runCleanups() })
	if obs.didFail() {
		t.Fatalf("writable cleanup rejected a tracking ref for a deleted remote branch: %v", obs.failureMessages())
	}
}

// TestRepoWriteCleanupStrictRemoteTrackingHead checks that writable cleanup
// only accepts remote-tracking commits that were heads on the bare remote.
func TestRepoWriteCleanupStrictRemoteTrackingHead(t *testing.T) {
	t.Run("non-bare commit rejected", func(t *testing.T) {
		obs, env := repoSetupObserved(t)
		r := env.Repo("writable/strict-head")
		r.SetWritable(true)
		clone := r.Path()
		var segment string
		repoRun(func() {
			if _, err := r.Git(clone, "checkout", "-q", "-b", "segment"); err != nil {
				t.Fatalf("checkout segment: %v", err)
			}
			segment = r.Commit(clone, map[string]string{"segment.txt": "segment\n"})
			r.Push(clone, "segment")
		})
		tree := repoMustRawGit(t, clone, "rev-parse", "HEAD^{tree}")
		local := repoMustRawGit(t, clone, "commit-tree", tree, "-p", segment, "-m", "local only")
		repoMustRawGit(t, clone, "update-ref", "refs/remotes/origin/segment", local)
		repoRun(func() { obs.runCleanups() })
		if !obs.didFail() {
			t.Fatalf("writable cleanup accepted a tracking ref at a commit that was not a bare branch head")
		}
		if joined := strings.Join(obs.failureMessages(), "\n"); !strings.Contains(joined, "refs/remotes/origin/segment") {
			t.Errorf("cleanup report %q does not mention refs/remotes/origin/segment", joined)
		}
	})

	t.Run("reflog non-bare commit rejected", func(t *testing.T) {
		obs, env := repoSetupObserved(t)
		r := env.Repo("writable/strict-reflog")
		r.SetWritable(true)
		clone := r.Path()
		var segment string
		repoRun(func() {
			if _, err := r.Git(clone, "checkout", "-q", "-b", "segment"); err != nil {
				t.Fatalf("checkout segment: %v", err)
			}
			segment = r.Commit(clone, map[string]string{"segment.txt": "segment\n"})
			r.Push(clone, "segment")
		})
		repoMustRawGit(t, clone, "fetch", "-q", "--no-tags", "--no-write-fetch-head",
			"origin", "+refs/heads/segment:refs/remotes/origin/segment")
		tree := repoMustRawGit(t, clone, "rev-parse", "HEAD^{tree}")
		local := repoMustRawGit(t, clone, "commit-tree", tree, "-p", segment, "-m", "local only")
		reflog := filepath.Join(clone, ".git", "logs", "refs", "remotes", "origin", "segment")
		file, err := os.OpenFile(reflog, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatalf("open reflog %s: %v", reflog, err)
		}
		if _, err := fmt.Fprintf(file, "%s %s Devflow Sandbox <sandbox@devflow.invalid> 0 +0000\tfetch origin\n", segment, local); err != nil {
			_ = file.Close()
			t.Fatalf("append reflog: %v", err)
		}
		if err := file.Close(); err != nil {
			t.Fatalf("close reflog: %v", err)
		}
		repoRun(func() { obs.runCleanups() })
		if !obs.didFail() {
			t.Fatalf("writable cleanup accepted a reflog entry for a commit that was not a bare branch head")
		}
		if joined := strings.Join(obs.failureMessages(), "\n"); !strings.Contains(joined, "logs/refs/remotes/origin/segment") {
			t.Errorf("cleanup report %q does not mention the segment reflog", joined)
		}
	})

	t.Run("second clone commit fetch accepted", func(t *testing.T) {
		obs, env := repoSetupObserved(t)
		r := env.Repo("writable/second-clone-fetch")
		r.SetWritable(true)
		first := r.Path()
		second := r.Clone("second")
		var segment string
		repoRun(func() {
			if _, err := r.Git(first, "checkout", "-q", "-b", "segment"); err != nil {
				t.Fatalf("checkout segment: %v", err)
			}
			segment = r.Commit(first, map[string]string{"segment.txt": "segment\n"})
			r.Push(first, "segment")
		})
		repoMustRawGit(t, second, "fetch", "-q", "--no-tags", "--no-write-fetch-head", "origin", segment)
		if out, _, err := repoRawGit(t, second, "cat-file", "-t", segment); err != nil || strings.TrimSpace(out) != "commit" {
			t.Fatalf("second clone fetch segment commit: type=%q err=%v", out, err)
		}
		repoRun(func() { obs.runCleanups() })
		if obs.didFail() {
			t.Fatalf("writable cleanup rejected reachable fetch in second clone: %v", obs.failureMessages())
		}
	})

	t.Run("second clone unreachable commit rejected", func(t *testing.T) {
		obs, env := repoSetupObserved(t)
		r := env.Repo("writable/second-clone-unreachable")
		r.SetWritable(true)
		first := r.Path()
		second := r.Clone("second")
		var local string
		repoRun(func() {
			local = r.Commit(first, map[string]string{"local.txt": "local\n"})
		})
		repoMustRawGit(t, second, "fetch", "-q", "--no-tags", "--no-write-fetch-head", first, local)
		repoRun(func() { obs.runCleanups() })
		if !obs.didFail() {
			t.Fatalf("writable cleanup accepted an unreachable commit fetched into the second clone")
		}
		if joined := strings.Join(obs.failureMessages(), "\n"); !strings.Contains(joined, local) {
			t.Errorf("cleanup report %q does not mention unreachable commit %s", joined, local)
		}
	})
}
