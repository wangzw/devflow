package external

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external/git"
	"github.com/wangzw/devflow/internal/testkit/sandbox"
)

type targetWant struct {
	Moved, Forced  bool
	From, Baseline string
	Added          []string
	Dropped        []string
}

func targetCompute(t *testing.T, f *fixture, in targetInput) targetChange {
	t.Helper()
	got, err := f.M.computeTarget(t.Context(), in)
	if err != nil {
		t.Fatalf("computeTarget(%+v): %v", in, err)
	}
	return got
}

func targetGit(t *testing.T, repo *sandbox.Repo, dir string, args ...string) string {
	t.Helper()
	out, err := repo.Git(dir, args...)
	if err != nil {
		t.Fatalf("git %s in %s: %v", strings.Join(args, " "), dir, err)
	}
	return strings.TrimRight(out, "\r\n")
}

func targetAbsentHash(c string) string {
	return strings.Repeat(c, 40)
}

func targetAssertChange(t *testing.T, repo *sandbox.Repo, clone string, got targetChange, want targetWant) {
	t.Helper()
	if got.Moved != want.Moved || got.Forced != want.Forced {
		t.Errorf("Moved, Forced = %v, %v; want %v, %v", got.Moved, got.Forced, want.Moved, want.Forced)
	}
	if got.From != want.From || got.Baseline != want.Baseline {
		t.Errorf("From, Baseline = %q, %q; want %q, %q", got.From, got.Baseline, want.From, want.Baseline)
	}
	targetAssertAdded(t, repo, clone, got.Added, want.Added)
	if !slices.Equal(got.Dropped, want.Dropped) {
		t.Errorf("Dropped = %v, want %v", got.Dropped, want.Dropped)
	}
}

func targetAssertAdded(t *testing.T, repo *sandbox.Repo, clone string, got []git.Commit, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("Added = %+v, want %d commits %v", got, len(want), want)
	}
	for i, commit := range want {
		if got[i].Commit != commit {
			t.Errorf("Added[%d].Commit = %q, want %q", i, got[i].Commit, commit)
		}
		subject := targetGit(t, repo, clone, "log", "-1", "--format=%s", commit)
		author := targetGit(t, repo, clone, "log", "-1", "--format=%an", commit)
		if got[i].Subject != subject || got[i].Author != author {
			t.Errorf("Added[%d] = %+v, want Subject %q Author %q", i, got[i], subject, author)
		}
	}
}

// TestTargetChangeRewriteLimitConstant checks the production rewrite limit is 200.
func TestTargetChangeRewriteLimitConstant(t *testing.T) {
	if rewriteLimit != 200 {
		t.Errorf("rewriteLimit = %d, want 200", rewriteLimit)
	}
}

// TestTargetChangeFastForward checks fast-forwards of one and several commits and
// the first read after registration.
func TestTargetChangeFastForward(t *testing.T) {
	f := newFixture(t)

	t.Run("one commit", func(t *testing.T) {
		const name = "example/target-ff-one"
		project := f.Register(name)
		repo := f.Repo(name)
		clone := repo.Path()
		base := project.Baseline
		c2 := repo.Commit(clone, map[string]string{"ff2.txt": "2\n"})

		got := targetCompute(t, f, targetInput{
			Clone: clone, From: base, Baseline: base, To: c2,
			Known: []string{base}, RewriteLimit: 5,
		})
		targetAssertChange(t, repo, clone, got, targetWant{
			Moved: true, From: base, Baseline: base, Added: []string{c2},
		})
	})

	t.Run("several commits", func(t *testing.T) {
		const name = "example/target-ff-many"
		project := f.Register(name)
		repo := f.Repo(name)
		clone := repo.Path()
		base := project.Baseline
		c2 := repo.Commit(clone, map[string]string{"ff2.txt": "2\n"})
		c3 := repo.Commit(clone, map[string]string{"ff3.txt": "3\n"})
		c4 := repo.Commit(clone, map[string]string{"ff4.txt": "4\n"})

		got := targetCompute(t, f, targetInput{
			Clone: clone, From: c2, Baseline: base, To: c4,
			Known: []string{c2, c3}, RewriteLimit: 5,
		})
		targetAssertChange(t, repo, clone, got, targetWant{
			Moved: true, From: c2, Baseline: base, Added: []string{c3, c4},
		})
	})

	t.Run("first read", func(t *testing.T) {
		const name = "example/target-first-read"
		project := f.Register(name)
		repo := f.Repo(name)
		clone := repo.Path()
		base := project.Baseline
		c2 := repo.Commit(clone, map[string]string{"first2.txt": "2\n"})
		c3 := repo.Commit(clone, map[string]string{"first3.txt": "3\n"})

		got := targetCompute(t, f, targetInput{
			Clone: clone, From: "", Baseline: base, To: c3, RewriteLimit: 5,
		})
		targetAssertChange(t, repo, clone, got, targetWant{
			Moved: true, From: base, Baseline: base, Added: []string{c2, c3},
		})
	})
}

