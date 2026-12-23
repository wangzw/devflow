.PHONY: check check-skill check-docs check-repo check-go check-go-groups check-go-static \
	check-go-external check-go-ledger check-go-scenarios check-go-l1 check-go-l2 check-go-l2-dashboard-1 check-go-l2-dashboard-2 check-go-l2-train check-go-l2-rest check-go-l3 check-go-l3-1 check-go-l3-2 check-go-services check-go-observe check-go-train check-train-contract check-go-perf-notice \
	perf check-commits release-binaries evals \
	mermaid-cli-version golangci-lint-version actionlint-version shellcheck-version shellcheck-sha256
.NOTPARALLEL: check

# CI reads these versions and checksums through the matching *-version and *-sha256 targets to install the tools.
MERMAID_CLI_VERSION := 12.2.0
GOLANGCI_LINT_VERSION := 2.15.0
ACTIONLINT_VERSION := 1.7.12
SHELLCHECK_VERSION := 0.9.0
SHELLCHECK_SHA256 := 700324c6dd0ebea0117591c6cc9d7350d9c7c5c287acbad7630fa17b1d4d9e2f

# Extra go test flags, for example GO_TEST_FLAGS="-p=4 -parallel=4" to limit concurrency.
GO_TEST_FLAGS ?=

check: check-skill check-docs check-repo check-go

evals:
	go run ./internal/testkit/evals/cmd/evals run $(EVALS_ARGS)

check-skill:
	skills/devflow-workflow/scripts/tests/run.sh
	skills/devflow-workflow/scripts/tests/plan-history.sh
	yq eval '.' skills/devflow-workflow/rules.yaml >/dev/null
	python3 -I -m json.tool skills/devflow-workflow/assets/mcp.json >/dev/null
	tools/check-skill-text.sh
	tools/check-skill-text-test.sh

check-docs:
	tools/check-mermaid.sh docs skills

