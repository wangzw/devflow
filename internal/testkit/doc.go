// Package testkit and its subpackages hold code used only by tests.
//
// Fake GitHub writes are disabled by default. WithWritableProjects and
// Harness.EnableWrites enable writes per project, link the project's SandboxRepo
// as its remote bridge and mark its clone snapshot checks writable; projects not
// named keep the read-only 501 and unmodelled-request behavior.
package testkit