// TestTargetChangeForcedUpdates checks forced target updates and pushing the
// target back to its original commit.
func TestTargetChangeForcedUpdates(t *testing.T) {
	f := newFixture(t)

	t.Run("to older commit", func(t *testing.T) {
		const name = "example/target-force-older"
		project := f.Register(name)
		repo := f.Repo(name)
		clone := repo.Path()
		base := project.Baseline
		c2 := repo.Commit(clone, map[string]string{"older2.txt": "2\n"})
		c3 := repo.Commit(clone, map[string]string{"older3.txt": "3\n"})

		got := targetCompute(t, f, targetInput{
			Clone: clone, From: c3, Baseline: base, To: c2,
			Known: []string{c2, c3}, RewriteLimit: 5,
		})
		targetAssertChange(t, repo, clone, got, targetWant{
			Moved: true, Forced: true, From: c3, Baseline: base, Dropped: []string{c3},
		})
	})

	t.Run("to another history", func(t *testing.T) {
		const name = "example/target-force-history"
		project := f.Register(name)
		repo := f.Repo(name)
		clone := repo.Path()
		base := project.Baseline
		b2 := repo.Commit(clone, map[string]string{"main2.txt": "2\n"})
		b3 := repo.Commit(clone, map[string]string{"main3.txt": "3\n"})
		targetGit(t, repo, clone, "checkout", "-q", "-b", "other", base)
		a2 := repo.Commit(clone, map[string]string{"other2.txt": "2\n"})
		a3 := repo.Commit(clone, map[string]string{"other3.txt": "3\n"})

		got := targetCompute(t, f, targetInput{
			Clone: clone, From: b3, Baseline: base, To: a3,
			Known: []string{b2, b3}, RewriteLimit: 5,
		})
		targetAssertChange(t, repo, clone, got, targetWant{
			Moved: true, Forced: true, From: b3, Baseline: base,
			Added: []string{a2, a3}, Dropped: []string{b2, b3},
		})
	})

	t.Run("push back", func(t *testing.T) {
		const name = "example/target-push-back"
		project := f.Register(name)
		repo := f.Repo(name)
		clone := repo.Path()
		base := project.Baseline
		c2 := repo.Commit(clone, map[string]string{"back2.txt": "2\n"})
		c3 := repo.Commit(clone, map[string]string{"back3.txt": "3\n"})

		removed := targetCompute(t, f, targetInput{
			Clone: clone, From: c3, Baseline: base, To: c2,
			Known: []string{c2, c3}, RewriteLimit: 5,
		})
		targetAssertChange(t, repo, clone, removed, targetWant{
			Moved: true, Forced: true, From: c3, Baseline: base, Dropped: []string{c3},
		})

		restored := targetCompute(t, f, targetInput{
			Clone: clone, From: c2, Baseline: base, To: c3,
			Known: []string{c2}, RewriteLimit: 5,
		})
		targetAssertChange(t, repo, clone, restored, targetWant{
			Moved: true, From: c2, Baseline: base, Added: []string{c3},
		})
	})

	t.Run("not forced skips dropped", func(t *testing.T) {
		const name = "example/target-not-forced"
		project := f.Register(name)
		repo := f.Repo(name)
		clone := repo.Path()
		base := project.Baseline
		c2 := repo.Commit(clone, map[string]string{"nf2.txt": "2\n"})
		targetGit(t, repo, clone, "checkout", "-q", "-b", "side", base)
		s2 := repo.Commit(clone, map[string]string{"side2.txt": "2\n"})

		got := targetCompute(t, f, targetInput{
			Clone: clone, From: base, Baseline: base, To: c2,
			Known: []string{s2}, RewriteLimit: 5,
		})
		targetAssertChange(t, repo, clone, got, targetWant{
			Moved: true, From: base, Baseline: base, Added: []string{c2},
		})
	})
}

