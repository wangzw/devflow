package testkit

import "github.com/vislake/speed/pkg/changelog"

// ChangelogLog returns the running service's changelog.Log. It fails the test
// when the service is not running or no module provides the capability.
func (h *Harness) ChangelogLog() changelog.Log {
	h.t.Helper()
	return Resolve[changelog.Log](h)
}

// ChangelogStarter returns the running service's changelog.Starter. It fails
// the test when the service is not running or no module provides the
// capability.
func (h *Harness) ChangelogStarter() changelog.Starter {
	h.t.Helper()
	return Resolve[changelog.Starter](h)
}
