// Package train holds the train L2 contract and behavior suites: HTTP, MCP
// and event contracts plus timeout, performance, availability, retention,
// unknown-landing, resource and caller-action behavior, driven in-process
// through the shared testkit Harness.
//
// # Fixture
//
// The behavior suites use l2TrainStart, which enables the production train
// module, configures an idle poll and cleanup interval, marks only the
// configured projects writable, and starts the real service on the manual
// clock with FakeGitHub linked to the SandboxRepo remote bridge. Tests advance
// the manual clock instead of sleeping, use FakeGitHub fault injection and
// hooks for slow or interrupted GitHub requests, and assert error responses
// through the shared apperr.Error contract with the sole urn:devflow: prefix.
// Each test gets its own temporary directory, database, port, clock and fake
// servers; no test calls t.Parallel because the sandbox environment is
// process-wide.
//
// # Behavior map
//
// behavior_map_test.go enumerates the L2 behavior identifiers used by unit
// 3.15, the Go test names in this package that cover each behavior, their PRD
// requirement references and the T3 reference ownership recorded in
// task-3-gap-checklist.md. The main groups are:
//
//   - timeout, performance and availability: TestFailureTimeout,
//     TestObserveChangesWaitValidation, TestPerformance* and
//     TestStatusAvailability*;
//   - retention, unknown landing and run-after-decision/void:
//     TestRetention, TestUnknownLanding*, TestRunEndingAfterDecision and
//     TestRunAppearingAfterVoid;
//   - resources and admission: TestResources*;
//   - submit, cancel, pause/resume, retry, accept and given-up actions:
//     TestSubmitAcceptedAtNonUTCClock, TestCancel*,
//     TestPauseResumeL2Path, TestRetryFailedSegmentL2Path,
//     TestAcceptFailedSegmentL2Path and TestGivenUp*;
//   - segment queries and reserved target names: TestSegmentQueryL2 and
//     TestTargetRoutesReservedNamesL2;
//   - slow-GitHub caller actions: TestCancelReturnsWhileSyncTargetHeadReadIsSlow
//     and TestCallerActionsWhileGitHubIsSlow.
//
// The L2 contract suite shares this package; its HTTP, MCP, entry-equivalence,
// config reload and logging tests are mapped separately there, and none of the
// behavior tests duplicate those cases or reintroduce reference merge-train
// fixtures.
package train

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"regexp"
	"strings"
	"testing"
)

// behaviorEntry records one train L2 behavior mapped for unit 3.15. Tests
// lists the Go test names in this package that cover the behavior; PRD lists
// requirement references using the reference feature PRD identifiers
// (REQ-queue-*, REQ-checking-*, REQ-landing-*, REQ-targets-*,
// REQ-observability-*, existing devflow REQ-operations-*, and
// ref-prd-operations: for train-specific operations requirements that unit
// 3.14 renumbers to REQ-train-operations-*).
type behaviorEntry struct {
	ID        string
	WI        int
	Tests     []string
	PRD       []string
	Reference string
	Notes     string
}

// t3Absorption records ownership of the T3-marked reference cases listed in
// task-3-gap-checklist.md. Owner is this unit ("3.9"), another Task 3 unit
// ("3.8", "3.11"), or "existing" when current coverage already satisfies the
// case without copying train-package git helpers.
type t3Absorption struct {
	Case        string
	Reference   string
	Owner       string
	PlannedTest string
	Notes       string
}

