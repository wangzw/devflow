package testkit

import (
	"testing"

	"github.com/vislake/speed/pkg/changelog"
)

// TestHarnessChangelogLog checks that the default Harness exposes the real
// changelog capabilities provided by its registry.
func TestHarnessChangelogLog(t *testing.T) {
	h := NewHarness(t)
	h.Start()
	logCap := h.ChangelogLog()
	starter := h.ChangelogStarter()
	if logCap == nil {
		t.Fatal("ChangelogLog returned nil")
	}
	if starter == nil {
		t.Fatal("ChangelogStarter returned nil")
	}
	if logCap != Resolve[changelog.Log](h) {
		t.Error("ChangelogLog differs from Resolve[changelog.Log]")
	}
	if starter != Resolve[changelog.Starter](h) {
		t.Error("ChangelogStarter differs from Resolve[changelog.Starter]")
	}
	h.Stop()
}
