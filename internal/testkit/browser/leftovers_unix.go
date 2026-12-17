//go:build linux || darwin

package browser

import (
	"bytes"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// killLeftovers kills processes with --user-data-dir=dir on their command line and rescans until several passes find none, because Chrome child processes can outlive the main process and keep writing to the directory.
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

func killProcessesFromProc(dir string) int {
	want := "--user-data-dir=" + dir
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
		for arg := range bytes.SplitSeq(cmdline, []byte{0}) {
			if string(arg) == want {
				if syscall.Kill(pid, syscall.SIGKILL) == nil {
					n++
				}
				break
			}
		}
	}
	return n
}

func killProcessesFromPS(dir string) int {
	out, err := exec.Command("ps", "-ax", "-o", "pid=,command=").Output()
	if err != nil {
		return 0
	}
	want := "--user-data-dir=" + dir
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
		// ps joins the arguments into one string, so the surrounding spaces keep the flag from matching a longer argument.
		if !strings.Contains(command+" ", want+" ") {
			continue
		}
		if syscall.Kill(pid, syscall.SIGKILL) == nil {
			n++
		}
	}
	return n
}
