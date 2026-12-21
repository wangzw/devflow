package testkit

import (
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/sandbox"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

// ManualClock is the manual clock returned by Harness.Clock.
type ManualClock = testclock.Clock

// FakeGitHub is the fake GitHub server returned by Harness.GitHub. Its read,
// write, scripted-state, fault and hook methods are documented in package
// fakegithub.
type FakeGitHub = fakegithub.Server

// SandboxRepo is the sandbox repository returned by Harness.Repo. Its remote
// bridge, writable cleanup and fixture contracts are documented in package
// sandbox.
type SandboxRepo = sandbox.Repo