var behaviorMap = []behaviorEntry{
	// WI1: timeout, performance and availability.
	{
		ID:        "L2-failure-timeout",
		WI:        1,
		Tests:     []string{"TestFailureTimeout"},
		PRD:       []string{"REQ-checking-004", "REQ-checking-007", "REQ-checking-009", "REQ-targets-006"},
		Reference: "reference l2 failure_timeout_test.go",
		Notes:     "failure timeout boundary voiding, reason and next base, accept preventing timeout, pause not extending deadline, previous open head preserved",
	},
	{
		ID:        "L2-events-timeout",
		WI:        1,
		Tests:     []string{"TestObserveChangesWaitValidation"},
		PRD:       []string{"REQ-observability-003", "REQ-observability-004"},
		Reference: "reference l2 performance_timeout_test.go TestObserveChangesWaitValidation",
		Notes:     `observe.changes zero and invalid wait checks using the public observe cursor; observe.changes field=="wait" long-poll pass-through is deferred to the observe suite in unit 3.10`,
	},
	{
		ID:        "L2-performance-submit-starts-check",
		WI:        1,
		Tests:     []string{"TestPerformanceSubmitStartsCheck"},
		PRD:       []string{"REQ-checking-001", "REQ-queue-001"},
		Reference: "reference l2 performance_timeout_test.go TestPerformanceSubmitStartsCheck",
		Notes:     "normal and urgent submit start checking immediately without waiting for the next poll tick",
	},
	{
		ID:        "L2-performance-poll-interval",
		WI:        1,
		Tests:     []string{"TestPerformancePollInterval"},
		PRD:       []string{"REQ-checking-001", "ref-prd-operations:REQ-operations-008"},
		Reference: "reference l2 performance_timeout_test.go TestPerformancePollInterval",
		Notes:     "advancing the manual clock by the poll interval triggers a tick and lands a passing segment",
	},
	{
		ID:        "L2-performance-multi-target-concurrency",
		WI:        1,
		Tests:     []string{"TestPerformanceMultiTargetConcurrency"},
		PRD:       []string{"REQ-targets-002", "REQ-targets-003", "REQ-observability-001"},
		Reference: "reference l2 performance_timeout_test.go TestPerformanceMultiTargetConcurrency",
		Notes:     "two targets triggered together process independently without one blocking the other",
	},
	{
		ID:        "L2-status-availability-slow-github",
		WI:        1,
		Tests:     []string{"TestStatusAvailabilityWhileGitHubRequestIsSlow"},
		PRD:       []string{"REQ-observability-001", "ref-prd-operations:REQ-operations-010"},
		Reference: "reference l2 status_availability_test.go TestStatusReturnsWhileGitHubRequestIsSlow",
		Notes:     "train.status returns within two seconds with snapshot data while a GitHub target head read is held open",
	},
	{
		ID:        "L2-caller-actions-slow-github",
		WI:        1,
		Tests:     []string{"TestCallerActionsWhileGitHubIsSlow"},
		PRD:       []string{"ref-prd-operations:REQ-operations-014", "REQ-checking-006", "REQ-checking-007", "REQ-checking-008", "REQ-targets-006", "REQ-targets-007", "REQ-queue-005"},
		Reference: "reference l2 caller_actions_test.go TestCallerActionsWhileGitHubIsSlow",
		Notes:     "pause, resume, accept, retry and cancel return within two seconds across tick, submit, landing push and rate-limit GitHub faults",
	},

	// WI2: retention, unknown landing and run-after-decision/void.
	{
		ID:        "L2-retention",
		WI:        2,
		Tests:     []string{"TestRetention"},
		PRD:       []string{"REQ-observability-003", "REQ-observability-005", "REQ-observability-009", "REQ-landing-009"},
		Reference: "reference l2 retention_test.go",
		Notes:     "retention cleanup deletes ended history and events, keeps active records, verifies retained event sequence and cursor bookkeeping through read-only internal storage checks, reads public segment state through train.segment, verifies cursor expiry and retained event content through observe.changes, reports contents and advances event ids; the full observe.changes and observe.report contracts are owned by the observe suite in unit 3.10",
	},
	{
		ID:        "L2-run-ending-after-decision",
		WI:        2,
		Tests:     []string{"TestRunEndingAfterDecision"},
		PRD:       []string{"REQ-checking-001", "REQ-checking-003", "REQ-observability-004"},
		Reference: "reference l2 run_after_decision_test.go",
		Notes:     "a workflow run finishing after its segment landed is backfilled, reported once and emits one run_finished event",
	},
	{
		ID:        "L2-run-appearing-after-void",
		WI:        2,
		Tests:     []string{"TestRunAppearingAfterVoid"},
		PRD:       []string{"REQ-checking-009", "REQ-landing-003", "REQ-observability-004"},
		Reference: "reference l2 run_after_void_test.go",
		Notes:     "a workflow run appearing after segment voiding is recorded, cancelled once, reported as zero runs and excluded from the wait histogram",
	},
	{
		ID:        "L2-unknown-landing-end-to-end",
		WI:        2,
		Tests:     []string{"TestUnknownLandingEndToEnd"},
		PRD:       []string{"REQ-landing-004", "ref-prd-operations:REQ-operations-007", "ref-prd-operations:REQ-operations-010"},
		Reference: "reference l2 unknown_landing_test.go",
		Notes:     "a lost PATCH response leaves landing unknown, refuses cancel and train.sync verifies the landing",
	},
	{
		ID:        "L2-unknown-landing-urgent-submit",
		WI:        2,
		Tests:     []string{"TestUnknownLandingUrgentSubmitResponses"},
		PRD:       []string{"REQ-queue-007", "REQ-queue-008", "ref-prd-operations:REQ-operations-007"},
		Reference: "reference test unknown_landing_responses_test.go urgent responses",
		Notes:     "urgent insert relative to an unknown landing segment returns 409 without voiding or accepts at its head idempotently",
	},
	{
		ID:        "L2-unknown-landing-cancel-later",
		WI:        2,
		Tests:     []string{"TestUnknownLandingCancelLaterSegmentSucceeds"},
		PRD:       []string{"REQ-queue-005", "REQ-queue-006", "ref-prd-operations:REQ-operations-007"},
		Reference: "reference test unknown_landing_responses_test.go cancel responses",
		Notes:     "cancelling a segment after an unknown landing segment succeeds",
	},
	{
		ID:        "L2-unknown-landing-pause-segment",
		WI:        2,
		Tests:     []string{"TestUnknownLandingPauseReportsSegmentID"},
		PRD:       []string{"REQ-targets-006", "REQ-observability-001", "ref-prd-operations:REQ-operations-007"},
		Reference: "reference test unknown_landing_responses_test.go pause responses",
		Notes:     "pause reports the unknown landing segment id until resolution",
	},
	{
		ID:        "L2-unknown-landing-local-git-ancestry",
		WI:        2,
		Tests:     []string{"TestUnknownLandingLocalGitAncestry"},
		PRD:       []string{"REQ-landing-004", "REQ-landing-005", "ref-prd-operations:REQ-operations-007"},
		Reference: "reference train unknown_landing_test.go real-git ancestry subtests",
		Notes:     "ancestry prefers local git ahead/behind relations and falls back to GitHub compare when local commits are missing",
	},

	// WI3: resource contention, ordering and growth.
	{
		ID:        "L2-resources-multi-target-contention",
		WI:        3,
		Tests:     []string{"TestResourcesMultiTargetContention"},
		PRD:       []string{"REQ-queue-002", "REQ-landing-001", "REQ-observability-001", "REQ-observability-002"},
		Reference: "reference l2 resources_test.go TestResourcesMultiTargetContention",
		Notes:     "concurrent cross-target requests never oversell capacity and releasing capacity starts the waiting target",
	},
	{
		ID:        "L2-resources-admission-ordering",
		WI:        3,
		Tests:     []string{"TestResourcesAdmissionOrdering"},
		PRD:       []string{"REQ-queue-002", "REQ-queue-007", "REQ-targets-006", "REQ-targets-007", "REQ-observability-002"},
		Reference: "reference l2 resources_test.go TestResourcesAdmissionOrdering",
		Notes:     "urgent segments start first, then earlier accepted_at, with pause and resume gating",
	},
	{
		ID:        "L2-resources-self-hosted-capacity",
		WI:        3,
		Tests:     []string{"TestResourcesSelfHostedCapacity"},
		PRD:       []string{"REQ-observability-001", "REQ-observability-002", "ref-prd-operations:REQ-operations-008"},
		Reference: "derived from reference l2 resources_test.go and observability views",
		Notes:     "scripted self-hosted runners drive capacity accounting, contention detail and multi-label pool conflicts",
	},
	{
		ID:        "L2-resources-project-isolation",
		WI:        3,
		Tests:     []string{"TestResourcesProjectIsolation"},
		PRD:       []string{"REQ-operations-002", "REQ-observability-001"},
		Reference: "derived from reference l2 resources_test.go and project isolation",
		Notes:     "capacity reservations stay scoped to one project and another project still starts its segment",
	},
	{
		ID:        "L2-resources-growth",
		WI:        3,
		Tests:     []string{"TestResourcesGrowth"},
		PRD:       []string{"REQ-observability-001", "REQ-observability-005", "REQ-observability-009"},
		Reference: "reference l2 performance_timeout_test.go TestPerformanceResourceGrowth",
		Notes:     "target and unlanded-segment state grows linearly in live heap and open descriptors across manual-clock batches",
	},

	// WI4: submit, cancel, pause/resume, retry, accept and given-up actions.
	{
		ID:        "L2-submit-accepted-at-utc",
		WI:        4,
		Tests:     []string{"TestSubmitAcceptedAtNonUTCClock"},
		PRD:       []string{"REQ-queue-001", "REQ-queue-010"},
		Reference: "reference l2 submit_accepted_at_test.go",
		Notes:     "normal and urgent submit start from a +08:00 FixedZone manual clock, serialize accepted_at as UTC RFC3339Nano ending in Z, and keep it byte-for-byte equal across submit, status and idempotent replay",
	},
	{
		ID:        "L2-cancel-returns-while-sync-slow",
		WI:        4,
		Tests:     []string{"TestCancelReturnsWhileSyncTargetHeadReadIsSlow"},
		PRD:       []string{"REQ-queue-005", "ref-prd-operations:REQ-operations-013", "ref-prd-operations:REQ-operations-014"},
		Reference: "reference l2 tick_reads_test.go TestCancelReturnsWhileSyncTargetHeadReadIsSlow",
		Notes:     "an HTTP cancel does not wait for a train.sync whose target head read is blocked by a GitHub request hook",
	},
	{
		ID:        "L2-pause-resume-path",
		WI:        4,
		Tests:     []string{"TestPauseResumeL2Path"},
		PRD:       []string{"REQ-targets-006", "REQ-targets-007", "REQ-observability-004"},
		Reference: "reference l2 caller_actions_test.go and target pause/resume paths",
		Notes:     "pause and resume over HTTP include idempotent pause, paused status, intake blocking and lifecycle events",
	},
	{
		ID:        "L2-retry-failed-segment",
		WI:        4,
		Tests:     []string{"TestRetryFailedSegmentL2Path"},
		PRD:       []string{"REQ-checking-006", "REQ-checking-010", "REQ-landing-001"},
		Reference: "reference l2 caller_actions_test.go and retry path",
		Notes:     "retrying a failed segment over HTTP reruns failed jobs and lands after the rerun passes",
	},
	{
		ID:        "L2-accept-failed-segment",
		WI:        4,
		Tests:     []string{"TestAcceptFailedSegmentL2Path"},
		PRD:       []string{"REQ-checking-007", "REQ-landing-001"},
		Reference: "reference l2 caller_actions_test.go and accept path",
		Notes:     "accepting a failed segment over HTTP records the accepted failure and lands it",
	},
	{
		ID:        "L2-given-up-abandoned-cancel",
		WI:        4,
		Tests:     []string{"TestGivenUpAbandonedCancelStillVoidsWithoutCancellationLog"},
		PRD:       []string{"REQ-queue-005", "REQ-queue-006", "ref-prd-operations:REQ-operations-013"},
		Reference: "reference l2 given_up_actions_test.go TestAbandonedCancelStillVoidsSegmentWithoutCancellationLog",
		Notes:     "a cancel whose caller disconnects after its transaction started still commits, voids the segment and logs no caller cancellation",
	},
	{
		ID:        "L2-given-up-canceled-pause",
		WI:        4,
		Tests:     []string{"TestGivenUpCanceledPauseStillApplies"},
		PRD:       []string{"REQ-targets-006", "ref-prd-operations:REQ-operations-013"},
		Reference: "reference l2 given_up_actions_test.go abandoned action family",
		Notes:     "a pause whose caller disconnects inside its transaction still commits and logs no caller cancellation",
	},
	{
		ID:        "L2-given-up-canceled-resume",
		WI:        4,
		Tests:     []string{"TestGivenUpCanceledResumeStillApplies"},
		PRD:       []string{"REQ-targets-007", "ref-prd-operations:REQ-operations-013"},
		Reference: "reference l2 given_up_actions_test.go abandoned action family",
		Notes:     "a resume whose caller disconnects inside its transaction still commits and logs no caller cancellation",
	},
	{
		ID:        "L2-given-up-canceled-retry",
		WI:        4,
		Tests:     []string{"TestGivenUpCanceledRetryStillApplies"},
		PRD:       []string{"REQ-checking-006", "ref-prd-operations:REQ-operations-013"},
		Reference: "reference l2 given_up_actions_test.go abandoned action family",
		Notes:     "a retry whose caller disconnects inside its transaction still commits and logs no caller cancellation",
	},
	{
		ID:        "L2-given-up-canceled-accept",
		WI:        4,
		Tests:     []string{"TestGivenUpCanceledAcceptStillApplies"},
		PRD:       []string{"REQ-checking-007", "ref-prd-operations:REQ-operations-013"},
		Reference: "reference l2 given_up_actions_test.go abandoned action family",
		Notes:     "an accept whose caller disconnects inside its transaction still commits and logs no caller cancellation",
	},
	{
		ID:        "L2-given-up-canceled-submit",
		WI:        4,
		Tests:     []string{"TestGivenUpCanceledSubmitStillAccepted"},
		PRD:       []string{"REQ-queue-001", "ref-prd-operations:REQ-operations-013"},
		Reference: "reference l2 given_up_actions_test.go abandoned action family",
		Notes:     "a submit whose caller disconnects inside its transaction still commits and logs no caller cancellation",
	},
	{
		ID:        "L2-segment-query",
		WI:        4,
		Tests:     []string{"TestSegmentQueryL2"},
		PRD:       []string{"REQ-queue-012", "REQ-checking-011", "REQ-observability-005"},
		Reference: "design-testing train.segment L2 rows",
		Notes:     "train.segment returns all six states, voided reason/detail/at, survives event retention cleanup, upgrade backfill carries retained void reason and at, and scopes foreign or missing ids to not-found",
	},
	{
		ID:        "L2-submit-window-claim-release",
		WI:        4,
		Tests:     []string{"TestSubmitWindowClaimReleaseL2"},
		PRD:       []string{"REQ-queue-015", "REQ-queue-016", "REQ-queue-017", "REQ-queue-018"},
		Reference: "design-testing submit window L2 rows",
		Notes:     "train.claim and train.release over MCP grant, queue, hand over and release a submit window, train.status submit_window lists the holder and waiter, and an HTTP claim without a session key returns no-session-key",
	},
	{
		ID:        "L2-submit-window-submit",
		WI:        4,
		Tests:     []string{"TestSubmitWindowSubmitL2"},
		PRD:       []string{"REQ-queue-019"},
		Reference: "design-testing submit window submit L2 row",
		Notes:     "a held submit window rejects another session's normal submit over MCP and HTTP with window_holder and next_base, the holder's accepted segments count against the window, and the last segment hands the window to the waiting session which then submits",
	},
	{
		ID:        "L2-target-routes-reserved-names",
		WI:        4,
		Tests:     []string{"TestTargetRoutesReservedNamesL2"},
		PRD:       []string{"REQ-targets-002", "REQ-targets-006", "REQ-targets-007", "REQ-observability-001"},
		Reference: "design-testing target named segments L2 row",
		Notes:     "a target named segments submits, answers all five target routes and MCP tools, is returned by observe.train and observe.changes, starts for another project, and foreign segment ids return not-found",
	},
}

