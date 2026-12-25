package host

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

const migrateDiagnosticsChildEnv = "HOST_MIGRATE_DIAGNOSTICS_CHILD"

// TestConfigDiagnosticsOfflineMigration checks that the offline migration helpers of the host tests send the loader's diagnostics to the test log, and that devflow migrate still writes them to the standard error.
func TestConfigDiagnosticsOfflineMigration(t *testing.T) {
	if os.Getenv(migrateDiagnosticsChildEnv) == "1" {
		migrateDiagnosticsChild(t)
		return
	}
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+regexp.QuoteMeta(t.Name())+"$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), migrateDiagnosticsChildEnv+"=1")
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

	const marker = "config: sensitive item"
	items := []string{"db.sqlite.dsn", "db.sqlite.encryption-key", "db.sqlite.encryption-retired-keys"}
	logged := 0
	for _, line := range strings.Split(stdout.String(), "\n") {
		if strings.Contains(line, marker) {
			logged++
		}
	}
	if want := 2 * len(items); logged != want {
		t.Errorf("stdout has %d %s lines, want %d:\nstdout:\n%s", logged, marker, want, stdout.String())
	}
	direct := 0
	for _, line := range strings.Split(stderr.String(), "\n") {
		if !strings.HasPrefix(line, "config: ") {
			continue
		}
		if !strings.HasPrefix(line, marker) {
			t.Errorf("stderr has an unexpected configuration diagnostic %q:\nstderr:\n%s", line, stderr.String())
			continue
		}
		direct++
	}
	if direct != len(items) {
		t.Errorf("stderr has %d lines starting with %s, want %d:\nstderr:\n%s", direct, marker, len(items), stderr.String())
	}
	for _, item := range items {
		if got := strings.Count(stderr.String(), `"`+item+`"`); got != 1 {
			t.Errorf("stderr names %q %d times, want 1", item, got)
		}
		if got := strings.Count(stdout.String(), `"`+item+`"`); got != 2 {
			t.Errorf("stdout names %q %d times, want 2", item, got)
		}
	}
}

func migrateDiagnosticsChild(t *testing.T) {
	files := fstest.MapFS{
		"sqlite/0001_init.sql": &fstest.MapFile{Data: []byte("CREATE TABLE migrate_items (id INTEGER PRIMARY KEY);")},
	}
	modules := migrateTestModulesFunc("fake-migrate", files, nil)
	migrateTestOverrideModules(t, modules)

	configPath, _ := migrateTestWriteConfig(t, t.TempDir(), "")
	if err := migrateTestRunModules(t, configPath, modules); err != nil {
		t.Fatalf("migrate through the helper: %v", err)
	}
	configPath, _ = migrateTestWriteConfig(t, t.TempDir(), "")
	if code, out := migrateTestRun(t, configPath); code != cliExitSuccess {
		t.Fatalf("migrate through migrateTestRun exited %d: %s", code, out)
	}
	configPath, _ = migrateTestWriteConfig(t, t.TempDir(), "")
	if code := Main([]string{"migrate", "--config", configPath}, os.Stdout, os.Stderr); code != cliExitSuccess {
		t.Fatalf("Main migrate exited %d", code)
	}
}
