// Package l1train holds the train L1 component behavior suite.
//
// The package name is l1train so it does not collide with the production
// internal/train package when tests use both. The package lives under
// internal/testkit/l1/train and is test-only. Every test drives the real
// in-process devflow service through the shared testkit Harness: production
// host.DefaultModules with the train module enabled, the manual clock, the
// writable FakeGitHub linked to the SandboxRepo remote bridge, and the
// project-scoped FakeSession. Fixtures do not add a second harness, fake
// GitHub, repository sandbox or MCP client, and no production code imports
// this package.
//
// # Fixture
//
// NewFixture creates a train Fixture for one primary project and any extra
// projects added with WithExtraProject or WithSecondProject. The fixture
// enables the production train module, marks only the configured writable
// projects writable, sets the manual clock start and train configuration,
// registers projects and sessions, and exposes per-project Service, Submit,
// Status, Events, Sync, Tick, Advance and landing helpers. Each test gets its
// own data directory, database, port, clock and fake servers. Tests in this
// package do not call t.Parallel because the sandbox environment is
// process-wide.
//
// Fixture configuration defaults to project example/app, target main, session
// session-a, one hour poll/elapse intervals and the testkit manual clock
// start. Tests override them with fixture options; WithTrainConfig and
// WithHostConfig apply after the fixture defaults. Host manual clock
// advancement goes through Fixture.Advance so periodic train ticks run under
// the manual clock without real sleeps. Errors asserted through train
// boundaries use the shared apperr.Error contract and the sole urn:devflow:
// problem type prefix; raw FakeGitHub responses remain GitHub wire errors and
// are not asserted as devflow errors.
//
// # Behavior map
//
// behavior_map_test.go enumerates the L1 behavior identifiers, the planned and
// implemented Go test names in this package, their PRD requirement references
// and the T3-marked reference case ownership used by unit 3.15. The main
// groups are:
//
//   - checks sources and required selection: TestChecksSources*,
//     TestChecksBindingAndCommitStatusIdentity, TestChecksQueryFilterUsesLatest
//     and TestChecksSegmentAndTargetRules;
//   - database constraints and project isolation: TestDBConstraints* and
//     TestDBProjectIsolation, using read-only assertions through Harness.DB;
//   - failure evidence: TestFailureEvidence*;
//   - GitHub faults and unreachable behavior: TestGitHubFaults* and
//     TestGitHubUnreachableMatrix;
//   - branch protection, rulesets and the baseline 0912e662 required-check 422
//     behavior: TestProtectionRejectsLanding and TestRequired422*;
//   - resources and admission: TestResources*.
//
// T3-marked reference cases are recorded in the same map: the missing
// real-git hostile git config linear case is added here; unknown landing
// responses, real-git unknown landing subtests and fetch cancellation are
// owned by unit 3.9; HTTP/MCP integration and dispatch cases by unit 3.8;
// remaining L3 integration journeys by unit 3.11; git pipe/deadline and linear
// core validation cases are already covered by existing external/git and
// train tests and are not copied.
//
// TestHelper tests validate the fixture, its two-project helper, the behavior
// map and the T3 absorption ownership. TestSmoke tests verify minimal real
// train flows through the fixture. The work item behavior files live alongside
// this doc, which stays the entry point for the shared fixture and the map
// recorded for unit 3.15.
package l1train
