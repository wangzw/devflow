package browser

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// minLongTempDirLen exceeds the 62 bytes that a TMPDIR may have when Chromium builds its singleton socket path under it.
const minLongTempDirLen = 100

// useLongTempDir points the test process's TMPDIR at a new directory of at least minLongTempDirLen bytes and returns it.
// It also points XDG_CONFIG_HOME at an empty directory outside that one, so a browser that crashes on Linux writes its crash report there.
func useLongTempDir(t *testing.T) string {
	t.Helper()
	long := t.TempDir()
	for len(long) < minLongTempDirLen {
		long = filepath.Join(long, "long-temp-dir")
		if err := os.Mkdir(long, 0o700); err != nil {
			t.Fatalf("failed to create long temporary directory: %v", err)
		}
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("TMPDIR", long)
	return long
}

// TestBrowserStartsUnderLongTempDir checks that a browser starts and runs a page when the test process's TMPDIR is too long for a socket path under it.
func TestBrowserStartsUnderLongTempDir(t *testing.T) {
	long := useLongTempDir(t)
	ctx := New(t)
	if dir := currentSharedUserDataDir(t); filepath.Dir(dir) != long {
		t.Fatalf("browser directory %q is not a new directory in %q", dir, long)
	}
	if got := evaluate[int](t, ctx, "1+1"); got != 2 {
		t.Errorf("browser computed 1+1 = %d", got)
	}
}

func userDataDirArg(args []string) string {
	for _, arg := range args {
		if value, ok := strings.CutPrefix(arg, "--user-data-dir="); ok {
			return value
		}
	}
	return ""
}

// TestBrowserProcessRunsInBrowserDir checks that the browser process runs in its absolute user data directory with a relative TMPDIR that resolves inside it.
func TestBrowserProcessRunsInBrowserDir(t *testing.T) {
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("failed to resolve temporary directory: %v", err)
	}
	record := filepath.Join(t.TempDir(), "record")
	script := writeScript(t, "record-dir-browser", "#!/bin/sh\n{ pwd -P; printf '%s\\n' \"$TMPDIR\" \"$@\"; } > \"$DEVFLOW_TEST_BROWSER_RECORD\"\nexit 1\n")
	t.Setenv("TMPDIR", tmp)
	t.Setenv("DEVFLOW_TEST_BROWSER_RECORD", record)
	t.Setenv("PUPPETEER_EXECUTABLE_PATH", script)
	callNewExpectingFatal(t)
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatalf("failed to read browser record: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) < 2 {
		t.Fatalf("browser record is incomplete: %q", data)
	}
	cwd, tmpdir := lines[0], lines[1]
	userDataDir := userDataDirArg(lines[2:])
	resolved := filepath.Join(cwd, tmpdir)
	if cwd != userDataDir || !filepath.IsAbs(userDataDir) || filepath.IsAbs(tmpdir) || !strings.HasPrefix(resolved, userDataDir+string(filepath.Separator)) {
		t.Errorf("browser ran in %q with TMPDIR=%q and --user-data-dir=%q; want it to run in the absolute user data directory with a relative TMPDIR inside it", cwd, tmpdir, userDataDir)
	}
}

// TestBrowserProcessConfigHomeInBrowserDir checks that the browser process gets an absolute XDG_CONFIG_HOME inside its user data directory.
func TestBrowserProcessConfigHomeInBrowserDir(t *testing.T) {
	record := filepath.Join(t.TempDir(), "record")
	script := writeScript(t, "record-config-browser", "#!/bin/sh\nprintf '%s\\n' \"$XDG_CONFIG_HOME\" \"$@\" > \"$DEVFLOW_TEST_BROWSER_RECORD\"\nexit 1\n")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("DEVFLOW_TEST_BROWSER_RECORD", record)
	t.Setenv("PUPPETEER_EXECUTABLE_PATH", script)
	callNewExpectingFatal(t)
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatalf("failed to read browser record: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	config, userDataDir := lines[0], userDataDirArg(lines[1:])
	if userDataDir == "" || !filepath.IsAbs(config) || !strings.HasPrefix(config, userDataDir+string(filepath.Separator)) {
		t.Errorf("browser got XDG_CONFIG_HOME=%q with --user-data-dir=%q; want an absolute path inside the user data directory", config, userDataDir)
	}
}

// TestRelativeExecutablePathResolvesFromTestDir checks that a relative PUPPETEER_EXECUTABLE_PATH names the browser relative to the test process's working directory.
func TestRelativeExecutablePathResolvesFromTestDir(t *testing.T) {
	started := filepath.Join(t.TempDir(), "started")
	script := writeScript(t, "relative-path-browser", "#!/bin/sh\n: > \"$DEVFLOW_TEST_BROWSER_STARTED\"\nexit 1\n")
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("failed to get working directory: %v", err)
	}
	rel, err := filepath.Rel(wd, script)
	if err != nil {
		t.Fatalf("failed to make %s relative to %s: %v", script, wd, err)
	}
	t.Setenv("DEVFLOW_TEST_BROWSER_STARTED", started)
	t.Setenv("PUPPETEER_EXECUTABLE_PATH", rel)
	callNewExpectingFatal(t)
	if _, err := os.Stat(started); err != nil {
		t.Errorf("browser given by the relative path %q did not start: %v", rel, err)
	}
}
