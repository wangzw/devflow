// Package testkit and its subpackages hold code used only by tests.
//
// FakeSession calls devflow MCP tools, lists tools and uses speed
// pkg/mcp/eventsclient for events/list and events/stream through ListEvents and
// Subscribe. Harness assembles the in-process
// service with a manual clock, FakeGitHub and sandbox repositories, and
// TrainLoop drives a minimal real train closed loop. Smoke tests cover
// kill/restart recovery after the target ref update and two-project read-only
// isolation; full train component, HTTP/MCP contract, behavioral/timeout,
// observe and journey/crash-recovery suites remain deferred to units 3.7-3.12.
//
// Fake GitHub writes are disabled by default. WithWritableProjects and
// Harness.EnableWrites enable writes per project, link the project's SandboxRepo
// as its remote bridge and mark its clone snapshot checks writable; projects not
// named keep the read-only 501 and unmodelled-request behavior.
//
// FakePeers is an in-memory peers.Service test double; WithPeers injects it into
// the Harness and keeps peers baseline-off otherwise. Harness.ReadStates reads
// notify read state in a read-only transaction. FakeSession.Notifications and
// FakeSession.Woken query and confirm notify.events, while Harness.WaitNotify
// and Harness.WaitPeersMessage poll a FakeSession or FakePeers without
// advancing the clock.
package testkit
