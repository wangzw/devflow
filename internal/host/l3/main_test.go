package l3

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"testing"
)

const devflowBinaryName = "devflow"

var testDevflowBinary string

// TestMain builds cmd/devflow once into a temporary directory and runs the package tests.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "devflow-l3-bin-")
	if err != nil {
		fmt.Fprintf(os.Stderr, "创建编译临时目录失败：%v\n", err)
		os.Exit(1)
	}
	binary := filepath.Join(dir, devflowBinaryName)
	args := []string{"build"}
	if raceDetectorEnabled() {
		args = append(args, "-race")
	}
	args = append(args, "-o", binary, "./cmd/devflow")
	cmd := exec.Command("go", args...)
	cmd.Dir = repositoryRoot()
	if out, buildErr := cmd.CombinedOutput(); buildErr != nil {
		fmt.Fprintf(os.Stderr, "编译 cmd/devflow 失败：%v\n%s", buildErr, out)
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
