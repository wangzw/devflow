package l1train

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
)

// behaviorEntry records one train L1 behavior mapped for unit 3.15. Tests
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
// task-3-gap-checklist.md. Owner is this unit ("3.7"), another Task 3 unit
// ("3.8", "3.9", "3.11"), or "existing" when current coverage already
// satisfies the case without copying train-package git helpers.
type t3Absorption struct {
	Case        string
	Reference   string
	Owner       string
	PlannedTest string
	Notes       string
}

var behaviorMap = []behaviorEntry{
	// WI2: checks sources and required selection.
	{
		ID:        "L1-checks-sources-plan-unavailable-protection",
		WI:        2,
		Tests:     []string{"TestChecksSourcesPlanUnavailableProtection"},
		PRD:       []string{"REQ-checking-002", "REQ-checking-003"},
		Reference: "reference l1 checks_sources_test.go",
		Notes:     "plan-limited protection 403 falls back to ruleset required checks without failing the tick",
	},
	{
		ID:        "L1-checks-sources-union-and-single-sources",
		WI:        2,
		Tests:     []string{"TestChecksSourcesUnionAndSingleSources"},
		PRD:       []string{"REQ-checking-001", "REQ-checking-002", "REQ-checking-003"},
		Reference: "reference l1 checks_sources_test.go",
		Notes:     "branch protection only, ruleset only, and union in both directions",
	},
	{
		ID:        "L1-checks-binding-and-commit-status-identity",
		WI:        2,
		Tests:     []string{"TestChecksBindingAndCommitStatusIdentity"},
		PRD:       []string{"REQ-checking-002", "REQ-checking-003"},
		Reference: "reference l1 checks_sources_test.go",
		Notes:     "app-bound required checks, unbound check runs and commit status identity",
	},
	{
		ID:        "L1-checks-query-latest-filter",
		WI:        2,
		Tests:     []string{"TestChecksQueryFilterUsesLatest"},
		PRD:       []string{"REQ-checking-002", "REQ-checking-004"},
		Reference: "reference l1 checks_sources_test.go",
		Notes:     "latest check run selection by started time overrides older results",
	},
	{
		ID:        "L1-checks-segment-target-rules",
		WI:        2,
		Tests:     []string{"TestChecksSegmentAndTargetRules"},
		PRD:       []string{"REQ-checking-002", "REQ-targets-002"},
		Reference: "derived from reference l1 checks_sources_test.go",
		Notes:     "target branch rule sources and segment head selection stay target-scoped",
	},

	// WI3: database constraints and project isolation.
	{
		ID:        "L1-db-schema-metadata",
		WI:        3,
		Tests:     []string{"TestDBConstraintsSchemaMetadata"},
		PRD:       []string{"ref-prd-operations:REQ-operations-007"},
		Reference: "reference l1 db_constraints_test.go",
		Notes:     "schema tables, columns, unique/partial indexes and foreign keys via Harness.DB",
	},
	{
		ID:        "L1-db-partial-unique-and-runtime-dedup",
		WI:        3,
		Tests:     []string{"TestDBPartialUniqueAndRuntimeDedup"},
		PRD:       []string{"ref-prd-operations:REQ-operations-007"},
		Reference: "reference l1 db_constraints_test.go",
		Notes:     "branch reuse after a segment ends and repeated observation dedup",
	},
	{
		ID:        "L1-db-cascade-cleanup",
		WI:        3,
		Tests:     []string{"TestDBCascadeCleanupDeletesChildren"},
		PRD:       []string{"ref-prd-operations:REQ-operations-007", "REQ-observability-009"},
		Reference: "reference l1 db_constraints_test.go",
		Notes:     "retention cleanup deletes runs, check runs and failures with their segment",
	},
	{
		ID:        "L1-db-event-sequence-survives-cleanup",
		WI:        3,
		Tests:     []string{"TestDBEventSequenceSurvivesCleanup"},
		PRD:       []string{"REQ-observability-009", "ref-prd-operations:REQ-operations-007"},
		Reference: "reference l1 db_constraints_test.go",
		Notes:     "event ids and target cursor continue after event retention cleanup",
	},
	{
		ID:        "L1-db-project-isolation",
		WI:        3,
		Tests:     []string{"TestDBProjectIsolation"},
		PRD:       []string{"REQ-operations-002"},
		Reference: "derived from reference l1 db_constraints_test.go and project isolation",
		Notes:     "two projects with identical target, branch and GitHub run ids stay isolated",
	},

	// WI4: failure evidence.
	{
		ID:        "L1-failure-evidence-log-formats",
		WI:        4,
		Tests:     []string{"TestFailureEvidenceLogFormats"},
		PRD:       []string{"REQ-checking-005"},
		Reference: "reference l1 failure_evidence_test.go",
		Notes:     "failed test extraction from job log formats",
	},
	{
		ID:        "L1-failure-evidence-tail-truncated",
		WI:        4,
		Tests:     []string{"TestFailureEvidenceTailTruncatesToOneMiB"},
		PRD:       []string{"REQ-checking-005"},
		Reference: "reference l1 failure_evidence_test.go",
		Notes:     "job log tail truncated to one MiB",
	},
	{
		ID:        "L1-failure-evidence-dedup-and-limit",
		WI:        4,
		Tests:     []string{"TestFailureEvidenceDedupAndLimit"},
		PRD:       []string{"REQ-checking-005"},
		Reference: "reference l1 failure_evidence_test.go",
		Notes:     "duplicate failed test names removed and capped at fifty",
	},
	{
		ID:        "L1-failure-evidence-diff-files-capped",
		WI:        4,
		Tests:     []string{"TestFailureEvidenceDiffFilesCappedInEvent"},
		PRD:       []string{"REQ-checking-005"},
		Reference: "reference l1 failure_evidence_test.go",
		Notes:     "changed files relative to base capped in event payload",
	},
	{
		ID:        "L1-failure-evidence-no-match-metadata",
		WI:        4,
		Tests:     []string{"TestFailureEvidenceNoMatchPreservesMetadata"},
		PRD:       []string{"REQ-checking-005"},
		Reference: "reference l1 failure_evidence_test.go",
		Notes:     "unmatched log lines preserve job and conclusion metadata",
	},
	{
		ID:        "L1-failure-evidence-missing-diff-fallback",
		WI:        4,
		Tests:     []string{"TestFailureEvidenceMissingDiffFallback"},
		PRD:       []string{"REQ-checking-005"},
		Reference: "reference l1 failure_evidence_test.go (missing diff path)",
		Notes:     "missing diff boundary warning and fallback evidence",
	},

	// WI5: GitHub faults and unreachable behavior.
	{
		ID:        "L1-github-faults-5xx-retains-and-resumes",
		WI:        5,
		Tests:     []string{"TestGitHubFaults5xxRetainsAndResumes"},
		PRD:       []string{"ref-prd-operations:REQ-operations-008", "ref-prd-operations:REQ-operations-010"},
		Reference: "reference l1 github_faults_test.go",
		Notes:     "transient 5xx retains checking state and resumes to landing",
	},
	{
		ID:        "L1-github-faults-auth-error",
		WI:        5,
		Tests:     []string{"TestGitHubFaultsAuthErrorRetainsAndResumes"},
		PRD:       []string{"ref-prd-operations:REQ-operations-008", "ref-prd-operations:REQ-operations-010"},
		Reference: "reference l1 github_faults_test.go auth fault kind",
		Notes:     "FakeGitHub.Fail auth maps to auth-error 502, retains checking state and resumes landing",
	},
	{
		ID:        "L1-github-faults-page-failure",
		WI:        5,
		Tests:     []string{"TestGitHubFaultsPageFailureRetainsAndResumes"},
		PRD:       []string{"ref-prd-operations:REQ-operations-008", "ref-prd-operations:REQ-operations-010"},
		Reference: "reference l1 github_faults_test.go page-failure fault kind",
		Notes:     "FakeGitHub.Fail page-failure answers 502 after a full or 304-cached list page, retains checking state and resumes",
	},
	{
		ID:        "L1-github-faults-abnormal-pagination",
		WI:        5,
		Tests:     []string{"TestGitHubFaultsPageFailureBoundedAndResumes"},
		PRD:       []string{"ref-prd-operations:REQ-operations-008", "ref-prd-operations:REQ-operations-010"},
		Reference: "reference l1 github_faults_test.go page-failure via AbnormalPaginationAfter",
		Notes:     "abnormal pagination fails after the 50-page bound as a transient github-error, retains state and resumes",
	},
	{
		ID:        "L1-github-faults-429-rate-limit",
		WI:        5,
		Tests:     []string{"TestGitHubFaults429RateLimitRecoversToFailure"},
		PRD:       []string{"ref-prd-operations:REQ-operations-008", "ref-prd-operations:REQ-operations-010"},
		Reference: "reference l1 github_faults_test.go",
		Notes:     "rate limit maps to rate-limited, retains state, waits the Retry-After window and resumes to failure evidence",
	},
	{
		ID:        "L1-github-faults-action-backoff-windows",
		WI:        5,
		Tests:     []string{"TestGitHubFaultsActionRetryBackoffWindows"},
		PRD:       []string{"ref-prd-operations:REQ-operations-008", "ref-prd-operations:REQ-operations-010"},
		Reference: "derived from reference l1 github_faults_test.go action retry backoff",
		Notes:     "transient rerun action failure stays pending and retries only after the 1s then 2s backoff windows",
	},
	{
		ID:        "L1-github-faults-timeout-retains-and-resumes",
		WI:        5,
		Tests:     []string{"TestGitHubFaultsTimeoutRetainsAndResumes"},
		PRD:       []string{"ref-prd-operations:REQ-operations-008", "ref-prd-operations:REQ-operations-010"},
		Reference: "reference l1 github_faults_test.go",
		Notes:     "timeout retains accepted/checking state and resumes on manual clock",
	},
	{
		ID:        "L1-github-faults-required-checks-runners-rerun",
		WI:        5,
		Tests:     []string{"TestGitHubFaultsRequiredChecksRunnersAndRerun"},
		PRD:       []string{"ref-prd-operations:REQ-operations-008", "ref-prd-operations:REQ-operations-010"},
		Reference: "reference l1 github_faults_test.go",
		Notes:     "required checks, runner discovery and failed-job rerun under faults",
	},
	{
		ID:    "L1-github-unreachable-matrix",
		WI:    5,
		Tests: []string{"TestGitHubUnreachableMatrix"},
		PRD: []string{
			"ref-prd-operations:REQ-operations-008",
			"ref-prd-operations:REQ-operations-010",
			"ref-prd-operations:REQ-operations-013",
		},
		Reference: "reference l1 github_unreachable_test.go",
		Notes:     "read tools keep SQLite snapshots; reject/retain write actions consistently during outage",
	},

	// WI6: protection, rulesets and baseline 0912e662 required-check 422.
	{
		ID:        "L1-protection-rejects-landing",
		WI:        6,
		Tests:     []string{"TestProtectionRejectsLanding"},
		PRD:       []string{"REQ-checking-002"},
		Reference: "reference l1 protection_test.go",
		Notes:     "branch protection push restriction maps to branch-protected, keeps segment passed and retries to landing; design-testing records this L1 behavior without a dedicated feature PRD requirement",
	},
	{
		ID:        "L1-protection-required-check-422",
		WI:        6,
		Tests:     []string{"TestRequired422MapsBranchProtectedAndAcceptDoesNotBypass"},
		PRD:       []string{"REQ-checking-002", "REQ-checking-003", "REQ-checking-007"},
		Reference: "reference baseline 0912e662 required-check 422 behavior",
		Notes:     "Required status check 422 messages map to branch-protected; accept does not bypass protection",
	},

	// WI7: resources, capacity and admission matrix.
	{
		ID:        "L1-resources-capacity-formulas",
		WI:        7,
		Tests:     []string{"TestResourcesCapacityFormulas"},
		PRD:       []string{"REQ-observability-001", "REQ-observability-002"},
		Reference: "reference l1 resources_test.go",
		Notes:     "self-hosted, hosted and unlimited hosted availability formulas",
	},
	{
		ID:        "L1-resources-pending-visible",
		WI:        7,
		Tests:     []string{"TestResourcesPendingVisible"},
		PRD:       []string{"REQ-observability-001", "REQ-observability-002"},
		Reference: "reference l1 resources_test.go",
		Notes:     "pending reservations become visible when GitHub occupancy includes their jobs",
	},
	{
		ID:        "L1-resources-demand-per-pool",
		WI:        7,
		Tests:     []string{"TestResourcesDemandPerPool"},
		PRD:       []string{"REQ-observability-001", "REQ-observability-002"},
		Reference: "reference l1 resources_test.go",
		Notes:     "demand recorded per pool and applied to later admissions",
	},
	{
		ID:        "L1-resources-pending-expiry",
		WI:        7,
		Tests:     []string{"TestResourcesPendingExpiry"},
		PRD:       []string{"REQ-observability-001"},
		Reference: "reference l1 resources_test.go",
		Notes:     "pending reservations stay counted across polls, refresh on reconciliation and release on completion",
	},
	{
		ID:        "L1-resources-pool-conflict",
		WI:        7,
		Tests:     []string{"TestResourcesPoolConflict"},
		PRD:       []string{"REQ-observability-002"},
		Reference: "reference l1 resources_test.go",
		Notes:     "multi-pool runner and job labels block admission",
	},
	{
		ID:        "L1-resources-reservation-release",
		WI:        7,
		Tests:     []string{"TestResourcesReservationRelease"},
		PRD:       []string{"REQ-observability-001", "REQ-checking-001"},
		Reference: "reference l1 resources_test.go",
		Notes:     "reservations release on start failure, cancel and failed check completion",
	},
	{
		ID:        "L1-resources-restart-rebuild",
		WI:        7,
		Tests:     []string{"TestResourcesRestartRebuild"},
		PRD:       []string{"REQ-observability-001", "ref-prd-operations:REQ-operations-007"},
		Reference: "reference l1 resources_test.go",
		Notes:     "restart rebuilds pending and visible reservations and demand",
	},
	{
		ID:        "L1-resources-multi-target-admission",
		WI:        7,
		Tests:     []string{"TestResourcesMultiTargetAdmission"},
		PRD:       []string{"REQ-queue-002", "REQ-observability-002"},
		Reference: "derived from reference l1 resources_test.go",
		Notes:     "multi-target contention and admission ordering",
	},
	{
		ID:        "L1-resources-run-level-checks",
		WI:        7,
		Tests:     []string{"TestResourcesRunLevelChecks"},
		PRD:       []string{"REQ-observability-001", "REQ-checking-001"},
		Reference: "derived from reference l1 resources_test.go",
		Notes:     "run-level checks and self-hosted capacity labels",
	},
	{
		ID:        "L1-linear-hostile-git-config",
		WI:        7,
		Tests:     []string{"TestLinearHostileGitConfig"},
		PRD:       []string{"REQ-queue-004"},
		Reference: "reference train linear_test.go missing hostile-config case",
		Notes:     "real-git linear validation ignores hostile user/system config and ambient GIT_ environment",
	},
	{
		ID:        "L1-submit-window-expires-on-tick",
		WI:        7,
		Tests:     []string{"TestSubmitWindowExpiresOnTick"},
		PRD:       []string{"REQ-queue-020"},
		Reference: "design-testing submit window expiry L1 row",
		Notes:     "a held submit window with one of two segments submitted expires on a real tick, hands over to the waiting session, and the handed-over holder submits while the expired holder gets submit window is held",
	},
}

