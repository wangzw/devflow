//go:build !linux

package l3

import "os/exec"

// configureParentDeath is a no-op on platforms without PR_SET_PDEATHSIG;
// cleanup there relies on Stop, Kill and process-group termination.
func configureParentDeath(cmd *exec.Cmd) {}