// TestTargetChangeRewriteLimit checks when a forced update replaces the baseline
// with the new tip.
func TestTargetChangeRewriteLimit(t *testing.T) {
	f := newFixture(t)
	const name = "example/target-rewrite-limit"
	project := f.Register(name)
	repo := f.Repo(name)
	clone := repo.Path()
	root := project.Baseline
	b2 := repo.Commit(clone, map[string]string{"limit-base2.txt": "2\n"})
	b3 := repo.Commit(clone, map[string]string{"limit-base3.txt": "3\n"})
	targetGit(t, repo, clone, "checkout", "-q", "-b", "other2", root)
	n21 := repo.Commit(clone, map[string]string{"other21.txt": "21\n"})
	n22 := repo.Commit(clone, map[string]string{"other22.txt": "22\n"})
	targetGit(t, repo, clone, "checkout", "-q", "-b", "other3", root)
	o31 := repo.Commit(clone, map[string]string{"other31.txt": "31\n"})
	o32 := repo.Commit(clone, map[string]string{"other32.txt": "32\n"})
	n33 := repo.Commit(clone, map[string]string{"other33.txt": "33\n"})

	t.Run("below limit", func(t *testing.T) {
		got := targetCompute(t, f, targetInput{
			Clone: clone, From: b3, Baseline: b2, To: n22, RewriteLimit: 3,
		})
		targetAssertChange(t, repo, clone, got, targetWant{
			Moved: true, Forced: true, From: b3, Baseline: b2, Added: []string{n21, n22},
		})
	})

	t.Run("at limit", func(t *testing.T) {
		got := targetCompute(t, f, targetInput{
			Clone: clone, From: b3, Baseline: b2, To: n22, RewriteLimit: 2,
		})
		targetAssertChange(t, repo, clone, got, targetWant{
			Moved: true, Forced: true, From: b3, Baseline: b2, Added: []string{n21, n22},
		})
	})

	t.Run("above limit", func(t *testing.T) {
		got := targetCompute(t, f, targetInput{
			Clone: clone, From: b3, Baseline: b2, To: n33, RewriteLimit: 2,
		})
		targetAssertChange(t, repo, clone, got, targetWant{
			Moved: true, Forced: true, From: b3, Baseline: n33,
		})
	})

	t.Run("ancestor baseline above limit", func(t *testing.T) {
		got := targetCompute(t, f, targetInput{
			Clone: clone, From: b3, Baseline: root, To: n33, RewriteLimit: 2,
		})
		targetAssertChange(t, repo, clone, got, targetWant{
			Moved: true, Forced: true, From: b3, Baseline: root, Added: []string{o31, o32, n33},
		})
	})

	t.Run("replaced baseline within limit", func(t *testing.T) {
		got := targetCompute(t, f, targetInput{
			Clone: clone, From: b3, Baseline: targetAbsentHash("b"), To: n22, RewriteLimit: 2,
		})
		targetAssertChange(t, repo, clone, got, targetWant{
			Moved: true, Forced: true, From: b3, Baseline: b3, Added: []string{n21, n22},
		})
	})

	t.Run("replaced baseline above limit", func(t *testing.T) {
		got := targetCompute(t, f, targetInput{
			Clone: clone, From: b3, Baseline: targetAbsentHash("b"), To: n33, RewriteLimit: 2,
		})
		targetAssertChange(t, repo, clone, got, targetWant{
			Moved: true, Forced: true, From: b3, Baseline: n33,
		})
	})
}

