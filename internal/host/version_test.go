package host

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func cliTestSetBuildInfo(t *testing.T, buildVersion string, info buildInfoValue, ok bool) {
	t.Helper()
	oldVersion, oldRead := version, readBuildInfo
	t.Cleanup(func() {
		version = oldVersion
		readBuildInfo = oldRead
	})
	version = buildVersion
	readBuildInfo = func() (buildInfoValue, bool) { return info, ok }
}

// TestVersionOutput checks where the version line comes from and that it is
// exactly one line on stdout.
func TestVersionOutput(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cases := []struct {
		name         string
		buildVersion string
		info         buildInfoValue
		infoOK       bool
		want         string
	}{
		{
			name:         "build version wins",
			buildVersion: "v1.2.3",
			info:         buildInfoValue{ModuleVersion: "v9.9.9", Revision: "abc123"},
			infoOK:       true,
			want:         "v1.2.3",
		},
		{
			name:   "module version",
			info:   buildInfoValue{ModuleVersion: "v0.9.0", Revision: "abc123"},
			infoOK: true,
			want:   "v0.9.0",
		},
		{
			name:   "devel module version uses revision",
			info:   buildInfoValue{ModuleVersion: "(devel)", Revision: "abc123"},
			infoOK: true,
			want:   "abc123",
		},
		{
			name:   "empty module version uses revision",
			info:   buildInfoValue{ModuleVersion: "", Revision: "def456"},
			infoOK: true,
			want:   "def456",
		},
		{
			name:   "no version and no revision",
			info:   buildInfoValue{},
			infoOK: true,
			want:   "dev",
		},
		{
			name:   "build info unavailable",
			info:   buildInfoValue{ModuleVersion: "v1.0.0", Revision: "abc123"},
			infoOK: false,
			want:   "dev",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cliTestSetBuildInfo(t, tc.buildVersion, tc.info, tc.infoOK)
			var stdout, stderr strings.Builder
			code := Main([]string{"version"}, &stdout, &stderr)
			if code != 0 {
				t.Fatalf("exit code = %d, want 0; stdout %q; stderr %q", code, stdout.String(), stderr.String())
			}
			if stdout.String() != tc.want+"\n" {
				t.Errorf("stdout = %q, want exactly %q", stdout.String(), tc.want+"\n")
			}
			if got := strings.Count(stdout.String(), "\n"); got != 1 {
				t.Errorf("stdout has %d lines, want 1", got)
			}
			if stderr.Len() != 0 {
				t.Errorf("stderr = %q, want empty", stderr.String())
			}
		})
	}
}

// TestVersionDoesNotReadConfig checks that version ignores an invalid default
// configuration file.
func TestVersionDoesNotReadConfig(t *testing.T) {
	home := t.TempDir()
	badConfig := filepath.Join(home, ".config", "devflow", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(badConfig), 0o755); err != nil {
		t.Fatalf("create config directory: %v", err)
	}
	if err := os.WriteFile(badConfig, []byte("not: [valid yaml\n"), 0o644); err != nil {
		t.Fatalf("write bad config: %v", err)
	}
	t.Setenv("HOME", home)
	cliTestSetBuildInfo(t, "v-test", buildInfoValue{}, false)

	var stdout, stderr strings.Builder
	code := Main([]string{"version"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stdout %q; stderr %q", code, stdout.String(), stderr.String())
	}
	if stdout.String() != "v-test\n" {
		t.Errorf("stdout = %q, want %q", stdout.String(), "v-test\n")
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty", stderr.String())
	}
}

// TestVersionArguments checks that version rejects extra arguments and flags.
func TestVersionArguments(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cliTestSetBuildInfo(t, "v-test", buildInfoValue{}, false)
	for _, args := range [][]string{
		{"version", "extra"},
		{"version", "--nonesuch"},
	} {
		var stdout, stderr strings.Builder
		code := Main(args, &stdout, &stderr)
		if code != 2 {
			t.Errorf("%v exit code = %d, want 2", args, code)
		}
		if stdout.Len() != 0 {
			t.Errorf("%v stdout = %q, want empty", args, stdout.String())
		}
		if !strings.Contains(stderr.String(), "invalid command-line arguments") {
			t.Errorf("%v stderr = %q, want a command-line error", args, stderr.String())
		}
		if strings.Contains(stderr.String(), "Usage:") {
			t.Errorf("%v stderr %q prints full usage for a command-line error", args, stderr.String())
		}
	}
}