var t3Absorptions = []t3Absorption{
	{
		Case:        "unknown_landing_responses",
		Reference:   "reference train unknown_landing_responses_test.go",
		Owner:       "3.9",
		PlannedTest: "TestUnknownLanding... in internal/testkit/l2/train",
		Notes:       "unit-level urgent/cancel/pause unknown-landing responses are absorbed by the L2 behavioral suite (3.9 WI2) using SandboxRepo; not duplicated in L1",
	},
	{
		Case:        "unknown_landing_real_git_subtests",
		Reference:   "reference train unknown_landing_test.go TestTickAncestryPrefersLocalGitAndFallsBack and similar real-git subtests",
		Owner:       "3.9",
		PlannedTest: "TestUnknownLanding... in internal/testkit/l2/train",
		Notes:       "non-repo cases already migrated by local dedupe U2/WI3; remaining real-git subtests are absorbed by 3.9 WI2 via SandboxRepo",
	},
	{
		Case:        "git_test_context_deadline_and_background_pipe",
		Reference:   "reference train git_test.go TestGitFetchReturnsOnContextDeadlineWithSSHChild and TestGitCommandIgnoresBackgroundChildHoldingPipe",
		Owner:       "existing",
		PlannedTest: "covered by internal/external/git runner_test.go and remote_test.go",
		Notes:       "existing TestRunTimeout, TestRunWaitDelaySuccess, TestSSHHostCancelAndTimeout, TestSSHHostWaitDelaySuccess and fetch cancellation tests cover the child-pipe and deadline cases; no train-package git helper copied",
	},
	{
		Case:        "git_test_submit_canceled_during_fetch",
		Reference:   "reference train git_test.go TestSubmitCanceledDuringFetchDoesNotBlockActor",
		Owner:       "3.9",
		PlannedTest: "TestCancel... or TestCallerActions... in internal/testkit/l2/train",
		Notes:       "caller cancellation during fetch and actor availability is absorbed by 3.9 WI4 alongside given-up action coverage",
	},
	{
		Case:        "linear_fetch_local_and_rejections",
		Reference:   "reference train linear_test.go fetch, local repo, non-descendant, merge-commit, urgent metadata and git-failure cases",
		Owner:       "existing",
		PlannedTest: "covered by internal/external/segment_test.go and internal/train/submit_test.go",
		Notes:       "TestValidateSegmentLinearStates/FetchReadOnly/FetchFallback, TestSubmitValidateSegmentLinearStates and submit timeout tests already cover these; train-package git helpers are not copied",
	},
	{
		Case:        "linear_hostile_git_config",
		Reference:   "reference train linear_test.go TestLinearIgnoresHostileGitConfigAndEnvironment",
		Owner:       "3.7",
		PlannedTest: "TestLinearHostileGitConfig in this package",
		Notes:       "existing internal/external/git tests isolate env and hostile diff/blame config, but linear submit under hostile user/system config and ambient GIT_DIR/GIT_WORK_TREE remains a missing real-git case added to this package",
	},
	{
		Case:        "linear_git_failure_maps_github_error",
		Reference:   "reference train linear_test.go TestLinearGitFailureReturnsGitHubError",
		Owner:       "existing",
		PlannedTest: "covered by internal/external/segment_test.go and internal/train/submit_test.go",
		Notes:       "fetch failure and linear state mapping are covered at the external and train boundaries; no new L1 duplicate",
	},
	{
		Case:        "integration_and_mcp_dispatch",
		Reference:   "reference train integration_test.go and mcp_dispatch_test.go",
		Owner:       "3.8",
		PlannedTest: "L2 train contract/dispatch tests in internal/testkit/l2/train",
		Notes:       "MCP dispatch and HTTP/MCP integration contract cases are absorbed by unit 3.8 per its plan",
	},
	{
		Case:        "integration_l3_journeys",
		Reference:   "reference train integration_test.go L3 journey flows",
		Owner:       "3.11",
		PlannedTest: "TestNormalJourney... in internal/host/l3",
		Notes:       "remaining L3 journey flows from reference integration_test.go are absorbed by 3.11 L3 normal journeys; 3.8 owns the HTTP/MCP contract and dispatch portions",
	},
}