// TestTargetChangeMissingCommits checks missing old tips, baselines and known
// commits, and that only the registered clone supplies objects.
func TestTargetChangeMissingCommits(t *testing.T) {
	f := newFixture(t)

	t.Run("old tip missing", func(t *testing.T) {
		const name = "example/target-missing-oldtip"
		project := f.Register(name)
		repo := f.Repo(name)
		clone := repo.Path()
		base := project.Baseline
		other := repo.Clone("target-missing-oldtip/other")
		oldTip := repo.Commit(other, map[string]string{"other-old.txt": "old\n"})
		c2 := repo.Commit(clone, map[string]string{"old2.txt": "2\n"})
		c3 := repo.Commit(clone, map[string]string{"old3.txt": "3\n"})
		targetGit(t, repo, clone, "checkout", "-q", "-b", "side", base)
		s2 := repo.Commit(clone, map[string]string{"old-side.txt": "side\n"})

		got := targetCompute(t, f, targetInput{
			Clone: clone, From: oldTip, Baseline: base, To: c3,
			Known: []string{oldTip, s2, c2}, RewriteLimit: 2,
		})
		targetAssertChange(t, repo, clone, got, targetWant{
			Moved: true, Forced: true, From: oldTip, Baseline: base,
			Added: []string{c2, c3}, Dropped: []string{oldTip, s2},
		})
	})

	t.Run("baseline missing old tip present", func(t *testing.T) {
		const name = "example/target-missing-baseline"
		f.Register(name)
		repo := f.Repo(name)
		clone := repo.Path()
		c2 := repo.Commit(clone, map[string]string{"base2.txt": "2\n"})
		c3 := repo.Commit(clone, map[string]string{"base3.txt": "3\n"})

		got := targetCompute(t, f, targetInput{
			Clone: clone, From: c2, Baseline: targetAbsentHash("b"), To: c3, RewriteLimit: 5,
		})
		targetAssertChange(t, repo, clone, got, targetWant{
			Moved: true, From: c2, Baseline: c2, Added: []string{c3},
		})
	})

	t.Run("both missing", func(t *testing.T) {
		const name = "example/target-missing-both"
		project := f.Register(name)
		repo := f.Repo(name)
		clone := repo.Path()
		base := project.Baseline
		c2 := repo.Commit(clone, map[string]string{"both2.txt": "2\n"})
		c3 := repo.Commit(clone, map[string]string{"both3.txt": "3\n"})
		targetGit(t, repo, clone, "checkout", "-q", "-b", "side", base)
		s2 := repo.Commit(clone, map[string]string{"both-side.txt": "side\n"})
		oldTip := targetAbsentHash("a")
		baseline := targetAbsentHash("b")
		missingKnown := targetAbsentHash("c")

		got := targetCompute(t, f, targetInput{
			Clone: clone, From: oldTip, Baseline: baseline, To: c3,
			Known: []string{missingKnown, s2, c2}, RewriteLimit: 5,
		})
		targetAssertChange(t, repo, clone, got, targetWant{
			Moved: true, Forced: true, From: oldTip, Baseline: c3,
			Dropped: []string{missingKnown, s2},
		})
	})

	t.Run("target tip only in another clone", func(t *testing.T) {
		const name = "example/target-missing-tip"
		project := f.Register(name)
		repo := f.Repo(name)
		clone := repo.Path()
		base := project.Baseline
		other := repo.Clone("target-missing-tip/other")
		toOnlyOther := repo.Commit(other, map[string]string{"other-tip.txt": "tip\n"})

		_, err := f.M.computeTarget(t.Context(), targetInput{
			Clone: clone, From: base, Baseline: base, To: toOnlyOther, RewriteLimit: 5,
		})
		if err == nil {
			t.Fatal("computeTarget succeeded with target tip absent from registered clone")
		}
		if !strings.Contains(err.Error(), toOnlyOther) || !strings.Contains(err.Error(), clone) {
			t.Errorf("error = %q, want target tip %s and clone %s", err, toOnlyOther, clone)
		}
	})
}

// TestTargetChangeShallowClone checks that a registered clone becoming shallow
// is rejected.
func TestTargetChangeShallowClone(t *testing.T) {
	f := newFixture(t)
	const name = "example/target-shallow"
	project := f.Register(name)
	repo := f.Repo(name)
	clone := repo.Path()
	base := project.Baseline
	c2 := repo.Commit(clone, map[string]string{"shallow2.txt": "2\n"})

	got := targetCompute(t, f, targetInput{
		Clone: clone, From: base, Baseline: base, To: c2, RewriteLimit: 5,
	})
	targetAssertChange(t, repo, clone, got, targetWant{
		Moved: true, From: base, Baseline: base, Added: []string{c2},
	})

	head := targetGit(t, repo, clone, "rev-parse", "HEAD")
	repo.Edit(clone, func() {
		if err := os.WriteFile(filepath.Join(clone, ".git", "shallow"), []byte(head+"\n"), 0o600); err != nil {
			t.Fatalf("write shallow file: %v", err)
		}
	})
	_, err := f.M.computeTarget(t.Context(), targetInput{
		Clone: clone, From: base, Baseline: base, To: c2, RewriteLimit: 5,
	})
	if err == nil {
		t.Fatal("computeTarget on shallow clone succeeded, want error")
	}
	appErr := originRequireCode(t, err, apperr.ExternalUnavailable)
	if !strings.Contains(appErr.Detail, "shallow clone") || !strings.Contains(appErr.Detail, clone) {
		t.Errorf("error detail = %q, want shallow clone path %s", appErr.Detail, clone)
	}
}

// TestTargetChangeUnchanged checks that an unchanged target reports no movement
// on both a normal read and the first read.
func TestTargetChangeUnchanged(t *testing.T) {
	f := newFixture(t)
	const name = "example/target-unchanged"
	project := f.Register(name)
	repo := f.Repo(name)
	clone := repo.Path()
	base := project.Baseline
	c2 := repo.Commit(clone, map[string]string{"same2.txt": "2\n"})

	got := targetCompute(t, f, targetInput{
		Clone: clone, From: c2, Baseline: base, To: c2,
		Known: []string{c2}, RewriteLimit: 5,
	})
	targetAssertChange(t, repo, clone, got, targetWant{From: c2, Baseline: base})

	got = targetCompute(t, f, targetInput{
		Clone: clone, From: "", Baseline: base, To: base, RewriteLimit: 5,
	})
	targetAssertChange(t, repo, clone, got, targetWant{From: base, Baseline: base})
}
