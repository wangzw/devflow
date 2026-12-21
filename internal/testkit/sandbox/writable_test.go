package sandbox

import (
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
