package perf

import (
	"testing"

	"github.com/vislake/speed/pkg/core/coretest"
)

// TestBuildHarnessTimeoutScalesWithCoretest checks that the timeout Build
// passes to testkit.NewHarness widens buildTimeout with coretest.Scale at call
// time.
func TestBuildHarnessTimeoutScalesWithCoretest(t *testing.T) {
	t.Setenv("GATE_TIME_SCALE", "1")
	base := buildHarnessTimeout()
	if want := coretest.Scale(buildTimeout); base != want {
		t.Fatalf("build harness timeout with GATE_TIME_SCALE=1 = %s, want %s", base, want)
	}
	t.Setenv("GATE_TIME_SCALE", "2")
	scaled := buildHarnessTimeout()
	if want := coretest.Scale(buildTimeout); scaled != want {
		t.Fatalf("build harness timeout with GATE_TIME_SCALE=2 = %s, want %s", scaled, want)
	}
	if scaled <= buildTimeout || scaled <= base {
		t.Fatalf("build harness timeout with GATE_TIME_SCALE=2 = %s, want greater than base %s and GATE_TIME_SCALE=1 value %s",
			scaled, buildTimeout, base)
	}
}
