//go:build !linux

package browser

import "os/exec"

func setParentDeathSignal(*exec.Cmd) {}
