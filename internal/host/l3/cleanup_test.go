package l3

import (
	"context"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

const (
	cleanupProbeEnv  = "DEVFLOW_L3_CLEANUP_PROBE"
	cleanupProbeCase = "DEVFLOW_L3_CLEANUP_PROBE_CASE"
)

// TestCleanupFailurePaths checks that cleanup still releases in-process services and prints process stderr and log tail when a later cleanup fails.
func TestCleanupFailurePaths(t *testing.T) {
	t.Parallel()

	t.Run("process logs on later cleanup failure", func(t *testing.T) {
		out := runCleanupFailureProbe(t, "process")
		for _, want := range []string{
			"probe late cleanup failure",
			`config: sensitive item "db.sqlite.dsn" takes its value from the primary config source`,
			`"msg":"an HTTP listener is listening"`,
		} {
			if !strings.Contains(out, want) {
				t.Errorf("cleanup failure output does not contain %q:\n%s", want, out)
			}
		}
	})

	t.Run("upgrade instance stops on failure", func(t *testing.T) {
		out := runCleanupFailureProbe(t, "upgrade")
		if !strings.Contains(out, "probe upgrade forced failure") {
			t.Errorf("cleanup probe output does not contain the forced failure:\n%s", out)
		}
		for _, unwanted := range []string{
			"listener still open after instance cleanup",
			"in-process service log missing close record after cleanup",
		} {
			if strings.Contains(out, unwanted) {
				t.Errorf("cleanup probe reported %q:\n%s", unwanted, out)
			}
		}
	})
}

func runCleanupFailureProbe(t *testing.T, probeCase string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestCleanupFailureProbe$", "-test.count=1")
	cmd.Env = append(os.Environ(), cleanupProbeEnv+"=1", cleanupProbeCase+"="+probeCase, reuseTestBinaryEnv+"="+testDevflowBinary)
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("cleanup probe %s timed out after %s:\n%s", probeCase, time.Minute, out)
	}
	if err == nil {
		t.Fatalf("cleanup probe %s passed, want forced failure:\n%s", probeCase, out)
	}
	return string(out)
}

// TestCleanupFailureProbe runs the forced-failure cleanup scenario selected by the environment.
func TestCleanupFailureProbe(t *testing.T) {
	if os.Getenv(cleanupProbeEnv) != "1" {
		t.Skip("helper test runs only from TestCleanupFailurePaths")
	}
	switch os.Getenv(cleanupProbeCase) {
	case "process":
		f := newProcessFixture(t)
		t.Cleanup(func() {
			t.Error("probe late cleanup failure")
		})
		_ = f.startServeReady(t)
	case "upgrade":
		f := newProcessFixture(t)
		var address string
		t.Cleanup(func() {
			if address == "" {
				t.Error("probe recorded no listener address")
				return
			}
			conn, err := net.DialTimeout("tcp", address, 200*time.Millisecond)
			if err == nil {
				_ = conn.Close()
				t.Error("listener still open after instance cleanup")
			}
			logData, readErr := os.ReadFile(f.logPath)
			if readErr != nil || !strings.Contains(string(logData), `"msg":"close"`) {
				t.Errorf("in-process service log missing close record after cleanup: %v", readErr)
			}
		})
		files := map[string]string{"0001_first.sql": "CREATE TABLE cleanup_probe (id INTEGER PRIMARY KEY);"}
		inst, err := startUpgradeInstance(t, f, files)
		if err != nil {
			t.Fatalf("starting in-process probe instance: %v", err)
		}
		address = inst.Addr()
		t.Fatal("probe upgrade forced failure")
	default:
		t.Fatalf("unknown cleanup probe case %q", os.Getenv(cleanupProbeCase))
	}
}