var t3Absorptions = []t3Absorption{
	{
		Case:        "unknown_landing_responses",
		Reference:   "reference train unknown_landing_responses_test.go urgent, cancel and pause responses",
		Owner:       "3.9",
		PlannedTest: "TestUnknownLandingUrgentSubmitResponses, TestUnknownLandingCancelLaterSegmentSucceeds, TestUnknownLandingPauseReportsSegmentID, TestUnknownLandingEndToEnd in internal/testkit/l2/train",
		Notes:       "unit-level urgent/cancel/pause unknown-landing responses are absorbed by the L2 behavioral suite using the SandboxRepo bridge; not duplicated in L1",
	},
	{
		Case:        "unknown_landing_real_git_subtests",
		Reference:   "reference train unknown_landing_test.go TestTickAncestryPrefersLocalGitAndFallsBack and similar real-git subtests",
		Owner:       "3.9",
		PlannedTest: "TestUnknownLandingLocalGitAncestry in internal/testkit/l2/train",
		Notes:       "non-repo cases already migrated by local dedupe U2/WI3; remaining real-git ancestry subtests are absorbed by the L2 behavioral suite via SandboxRepo",
	},
	{
		Case:        "git_test_submit_canceled_during_fetch",
		Reference:   "reference train git_test.go TestSubmitCanceledDuringFetchDoesNotBlockActor",
		Owner:       "3.9",
		PlannedTest: "TestCancelReturnsWhileSyncTargetHeadReadIsSlow and TestCallerActionsWhileGitHubIsSlow in internal/testkit/l2/train",
		Notes:       "caller cancellation during slow GitHub calls and actor availability is absorbed by the L2 behavioral suite alongside given-up action coverage",
	},
	{
		Case:        "integration_and_mcp_dispatch",
		Reference:   "reference train integration_test.go and mcp_dispatch_test.go",
		Owner:       "3.8",
		PlannedTest: "L2 train contract/dispatch tests in internal/testkit/l2/train",
		Notes:       "MCP dispatch and HTTP/MCP integration contract cases are absorbed by unit 3.8 per its plan and not duplicated here",
	},
}