// TestHelperBehaviorMap checks that the behavior identifiers are unique, name
// Go tests in this package and carry PRD references, and that the T3-marked
// reference case ownership is recorded.
func TestHelperBehaviorMap(t *testing.T) {
	definedTests := packageTestFunctions(t)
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
		if entry.WI < 1 || entry.WI > 7 {
			t.Errorf("behavior %s WI = %d, want 1..7", entry.ID, entry.WI)
		}
		if len(entry.Tests) == 0 {
			t.Errorf("behavior %s has no tests", entry.ID)
		}
		for _, name := range entry.Tests {
			if !strings.HasPrefix(name, "Test") || strings.ContainsAny(name, " /\\") {
				t.Errorf("behavior %s test name %q is not a Go test name", entry.ID, name)
			}
			if _, ok := definedTests[name]; !ok {
				t.Errorf("behavior %s test %q is not defined in this package", entry.ID, name)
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
	}
	for _, want := range []string{
		"REQ-checking-002",
		"REQ-checking-005",
		"REQ-checking-007",
		"REQ-observability-001",
		"REQ-observability-002",
		"REQ-operations-002",
		"ref-prd-operations:REQ-operations-007",
		"ref-prd-operations:REQ-operations-008",
		"ref-prd-operations:REQ-operations-010",
	} {
		if _, ok := prdRefs[want]; !ok {
			t.Errorf("behavior map lacks expected PRD reference %q", want)
		}
	}
	for _, name := range []string{
		"TestChecksSourcesUnionAndSingleSources",
		"TestDBConstraintsSchemaMetadata",
		"TestFailureEvidenceLogFormats",
		"TestGitHubFaults5xxRetainsAndResumes",
		"TestProtectionRejectsLanding",
		"TestRequired422MapsBranchProtectedAndAcceptDoesNotBypass",
		"TestResourcesCapacityFormulas",
	} {
		if _, ok := testNames[name]; !ok {
			t.Errorf("behavior map lacks expected test %q", name)
		}
	}
}

func packageTestFunctions(t *testing.T) map[string]struct{} {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("reading package directory: %v", err)
	}
	fset := token.NewFileSet()
	defined := make(map[string]struct{})
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, parseErr := parser.ParseFile(fset, name, nil, 0)
		if parseErr != nil {
			t.Fatalf("parsing %s: %v", name, parseErr)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || !strings.HasPrefix(fn.Name.Name, "Test") {
				continue
			}
			defined[fn.Name.Name] = struct{}{}
		}
	}
	return defined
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

