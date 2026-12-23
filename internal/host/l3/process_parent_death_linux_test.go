//go:build linux

package l3

import (
	"os/exec"
	"syscall"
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