var expectedL2Tests = []string{
	"TestFailureTimeout",
	"TestObserveChangesWaitValidation",
	"TestPerformanceSubmitStartsCheck",
	"TestPerformancePollInterval",
	"TestPerformanceMultiTargetConcurrency",
	"TestStatusAvailabilityWhileGitHubRequestIsSlow",
	"TestCallerActionsWhileGitHubIsSlow",
	"TestRetention",
	"TestRunEndingAfterDecision",
	"TestRunAppearingAfterVoid",
	"TestUnknownLandingEndToEnd",
	"TestUnknownLandingUrgentSubmitResponses",
	"TestUnknownLandingCancelLaterSegmentSucceeds",
	"TestUnknownLandingPauseReportsSegmentID",
	"TestUnknownLandingLocalGitAncestry",
	"TestResourcesMultiTargetContention",
	"TestResourcesAdmissionOrdering",
	"TestResourcesSelfHostedCapacity",
	"TestResourcesProjectIsolation",
	"TestResourcesGrowth",
	"TestSubmitAcceptedAtNonUTCClock",
	"TestCancelReturnsWhileSyncTargetHeadReadIsSlow",
	"TestPauseResumeL2Path",
	"TestRetryFailedSegmentL2Path",
	"TestAcceptFailedSegmentL2Path",
	"TestGivenUpAbandonedCancelStillVoidsWithoutCancellationLog",
	"TestGivenUpCanceledPauseStillApplies",
	"TestGivenUpCanceledResumeStillApplies",
	"TestGivenUpCanceledRetryStillApplies",
	"TestGivenUpCanceledAcceptStillApplies",
	"TestGivenUpCanceledSubmitStillAccepted",
	"TestSegmentQueryL2",
	"TestSubmitWindowClaimReleaseL2",
	"TestSubmitWindowSubmitL2",
	"TestTargetRoutesReservedNamesL2",
}

