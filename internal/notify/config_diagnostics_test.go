package notify

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/config"
	"github.com/vislake/speed/pkg/core"
)

// loadConfigLoggingDiagnostics loads the configuration of reg with args and
// sends the loader's diagnostics to t's log. It fails t when loading fails.
func loadConfigLoggingDiagnostics(t testing.TB, reg *core.Registry, args []string) config.Reader {
	t.Helper()
	var diagnostics bytes.Buffer
	reader, err := config.LoadWith(t.Context(), reg, args, config.LoadOptions{Stderr: &diagnostics})
	for _, line := range strings.Split(strings.TrimSuffix(diagnostics.String(), "\n"), "\n") {
		if line != "" {
			t.Log(line)
		}
	}
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	return reader
}

const configDiagnosticsChildEnv = "NOTIFY_CONFIG_DIAGNOSTICS_CHILD"

// TestConfigDiagnostics checks that loading the SQLite configuration in notify tests sends the loader's diagnostics to the test log and not to the process's standard error.
func TestConfigDiagnostics(t *testing.T) {
	if os.Getenv(configDiagnosticsChildEnv) == "1" {
		openNotifyDBAt(t, filepath.Join(t.TempDir(), "state.db"), Options{Retention: time.Hour})
		return
	}
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+regexp.QuoteMeta(t.Name())+"$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), configDiagnosticsChildEnv+"=1")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("child test timed out:\nstdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
	}
	if err != nil {
		t.Fatalf("child test failed: %v\nstdout:\n%s\nstderr:\n%s", err, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "--- PASS: "+t.Name()) {
		t.Fatalf("child test did not run %s:\nstdout:\n%s\nstderr:\n%s", t.Name(), stdout.String(), stderr.String())
	}

	const loadsPerItem = 1
	items := []string{"db.sqlite.dsn", "db.sqlite.encryption-key", "db.sqlite.encryption-retired-keys"}
	lines := 0
	for _, line := range strings.Split(stdout.String(), "\n") {
		if strings.Contains(line, "config: sensitive item") {
			lines++
		}
	}
	if want := loadsPerItem * len(items); lines != want {
		t.Errorf("stdout has %d config: sensitive item lines, want %d:\nstdout:\n%s", lines, want, stdout.String())
	}
	for _, item := range items {
		if got := strings.Count(stdout.String(), `"`+item+`"`); got != loadsPerItem {
			t.Errorf("stdout names %q %d times, want %d", item, got, loadsPerItem)
		}
	}
	for _, line := range strings.Split(stderr.String(), "\n") {
		if strings.HasPrefix(line, "config: ") {
			t.Errorf("stderr has a configuration diagnostic %q:\nstderr:\n%s", line, stderr.String())
			break
		}
	}
}