check-repo:
	shellcheck skills/devflow-workflow/scripts/cr.sh skills/devflow-workflow/scripts/plan-history.sh skills/devflow-workflow/scripts/tests/run.sh skills/devflow-workflow/scripts/tests/plan-history.sh tools/*.sh
	tools/build-release-test.sh
	tools/release-test.sh
	actionlint -ignore 'label "ubuntu-26.04" is unknown'
	tools/check-go-groups.sh
	@tracked="$$(git ls-files --cached -- .mcp.json .merge-train)" || exit 1; \
	if [ -n "$$tracked" ]; then \
	  printf '%s\n' "These local files must not be tracked by git:" "$$tracked" >&2; \
	  exit 1; \
	fi
	tools/check-coverage.py

check-go: check-go-static
	@pkgs="$$(go list ./... | grep -v '/internal/testkit/perf')" || exit 1; \
	go test -race -count=1 $(GO_TEST_FLAGS) $$pkgs
	go test -race -count=1 $(GO_TEST_FLAGS) ./internal/testkit/perf/...
	go test -count=1 $(GO_TEST_FLAGS) ./internal/testkit/perf/...
	go test -count=1 ./internal/testkit/l2/notices/... -run '^TestNoticeList$$'

# CI runs the check-go-* targets as parallel jobs; check-go remains the full local check.
check-go-groups:
	tools/check-go-groups.sh

check-go-static:
	@files="$$(git ls-files --cached --others --exclude-standard -- '*.go')" || exit 1; \
	existing=""; \
	for file in $$files; do \
	  if [ -e "$$file" ]; then \
	    existing="$$existing $$file"; \
	  fi; \
	done; \
	if [ -n "$$existing" ]; then \
	  unformatted="$$(gofmt -l $$existing)" || exit 1; \
	  if [ -n "$$unformatted" ]; then \
	    printf '%s\n' "These Go files are not formatted with gofmt:" "$$unformatted" >&2; \
	    exit 1; \
	  fi; \
	fi
	go mod tidy -diff
	golangci-lint run
	go build ./...
	go vet -tags perf ./internal/testkit/perf/...

check-go-external:
	go test -race -count=1 $(GO_TEST_FLAGS) ./internal/external/...

check-go-ledger:
	go test -race -count=1 -timeout 5m $(GO_TEST_FLAGS) ./internal/ledger/... ./internal/reconcile/... ./internal/dbtx/...

check-go-scenarios:
	go test -race -count=1 -timeout 8m $(GO_TEST_FLAGS) ./internal/testkit/scenarios/...

check-go-l1:
	go test -race -count=1 $(GO_TEST_FLAGS) ./internal/testkit/l1/...

check-go-l2:
	go test -race -count=1 $(GO_TEST_FLAGS) ./internal/testkit ./internal/testkit/l2/... ./internal/testkit/sandbox ./internal/testkit/dbtest ./internal/testkit/fakegithub ./internal/testkit/testclock ./internal/testkit/evals/...

check-go-l2-dashboard-1:
	go test -race -count=1 -timeout 8m $(GO_TEST_FLAGS) ./internal/testkit/l2/dashboard -run '^(TestDashboardConcurrentRequests|TestDataNoProjects|TestDataReconcileAnomalyLifetime|TestDataStats|TestDataTelemetryMarker|TestDataTelemetryRenameAndCrossProject|TestDataTelemetryStaleBeforeReRegistration|TestDataWaits|TestPageAutoRefresh|TestPageContentSecurityPolicy|TestPageLocalTimeUsesBrowserTimezone|TestPageSectionOrder|TestPageWaits|TestReplayErrorsProblems|TestReplayPageBoardedApprovedPhase|TestReplayPageBusyLevelsSample|TestReplayPageEntryStatesAndAddress|TestReplayPageEventsAndFilters|TestReplayPagePlaybackJumpsAndCounts|TestReplayPageWaitOverlay|TestReplayPagingSessionLimits|TestReplayRetentionLongerRetentionKeepsWatermark|TestReplayTimelineDataSide|TestReplayTimelineDecisionCorrections|TestReplayTimelineEventCauses|TestReplayTimelineSessionSources|TestReportedContentQueryFailureDoesNotCache|TestReportedContentRealSQLDeleteAndWorkItems|TestReportedContentZeroValues)$$'

check-go-l2-dashboard-2:
	go test -race -count=1 -timeout 8m $(GO_TEST_FLAGS) ./internal/testkit/l2/dashboard -run '^(TestDashboardConcurrentWrites|TestDataAnomalies|TestDataOverview|TestPageBoardedUnit|TestPageConvergence|TestPageConvergenceDelayedInitialObserveRefresh|TestPageOverviewCountsAndNavigation|TestPageReadOnlyClicks|TestPageServiceStopped|TestPageTelemetryMarker|TestReplayDetailsPagingAndAttrs|TestReplayPageReadOnly|TestReplayPageRegisteredCauses|TestReplayPagingEventLimits|TestReplayPagingSessionContinuationSkipsExcludedWaitSession|TestReplayRetentionBoundaryAndGaps|TestReplayRetentionBoundarySplits|TestReplayRetentionBucketOrigin|TestReplayRetentionDropsAndLocalDays|TestReplayRetentionLegacyUpgradeLayouts|TestReplayRetentionMidnightWatermark|TestReplayTimelineExplicitRange|TestReplayTimelineReworkInitial|TestReportedContentCacheConcurrentInvalidation|TestReportedContentCacheInvalidation|TestReportedContentData|TestReportedContentFingerprintInputs|TestReportedContentPage)$$'

check-go-l2-train:
	go test -race -count=1 -timeout 8m $(GO_TEST_FLAGS) ./internal/testkit/l2/train

check-go-l2-rest:
	go test -race -count=1 -timeout 8m $(GO_TEST_FLAGS) ./internal/testkit ./internal/testkit/l2/contract ./internal/testkit/l2/notices ./internal/testkit/l2/observe ./internal/testkit/l2/query ./internal/testkit/l2/session ./internal/testkit/l2/stats ./internal/testkit/l2/telemetry ./internal/testkit/sandbox ./internal/testkit/dbtest ./internal/testkit/fakegithub ./internal/testkit/testclock ./internal/testkit/evals/...

check-go-services:
	go test -race -count=1 -timeout 8m $(GO_TEST_FLAGS) ./cmd/devflow ./internal/apperr ./internal/clock ./internal/dashboard ./internal/host ./internal/notify/... ./internal/peers/... ./internal/session ./internal/stats/... ./internal/telemetry ./internal/testkit/browser ./internal/worker

# Full local target; kept for package ownership and local full runs. Not used by CI.
check-go-l3:
	go test -race -count=1 $(GO_TEST_FLAGS) ./internal/host/l3

check-go-l3-1:
	go test -race -count=1 -timeout 8m $(GO_TEST_FLAGS) ./internal/host/l3 -run '^(TestBranchInvariants|TestCancelCascade|TestChildTestTimeoutKillsDevflowProcessGroup|TestCleanupFailurePaths|TestCleanupListenerProbeLinuxRetriesUntilClosed|TestCleanupProbeOutputRejectsProbeErrors|TestConcurrentSubmitStaleBaseLinearAndBranchInvariants|TestCrashRecoveryCancelRun|TestCrashRecoveryInactiveCheckRequestCreate|TestDormantTrainPendingUnavailableMigration|TestDynamicTargetsAutoRegistrationAndDisallowed|TestDynamicTargetsBranchRemovalLifecycle|TestDynamicTargetsRecoveryFirstCall|TestExternalChangeVoidsOpenSegments|TestHTTPWatchCloseCancelUnregistersWatchers|TestHTTPWatchEventStreamStopDrainWithinFiveSeconds|TestHTTPWatchEventStreamWriteFailureUnregisters|TestHTTPWatchWriteFailureUnregistersWatcher|TestIsolationGlobalDirectoriesAndRelocation|TestMCPEventStreamActiveAndEventCursor|TestMCPEventStreamAutoRegisterDeletionAndIsolation|TestMCPEventStreamConcurrentSubmitArrivesOnce|TestMCPEventStreamCursorExpiredAndCleanedPosition|TestMCPEventStreamRestartKeepsCursor|TestMCPEventStreamTrimmedEventAndEventsPages|TestOldStateNotImported|TestProcessConfigTrainObserveDefaultsMatrix|TestProcessStartReadyStopWithCompetingListener|TestProcessVersion|TestRestartDowntimeChanges|TestRestartSIGKILLDuringRegistrations|TestRestartSecondSignal|TestRestartSessionAfterRestartWithCompetingListener|TestRestartStopDuringFetch|TestStartupCompetingServiceFailureMatchesCompetingReplies|TestStartupEnvironmentIgnored|TestStartupHostGuard|TestStartupProjectAddServiceNotRunningCompetingAfterCheck|TestStartupProjectAddServiceNotRunningCompetingHangingConnection|TestStartupServeOccupiedPortWithCompetingListener|TestStartupSingleton|TestStartupStaleLockAfterSIGKILL|TestStatsCLIOutputsAndOrigins|TestTrainFixtureConfigAndBridge|TestTrainFixtureTwoProjectIsolation|TestTrainHostConfigBoundaryValues|TestTrainHostDaemonManagedAndLayout|TestTrainHostDefaultEnabledStartup|TestTrainHostDisabledWithOverrides|TestTrainHostExistingBaselineDefaultStart|TestTrainHostHTTPProjectScope|TestTrainHostHealthReadyAndLegacyTools|TestTrainHostLazyAuth|TestTrainHostLockAndMigrate|TestTrainHostMigrateBackupAndFailure|TestTrainHostObserveRequiresTrainConfigError|TestTrainHostOpenAPIAndMCPTools|TestUnrelatedWorkflow|TestUpgradeCorruptDatabaseRebuildsLedger|TestUrgentInsertAtTargetHeadVoidsOpenQueue|TestWriteTimeoutWatchAndLongPoll)$$'

check-go-l3-2:
	go test -race -count=1 -timeout 8m $(GO_TEST_FLAGS) ./internal/host/l3 -run '^(TestAcceptFailure|TestCleanupFailureProbe|TestCleanupListenerProbeLinuxCheckDetectsOpenListener|TestCleanupListenerProbeLinuxRejectsInodeReadError|TestCleanupListenerProbePortableCheck|TestCleanupListenerProbeRejectsEmptyInodeSet|TestCrashRecoveryCheckRequestCreate|TestCrashRecoveryLandNotApplied|TestCrashRecoveryLandWalkthrough|TestCrashRecoveryLandingCleanupActions|TestCrashRecoveryPreservesAcceptedSegments|TestCrashRecoveryRerunFailedJobs|TestDynamicTargetsMaxTargets|TestEventStreamIdleWakesOnSubmitCancelLand|TestIsolationLoopbackOnlyListening|TestIsolationNoGitHubCredentials|TestL3ChildLeakProbe|TestMCPEventStreamCloseCancel|TestMCPEventStreamProtocolHeadersAndRefusals|TestMCPEventStreamReconnectMissedOnce|TestMCPEventStreamSegmentFilter|TestMCPEventStreamSlowConsumer|TestMCPReconnectOverflowTailLoss|TestMCPWatchMetricsExcludeSubscription|TestMCPWatchMetricsExcludeWatch|TestNonFastForwardLandingConflictReconciles|TestNormalJourney|TestPauseResumeKeepsBreakage|TestPauseResumePauseIntakeSchedulingAndLanding|TestProcessBinaryRaceBuild|TestProcessConfig|TestProcessDefaultTrainObserveStartup|TestProcessDiscardKeepsCleanupPathOnKillTimeout|TestProcessEarlyExit|TestProcessInterrupt|TestProcessStartReadyStop|TestReportPerformance|TestResourcesCrossTargetCapacity|TestRestartDrainTimeout|TestRestartLandingAfterSessionsExit|TestRestartSameAddressRefusesOccupiedPort|TestRestartSessionAfterRestart|TestRetryFailure|TestRunFollowupMetricsAllowWorkflowRunAttempt|TestStartupConfigErrors|TestStartupEnvironmentIgnoredWithCompetingListener|TestStartupLockBeforeConfig|TestStartupPortInUse|TestStartupProjectAddServiceNotRunning|TestStartupProjectAddServiceNotRunningWithCompetingListener|TestStartupProjectAddSuccess|TestStartupRulesFile|TestStatsCLIErrorsWithoutService|TestTelemetryReceiveRestartAndCorruption|TestTrainFixtureProcessLifecycle|TestTrainHostConfigErrorsMatrix|TestTrainHostDisabledDefaultBaseline|TestTrainHostDisabledMigrateAndFingerprint|TestTrainHostEnabledThenDisabledDormantSchema|TestTrainHostGracefulShutdownAndSecondSignal|TestTrainHostVersion|TestTrainMCPEventStreamFixtureHelpers|TestTrainProjectIsolation|TestUpgradeDurableSnapshotComparison|TestUpgradeInstanceCleanupProbeWithCompetingListener|TestUpgradeMigrationFailureResumes|TestUpgradeUnknownMigrationRejected|TestUrgentInsertionAndBreakageLifecycle)$$'

check-go-observe:
	go test -race -count=1 $(GO_TEST_FLAGS) ./internal/observe/... ./internal/metrics/...

check-go-train:
	go test -race -count=1 -timeout 6m $(GO_TEST_FLAGS) ./internal/train/...

check-train-contract:
	go test -race -count=1 $(GO_TEST_FLAGS) ./internal/train -run '^TestTrainContractPreflight$$'

check-go-perf-notice:
	go test -race -count=1 $(GO_TEST_FLAGS) ./internal/testkit/perf/...
	go test -count=1 $(GO_TEST_FLAGS) ./internal/testkit/perf/...
	go test -count=1 ./internal/testkit/l2/notices/... -run '^TestNoticeList$$'

perf:
	go test -tags perf -count=1 -timeout 45m -v ./internal/testkit/perf/...

check-commits:
	@if [ -z '$(BASE)' ]; then \
	  echo "Usage: make check-commits BASE=<base commit>" >&2; \
	  exit 2; \
	fi
	tools/check-commits.sh '$(BASE)'

release-binaries:
	tools/build-release.sh '$(VERSION)' '$(OUT)'

mermaid-cli-version:
	@printf '%s\n' '$(MERMAID_CLI_VERSION)'

golangci-lint-version:
	@printf '%s\n' '$(GOLANGCI_LINT_VERSION)'

actionlint-version:
	@printf '%s\n' '$(ACTIONLINT_VERSION)'

shellcheck-version:
	@printf '%s\n' '$(SHELLCHECK_VERSION)'

shellcheck-sha256:
	@printf '%s\n' '$(SHELLCHECK_SHA256)'