// TestBehaviorMap checks that the behavior identifiers are unique, map every
// behavior test in this package to PRD references and existing Go test
// functions, and that the T3-marked reference case ownership is recorded.
func TestBehaviorMap(t *testing.T) {
	seen := make(map[string]struct{}, len(behaviorMap))
	testNames := make(map[string]string, len(behaviorMap))
	prdRefs := make(map[string]struct{})
	for _, entry := range behaviorMap {
		if strings.TrimSpace(entry.ID) == "" {
			t.Error("behavior entry has empty ID")
		}
		if _, duplicate := seen[entry.ID]; duplicate {
			t.Errorf("behavior ID %q is duplicated", entry.ID)
		}
		seen[entry.ID] = struct{}{}
		if entry.WI < 1 || entry.WI > 4 {
			t.Errorf("behavior %s WI = %d, want 1..4", entry.ID, entry.WI)
		}
		if len(entry.Tests) == 0 {
			t.Errorf("behavior %s has no tests", entry.ID)
		}
		for _, name := range entry.Tests {
			if !strings.HasPrefix(name, "Test") || strings.ContainsAny(name, " /\\") {
				t.Errorf("behavior %s test name %q is not a Go test name", entry.ID, name)
			}
			if previous, duplicate := testNames[name]; duplicate {
				t.Errorf("test %s is mapped to both %s and %s", name, previous, entry.ID)
			}
			testNames[name] = entry.ID
		}
		if len(entry.PRD) == 0 {
			t.Errorf("behavior %s has no PRD references", entry.ID)
		}
		for _, ref := range entry.PRD {
			if !validPRDReference(ref) {
				t.Errorf("behavior %s has malformed PRD reference %q", entry.ID, ref)
			}
			prdRefs[ref] = struct{}{}
		}
		if strings.TrimSpace(entry.Reference) == "" {
			t.Errorf("behavior %s has no reference", entry.ID)
		}
		if strings.TrimSpace(entry.Notes) == "" {
			t.Errorf("behavior %s has no notes", entry.ID)
		}
	}
	for _, want := range []string{
		"REQ-checking-004",
		"REQ-checking-007",
		"REQ-checking-009",
		"REQ-landing-004",
		"REQ-queue-007",
		"REQ-targets-006",
		"REQ-observability-009",
		"REQ-operations-002",
		"ref-prd-operations:REQ-operations-014",
	} {
		if _, ok := prdRefs[want]; !ok {
			t.Errorf("behavior map lacks expected PRD reference %q", want)
		}
	}
	if len(testNames) != len(expectedL2Tests) {
		t.Errorf("behavior map covers %d tests, want %d", len(testNames), len(expectedL2Tests))
	}
	sourceTests := sourceTestNames(t)
	for name := range testNames {
		if !sourceTests[name] {
			t.Errorf("behavior map names test %q that is not defined in this package", name)
		}
	}
	for _, name := range expectedL2Tests {
		if _, ok := testNames[name]; !ok {
			t.Errorf("behavior map lacks expected test %q", name)
		}
		if !sourceTests[name] {
			t.Errorf("expected test %q is not defined in this package", name)
		}
	}
}