// TestHelperT3Absorption checks that every T3-marked reference item named by
// unit 3.7 has an explicit owner and that ownership is one of this unit, a
// later Task 3 unit, or verified existing coverage.
func TestHelperT3Absorption(t *testing.T) {
	required := []string{
		"unknown_landing_responses",
		"unknown_landing_real_git_subtests",
		"git_test_context_deadline_and_background_pipe",
		"git_test_submit_canceled_during_fetch",
		"linear_fetch_local_and_rejections",
		"linear_hostile_git_config",
		"linear_git_failure_maps_github_error",
		"integration_and_mcp_dispatch",
		"integration_l3_journeys",
	}
	seenCase := make(map[string]struct{}, len(t3Absorptions))
	for _, item := range t3Absorptions {
		seenCase[item.Case] = struct{}{}
		if strings.TrimSpace(item.Reference) == "" || strings.TrimSpace(item.PlannedTest) == "" || strings.TrimSpace(item.Notes) == "" {
			t.Errorf("T3 absorption %s is missing reference, planned test or notes", item.Case)
		}
		switch item.Owner {
		case "3.7", "3.8", "3.9", "3.11", "existing":
		default:
			t.Errorf("T3 absorption %s has unexpected owner %q", item.Case, item.Owner)
		}
	}
	for _, want := range required {
		if _, ok := seenCase[want]; !ok {
			t.Errorf("T3 absorption list lacks %q", want)
		}
	}
	for _, entry := range behaviorMap {
		if entry.ID == "L1-linear-hostile-git-config" {
			if len(entry.Tests) != 1 || entry.Tests[0] != "TestLinearHostileGitConfig" {
				t.Errorf("linear hostile config behavior tests = %v, want TestLinearHostileGitConfig", entry.Tests)
			}
		}
	}
}
