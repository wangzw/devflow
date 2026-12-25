//go:build linux || darwin

package browser

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// killLeftovers kills processes whose command line names dir as --user-data-dir or carries a --database= path under dir, such as crashpad handlers, and rescans until several passes find none, because these processes can outlive the main process and keep writing to the directory.
func killLeftovers(dir string) {
	const (
		quietPasses = 3
		pause       = 10 * time.Millisecond
		limit       = 2 * time.Second
	)
	deadline := time.Now().Add(limit)
	for quiet := 0; quiet < quietPasses && time.Now().Before(deadline); time.Sleep(pause) {
		if killProcessesUsing(dir) == 0 {
			quiet++
		} else {
			quiet = 0
		}
	}
}

func killProcessesUsing(dir string) int {
	if runtime.GOOS == "linux" {
		return killProcessesFromProc(dir)
	}
	return killProcessesFromPS(dir)
}

// leftoverArg reports whether arg is --user-data-dir=dir or a --database= flag whose cleaned path lies under dir.
func leftoverArg(arg, dir string) bool {
	if arg == "--user-data-dir="+dir {
		return true
	}
	path, ok := strings.CutPrefix(arg, "--database=")
	return ok && strings.HasPrefix(filepath.Clean(path), dir+string(filepath.Separator))
}

// killProcessesFromProc also splits each argument at spaces, because Chromium rewrites the process title of the browser and of its children other than the crashpad handler into one string of space-separated arguments.
func killProcessesFromProc(dir string) int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0
	}
	self := os.Getpid()
	var n int
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid == self {
			continue
		}
		cmdline, err := os.ReadFile("/proc/" + entry.Name() + "/cmdline") //nolint:gosec // G304: reads the command line of a process from procfs.
		if err != nil {
			continue
		}
		if !cmdlineHasLeftoverArg(cmdline, dir) {
			continue
		}
		if syscall.Kill(pid, syscall.SIGKILL) == nil {
			n++
		}
	}
	return n
}

func cmdlineHasLeftoverArg(cmdline []byte, dir string) bool {
	for arg := range bytes.SplitSeq(cmdline, []byte{0}) {
		if leftoverArg(string(arg), dir) {
			return true
		}
		for part := range bytes.SplitSeq(arg, []byte{' '}) {
			if leftoverArg(string(part), dir) {
				return true
			}
		}
	}
	return false
}

func killProcessesFromPS(dir string) int {
	out, err := exec.Command("ps", "-ax", "-o", "pid=,command=").Output()
	if err != nil {
		return 0
	}
	want := "--user-data-dir=" + dir
	database := " --database=" + dir + string(filepath.Separator)
	self := os.Getpid()
	var n int
	for line := range strings.SplitSeq(string(out), "\n") {
		line = strings.TrimSpace(line)
		pidText, command, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		pid, err := strconv.Atoi(pidText)
		if err != nil || pid == self {
			continue
		}
		// ps joins the arguments into one string, so the surrounding spaces keep a flag from matching inside a longer argument.
		if !strings.Contains(command+" ", want+" ") && !strings.Contains(" "+command, database) {
			continue
		}
		if syscall.Kill(pid, syscall.SIGKILL) == nil {
			n++
		}
	}
	return n
}