func sourceTestNames(t *testing.T) map[string]bool {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("reading package directory: %v", err)
	}
	pattern := regexp.MustCompile(`(?m)^func (Test[A-Za-z0-9_]+)\(`)
	names := make(map[string]bool)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		data, err := os.ReadFile(entry.Name())
		if err != nil {
			t.Fatalf("reading %s: %v", entry.Name(), err)
		}
		for _, match := range pattern.FindAllStringSubmatch(string(data), -1) {
			names[match[1]] = true
		}
	}
	return names
}

func validPRDReference(ref string) bool {
	if strings.HasPrefix(ref, "ref-prd-operations:REQ-operations-") {
		suffix := strings.TrimPrefix(ref, "ref-prd-operations:REQ-operations-")
		return len(suffix) == 3 && allDigits(suffix)
	}
	for _, prefix := range []string{
		"REQ-queue-",
		"REQ-checking-",
		"REQ-landing-",
		"REQ-targets-",
		"REQ-observability-",
		"REQ-operations-",
	} {
		if suffix, ok := strings.CutPrefix(ref, prefix); ok {
			return len(suffix) == 3 && allDigits(suffix)
		}
	}
	return false
}

func allDigits(value string) bool {
	if value == "" {
		return false
	}
	for index := 0; index < len(value); index++ {
		if value[index] < '0' || value[index] > '9' {
			return false
		}
	}
	return true
}

