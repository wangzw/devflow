// Package testkit and its subpackages hold code used only by tests.
//
// FakeSession calls devflow MCP tools, lists tools and consumes MCP event
// streams (events/list and events/stream). Harness assembles the in-process
// service with a manual clock, FakeGitHub and sandbox repositories, and
// TrainLoop drives a minimal real train closed loop. Smoke tests cover
// train.event streaming, kill/restart recovery after the target ref update and
// two-project read-only isolation; full train component, HTTP/MCP contract,
// behavioral/timeout, observe, journey/crash-recovery and event-stream/reconnect
// suites remain deferred to units 3.7-3.12.
//
// Fake GitHub writes are disabled by default. WithWritableProjects and
// Harness.EnableWrites enable writes per project, link the project's SandboxRepo
// as its remote bridge and mark its clone snapshot checks writable; projects not
// named keep the read-only 501 and unmodelled-request behavior.
package testkit
