package l1train

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/wangzw/devflow/internal/train"
)

// TestLinearHostileGitConfig checks submit linear validation ignores hostile
// user and system git configuration and ambient GIT_ repository variables.
func TestLinearHostileGitConfig(t *testing.T) {
	submitIsolated := func(t *testing.T, configure func(*testing.T)) {
		t.Helper()
		f := NewFixture(t, WithProject("example/linear-hostile")).Start()
		f.MustSync()
		head, base := f.CreateSegmentBranch("train/main/hostile", map[string]string{"hostile.txt": "isolated\n"})
		configure(t)
		resp, err := f.Submit(train.SubmitRequest{
			Branch: "train/main/hostile",
			Head:   head,
			Base:   base,
			Tag:    "hostile",
		})
		if err != nil {
			t.Fatalf("submit under hostile git environment: %v", err)
		}
		if resp.State != "accepted" || resp.SegmentID <= 0 {
			t.Fatalf("submit response = %+v, want accepted segment", resp)
		}
		status := f.MustStatus()
		if status.NextBase != head {
			t.Fatalf("next_base = %q, want %q", status.NextBase, head)
		}
	}

	t.Run("hostile user and system config", func(t *testing.T) {
		submitIsolated(t, func(t *testing.T) {
			dir := t.TempDir()
			hostile := "[protocol \"file\"]\n\tallow = never\n[url \"https://invalid.example/\"]\n\tinsteadOf = /\n"
			userConfig := filepath.Join(dir, ".gitconfig")
			if err := os.WriteFile(userConfig, []byte(hostile), 0o600); err != nil {
				t.Fatalf("writing hostile user config: %v", err)
			}
			systemConfig := filepath.Join(dir, "system.gitconfig")
			if err := os.WriteFile(systemConfig, []byte(hostile), 0o600); err != nil {
				t.Fatalf("writing hostile system config: %v", err)
			}
			t.Setenv("HOME", dir)
			t.Setenv("GIT_CONFIG_GLOBAL", userConfig)
			t.Setenv("GIT_CONFIG_SYSTEM", systemConfig)
			t.Setenv("GIT_CONFIG_NOSYSTEM", "0")
		})
	})

	t.Run("ambient git dir and work tree", func(t *testing.T) {
		submitIsolated(t, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("GIT_DIR", filepath.Join(dir, "bogus.git"))
			t.Setenv("GIT_WORK_TREE", filepath.Join(dir, "bogus-worktree"))
			t.Setenv("GIT_INDEX_FILE", filepath.Join(dir, "bogus-index"))
		})
	})
}