// TestBehaviorMapT3Absorption checks that the T3-marked reference cases owned
// by this unit are recorded with their absorbed L2 test names.
func TestBehaviorMapT3Absorption(t *testing.T) {
	required := []string{
		"unknown_landing_responses",
		"unknown_landing_real_git_subtests",
		"git_test_submit_canceled_during_fetch",
		"integration_and_mcp_dispatch",
	}
	seenCase := make(map[string]struct{}, len(t3Absorptions))
	for _, item := range t3Absorptions {
		seenCase[item.Case] = struct{}{}
		if strings.TrimSpace(item.Reference) == "" || strings.TrimSpace(item.PlannedTest) == "" || strings.TrimSpace(item.Notes) == "" {
			t.Errorf("T3 absorption %s is missing reference, planned test or notes", item.Case)
		}
		switch item.Owner {
		case "3.8", "3.9", "3.11", "existing":
		default:
			t.Errorf("T3 absorption %s has unexpected owner %q", item.Case, item.Owner)
		}
		if item.Owner == "3.9" && !strings.Contains(item.PlannedTest, "TestUnknownLanding") &&
			!strings.Contains(item.PlannedTest, "TestCancel") {
			t.Errorf("T3 absorption %s owned by 3.9 lacks L2 behavior test names: %q", item.Case, item.PlannedTest)
		}
	}
	for _, want := range required {
		if _, ok := seenCase[want]; !ok {
			t.Errorf("T3 absorption list lacks %q", want)
		}
	}
}

