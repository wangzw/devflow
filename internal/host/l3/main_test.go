package l3

import (
	"debug/buildinfo"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"testing"
)

const (
	devflowBinaryName  = "devflow"
	reuseTestBinaryEnv = "DEVFLOW_L3_TEST_BINARY"
)

var testDevflowBinary string

// TestMain builds cmd/devflow once into a temporary directory and runs the package tests.
func TestMain(m *testing.M) {
	if binary := os.Getenv(reuseTestBinaryEnv); binary != "" {
		testDevflowBinary = binary
		os.Exit(m.Run())
	}
	dir, err := os.MkdirTemp("", "devflow-l3-bin-")
	if err != nil {
		fmt.Fprintf(os.Stderr, "create build temporary directory: %v\n", err)
		os.Exit(1)
	}
	binary := filepath.Join(dir, devflowBinaryName)
	args := []string{"build", "-tags", "l3test"}
	if raceDetectorEnabled() {
		args = append(args, "-race")
	}
	args = append(args, "-o", binary, "./cmd/devflow")
	cmd := exec.Command("go", args...)
	cmd.Dir = repositoryRoot()
	if out, buildErr := runCommandWithParentDeath(cmd); buildErr != nil {
		fmt.Fprintf(os.Stderr, "build cmd/devflow: %v\n%s", buildErr, out)
		_ = os.RemoveAll(dir)
		os.Exit(1)
	}
	testDevflowBinary = binary
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func raceDetectorEnabled() bool {
	info, ok := debug.ReadBuildInfo()
	if !ok || info == nil {
		return false
	}
	for _, setting := range info.Settings {
		if setting.Key == "-race" && setting.Value == "true" {
			return true
		}
	}
	return false
}

func repositoryRoot() string {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return ""
	}
	dir := filepath.Dir(file)
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	return filepath.Clean(filepath.Join(dir, "..", "..", ".."))
}

// TestProcessBinaryRaceBuild checks that testDevflowBinary includes -race=true when the test binary does.
func TestProcessBinaryRaceBuild(t *testing.T) {
	t.Parallel()
	if !raceDetectorEnabled() {
		t.Skip("test binary was built without the race detector")
	}
	info, err := buildinfo.ReadFile(testDevflowBinary)
	if err != nil {
		t.Fatalf("reading build info from %s: %v", testDevflowBinary, err)
	}
	for _, setting := range info.Settings {
		if setting.Key == "-race" && setting.Value == "true" {
			return
		}
	}
	t.Fatalf("devflow test binary build settings %+v do not contain -race=true", info.Settings)
}
