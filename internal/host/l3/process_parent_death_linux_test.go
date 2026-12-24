//go:build linux

package l3

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// configureParentDeath makes the kernel send SIGKILL to the child when the OS
// thread that started it terminates. Callers must keep runtime.LockOSThread
// held from cmd.Start until cmd.Wait returns.
func configureParentDeath(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Pdeathsig = syscall.SIGKILL
}

// TestDevflowServeStopsWhenParentTestProcessDies checks that devflow serve
// started by a child test process exits and releases its listener when the
// child test process terminates abnormally without running its test cleanups.
func TestDevflowServeStopsWhenParentTestProcessDies(t *testing.T) {
	t.Parallel()

	noOp := func(t *testing.T, _ *exec.Cmd, _ context.CancelFunc) {
		t.Helper()
	}
	signalChild := func(sig syscall.Signal) func(*testing.T, *exec.Cmd, context.CancelFunc) {
		return func(t *testing.T, cmd *exec.Cmd, _ context.CancelFunc) {
			t.Helper()
			if err := cmd.Process.Signal(sig); err != nil {
				t.Fatalf("sending %s to child test process %d: %v", sig, cmd.Process.Pid, err)
			}
		}
	}
	killChild := func(t *testing.T, cmd *exec.Cmd, _ context.CancelFunc) {
		t.Helper()
		if err := cmd.Process.Kill(); err != nil {
			t.Fatalf("killing child test process %d: %v", cmd.Process.Pid, err)
		}
	}
	cancelChild := func(t *testing.T, _ *exec.Cmd, cancel context.CancelFunc) {
		t.Helper()
		cancel()
	}

	cases := []struct {
		name            string
		fixture         string
		abort           string
		cancelKillsOnly bool
		terminate       func(*testing.T, *exec.Cmd, context.CancelFunc)
		wantExitCode    int
		wantExitSignal  syscall.Signal
	}{
		{
			name:         "os.Exit skips cleanup",
			abort:        "os-exit",
			terminate:    noOp,
			wantExitCode: 1,
		},
		{
			name:           "SIGTERM timeout signal",
			terminate:      signalChild(syscall.SIGTERM),
			wantExitCode:   -1,
			wantExitSignal: syscall.SIGTERM,
		},
		{
			name:           "SIGKILL force termination",
			terminate:      killChild,
			wantExitCode:   -1,
			wantExitSignal: syscall.SIGKILL,
		},
		{
			name:            "context cancellation kills only child test process",
			cancelKillsOnly: true,
			terminate:       cancelChild,
			wantExitCode:    -1,
			wantExitSignal:  syscall.SIGKILL,
		},
		{
			name:         "simulated Go test timeout",
			abort:        "timeout",
			terminate:    noOp,
			wantExitCode: 2,
		},
		{
			name:           "train fixture SIGKILL",
			fixture:        "train",
			terminate:      killChild,
			wantExitCode:   -1,
			wantExitSignal: syscall.SIGKILL,
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			statusPath := filepath.Join(t.TempDir(), "status.txt")
			childTemp := t.TempDir()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			env := []string{
				childLeakProbeEnv + "=1",
				childLeakStatusEnv + "=" + statusPath,
				reuseTestBinaryEnv + "=" + testDevflowBinary,
				"TMPDIR=" + childTemp,
			}
			gatePath := ""
			if tc.fixture != "" {
				env = append(env, childLeakFixtureEnv+"="+tc.fixture)
			}
			if tc.abort != "" {
				env = append(env, childLeakAbortEnv+"="+tc.abort)
				gatePath = filepath.Join(filepath.Dir(statusPath), "release")
				env = append(env, childLeakGateEnv+"="+gatePath)
			}
			cmd := newL3ChildTestCommand(ctx, "^TestL3ChildLeakProbe$", []string{"-test.count=1", "-test.v"}, env)
			if tc.cancelKillsOnly {
				cmd.Cancel = func() error {
					if cmd.Process == nil {
						return nil
					}
					err := cmd.Process.Kill()
					if errors.Is(err, os.ErrProcessDone) {
						return nil
					}
					return err
				}
			}
			var out lockedBuffer
			cmd.Stdout = &out
			cmd.Stderr = &out
			done, err := startCommandWithParentDeath(cmd)
			if err != nil {
				t.Fatalf("starting child leak probe: %v", err)
			}
			childExited := false
			waitChild := func(timeout time.Duration) bool {
				if childExited {
					return true
				}
				timer := time.NewTimer(timeout)
				defer timer.Stop()
				select {
				case <-done:
					childExited = true
					return true
				case <-timer.C:
					return false
				}
			}
			var devflowPID int
			t.Cleanup(func() {
				if !childExited && cmd.Process != nil {
					if killErr := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); killErr != nil && !errors.Is(killErr, syscall.ESRCH) {
						t.Logf("killing child leak probe process group %d: %v", cmd.Process.Pid, killErr)
					}
					waitChild(processExitTimeout)
				}
				if devflowPID > 0 && l3ProcessRunning(devflowPID) {
					if killErr := syscall.Kill(devflowPID, syscall.SIGKILL); killErr != nil && !errors.Is(killErr, syscall.ESRCH) {
						t.Errorf("cleaning up devflow serve process %d: %v", devflowPID, killErr)
					}
					if !waitForProcessCondition(processCleanupTimeout, func() bool {
						return !l3ProcessRunning(devflowPID)
					}) {
						t.Errorf("devflow serve process %d survived test cleanup", devflowPID)
					}
				}
				if devflowPID == 0 && cmd.Process != nil {
					if killErr := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); killErr != nil && !errors.Is(killErr, syscall.ESRCH) {
						t.Errorf("cleaning up child leak probe process group %d: %v", cmd.Process.Pid, killErr)
					}
				}
			})

			statusDeadline := time.Now().Add(processChildStatusTimeout)
			var address string
			for {
				if data, readErr := os.ReadFile(statusPath); readErr == nil {
					if pid, addr, ok := parseChildLeakStatus(data); ok {
						devflowPID = pid
						address = addr
						break
					}
				}
				if !time.Now().Before(statusDeadline) {
					t.Fatalf("child leak probe did not report a running devflow process:\n%s", tailProcessOutput(out.String()))
				}
				waitProcessPollInterval()
			}
			conn, err := net.DialTimeout("tcp", address, time.Second)
			if err != nil {
				t.Fatalf("devflow listener at %s was not reachable before child termination: %v\n%s",
					address, err, tailProcessOutput(out.String()))
			}
			_ = conn.Close()
			if gatePath != "" {
				if err := os.WriteFile(gatePath, []byte("release\n"), 0o600); err != nil {
					t.Fatalf("releasing child leak probe: %v", err)
				}
			}

			tc.terminate(t, cmd, cancel)
			if !waitChild(processExitTimeout) {
				t.Fatalf("child test process did not exit within %s after termination:\n%s",
					processExitTimeout, tailProcessOutput(out.String()))
			}
			if cmd.ProcessState == nil {
				t.Fatalf("child test process exited without a process state:\n%s", tailProcessOutput(out.String()))
			}
			var gotSignal syscall.Signal
			if waitStatus, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && waitStatus.Signaled() {
				gotSignal = waitStatus.Signal()
			}
			if gotCode := cmd.ProcessState.ExitCode(); gotCode != tc.wantExitCode || gotSignal != tc.wantExitSignal {
				t.Fatalf("child test process exited with %s, want %s:\n%s",
					exitDescription(gotCode, gotSignal), exitDescription(tc.wantExitCode, tc.wantExitSignal),
					tailProcessOutput(out.String()))
			}

			releaseDeadline := time.Now().Add(processExitTimeout)
			for {
				alive := l3ProcessRunning(devflowPID)
				ln, listenErr := net.Listen("tcp", address)
				released := listenErr == nil
				if released {
					_ = ln.Close()
				}
				if !alive && released {
					return
				}
				if !time.Now().Before(releaseDeadline) {
					t.Fatalf("devflow serve process %d (running=%v) or listener %s survived child test process termination (%s):\n%s",
						devflowPID, alive, address, tc.name, tailProcessOutput(out.String()))
				}
				waitProcessPollInterval()
			}
		})
	}
}