// TestBehaviorMapPackageHygiene checks that the behavior suite files use only
// the shared testkit fixtures and the apperr/urn:devflow: contract, with no
// legacy merge-train fixtures, error types or pre-rename metric names.
func TestBehaviorMapPackageHygiene(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("reading package directory: %v", err)
	}
	forbidden := []string{
		"urn:merge-" + "train:",
		"internal/" + "problem",
		"merge_" + "train_",
		"testkit/" + "suites",
		"suites/" + "l2",
		"testGit" + "Repo",
		"mcp__merge-" + "train__",
		"internal/" + "modcontract",
		"internal/" + "version",
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, "_test.go") || name == "behavior_map_test.go" {
			continue
		}
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("reading %s: %v", name, err)
		}
		text := stripNegativeListLiterals(t, name, data)
		for _, marker := range forbidden {
			if strings.Contains(text, marker) {
				t.Errorf("%s contains legacy marker %q", name, marker)
			}
		}
	}
}

// stripNegativeListLiterals blanks string literals that belong to a test's
// forbidden-name or negative-case list, so tests asserting the absence of
// legacy names do not trip the package hygiene scan.
func stripNegativeListLiterals(t *testing.T, name string, data []byte) string {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, data, 0)
	if err != nil {
		t.Fatalf("parsing %s: %v", name, err)
	}
	var spans [][2]int
	blankComposite := func(expr ast.Expr) {
		lit, ok := expr.(*ast.CompositeLit)
		if !ok {
			return
		}
		ast.Inspect(lit, func(node ast.Node) bool {
			basic, ok := node.(*ast.BasicLit)
			if !ok || basic.Kind != token.STRING {
				return true
			}
			spans = append(spans, [2]int{
				fset.Position(basic.Pos()).Offset,
				fset.Position(basic.End()).Offset,
			})
			return false
		})
	}
	ast.Inspect(file, func(node ast.Node) bool {
		switch typed := node.(type) {
		case *ast.RangeStmt:
			if isNegativeListName(typed.Key) || isNegativeListName(typed.Value) {
				blankComposite(typed.X)
			}
		case *ast.AssignStmt:
			for i, lhs := range typed.Lhs {
				if isNegativeListName(lhs) && i < len(typed.Rhs) {
					blankComposite(typed.Rhs[i])
				}
			}
		case *ast.ValueSpec:
			for i, ident := range typed.Names {
				if isNegativeListName(ident) && i < len(typed.Values) {
					blankComposite(typed.Values[i])
				}
			}
		case *ast.KeyValueExpr:
			if isNegativeListName(typed.Key) {
				blankComposite(typed.Value)
			}
		}
		return true
	})
	out := append([]byte(nil), data...)
	for _, span := range spans {
		for i := span[0]; i < span[1] && i < len(out); i++ {
			if out[i] != '\n' {
				out[i] = ' '
			}
		}
	}
	return string(out)
}

func isNegativeListName(expr ast.Expr) bool {
	ident, ok := expr.(*ast.Ident)
	if !ok {
		return false
	}
	name := strings.ToLower(ident.Name)
	for _, word := range []string{"forbidden", "banned", "disallowed", "denied", "negative", "legacy", "excluded"} {
		if strings.Contains(name, word) {
			return true
		}
	}
	return false
}
