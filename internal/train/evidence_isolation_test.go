package train

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	github "github.com/wangzw/devflow/internal/external/github/rest"
)

type eiPair struct {
	t    *testing.T
	db   *gorm.DB
	envA *lcEnv
	envB *lcEnv
}

func newEIPair(t *testing.T) *eiPair {
	t.Helper()
	db := newStoreTestDB(t)
	envA := newLCEnvWith(t, 71, nil, db)
	envB := newLCEnvWith(t, 72, nil, db)
	return &eiPair{t: t, db: db, envA: envA, envB: envB}
}

func eiSetJobLog(env *lcEnv, jobID int64, text string) {
	env.gh.mu.Lock()
	env.gh.logs[jobID] = text
	env.gh.mu.Unlock()
}

func eiFailureRecords(t *testing.T, db *gorm.DB) []failureRecord {
	t.Helper()
	var rows []failureRecord
	if err := db.Table("train_failures").Order("id ASC").Find(&rows).Error; err != nil {
		t.Fatalf("listing failure records: %v", err)
	}
	return rows
}

// TestEvidenceIsolationLifecycleFailuresAndRows checks that failed-check
// evidence, diff files, failure rows, runs, check runs and events for two
// projects with identical target/branch/head/check names remain separated.
func TestEvidenceIsolationLifecycleFailuresAndRows(t *testing.T) {
	pair := newEIPair(t)
	envA, envB := pair.envA, pair.envB
	envA.seedTarget(nil)
	envB.seedTarget(nil)

	branch := "train/main/evidence-shared"
	base := "base-shared"
	head := "head-shared"
	pr := 101
	segA := envA.seedSegment(branch, head, "segment", checkStateChecking, &pr, func(row *segmentRow) { row.Base = base })
	segB := envB.seedSegment(branch, head, "segment", checkStateChecking, &pr, func(row *segmentRow) { row.Base = base })
	started := envA.now.Add(-2 * time.Minute)
	ended := envA.now.Add(-time.Minute)
	for _, env := range []*lcEnv{envA, envB} {
		env.gh.setRequired("main", github.RequiredCheck{Context: "unit", AppID: 9})
	}
	envA.gh.setCheckRuns(head, github.CheckRun{
		ID: 561, Name: "unit", AppID: 9, Status: "completed", Conclusion: "failure",
		CheckSuiteID: 760, HeadSHA: head, StartedAt: started, CompletedAt: ended,
		DetailsURL: "https://example.test/check/561",
	})
	runA := github.WorkflowRun{
		ID: 960, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "failure",
		HeadSHA: head, CheckSuiteID: 760, RunAttempt: 2, StartedAt: started, UpdatedAt: ended,
		URL: "https://example.test/runs/960", PullRequests: []int{pr},
	}
	envA.gh.setWorkflowRuns(head, runA)
	envA.gh.setJobs(runA.ID, github.Job{
		ID: 82, RunID: runA.ID, Name: "unit", Status: "completed", Conclusion: "failure",
		URL: "https://example.test/jobs/82", Labels: []string{"ubuntu-latest"},
	})
	eiSetJobLog(envA, 82, "--- FAIL: TestSharedEvidence (0.01s)\n")

	envB.gh.setCheckRuns(head, github.CheckRun{
		ID: 661, Name: "unit", AppID: 9, Status: "completed", Conclusion: "failure",
		CheckSuiteID: 860, HeadSHA: head, StartedAt: started, CompletedAt: ended,
		DetailsURL: "https://example.test/check/661",
	})
	runB := github.WorkflowRun{
		ID: 1060, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "failure",
		HeadSHA: head, CheckSuiteID: 860, RunAttempt: 1, StartedAt: started, UpdatedAt: ended,
		URL: "https://example.test/runs/1060", PullRequests: []int{pr},
	}
	envB.gh.setWorkflowRuns(head, runB)
	envB.gh.setJobs(runB.ID, github.Job{
		ID: 92, RunID: runB.ID, Name: "unit", Status: "completed", Conclusion: "failure",
		URL: "https://example.test/jobs/92", Labels: []string{"ubuntu-latest"},
	})
	eiSetJobLog(envB, 92, "--- FAIL: TestSharedEvidence (0.01s)\n")

	extA := newEvidenceExternal("a/one.go", "a/two.go")
	extB := newEvidenceExternal("b/only.go")
	envA.svc.external = extA
	envB.svc.external = extB

	if err := envA.pollChecks(); err != nil {
		t.Fatalf("envA pollChecks: %v", err)
	}
	gotA := envA.segment(segA.ID)
	if gotA.State != checkStateFailed || gotA.FailedAt == nil || !gotA.FailedAt.Equal(envA.now) || gotA.DiffFiles != `["a/one.go","a/two.go"]` {
		t.Fatalf("envA segment after failure = %+v", gotA)
	}
	gotB := envB.segment(segB.ID)
	if gotB.State != checkStateChecking || gotB.FailedAt != nil || gotB.DiffFiles != "" {
		t.Fatalf("envB segment after envA failure = %+v, want untouched checking", gotB)
	}
	callsA := extA.callsSnapshot()
	callsB := extB.callsSnapshot()
	wantA := []evidenceDiffCall{{projectID: 71, base: base, head: head}}
	if !slices.Equal(callsA, wantA) {
		t.Fatalf("extA SegmentDiffFiles calls = %+v, want %+v", callsA, wantA)
	}
	if len(callsB) != 0 {
		t.Fatalf("extB SegmentDiffFiles calls after envA failure = %+v, want none", callsB)
	}

	failuresA := envA.failures(segA.ID)
	if len(failuresA) != 1 {
		t.Fatalf("envA failure rows = %d, want 1", len(failuresA))
	}
	rowA := failuresA[0]
	if rowA.Repo != envA.repo || rowA.SegmentID != segA.ID || rowA.Source != "check_run" ||
		rowA.CheckName != "unit" || rowA.Test != "TestSharedEvidence" || rowA.Job != "unit" ||
		rowA.Conclusion != "failure" || rowA.DiffFileCount != 2 || rowA.DiffFilesJSON != `["a/one.go","a/two.go"]` {
		t.Fatalf("envA failure row = %+v", rowA)
	}
	var evidenceA FailureCheck
	if err := json.Unmarshal([]byte(rowA.Evidence), &evidenceA); err != nil {
		t.Fatalf("envA failure evidence JSON: %v", err)
	}
	if evidenceA.Check != "unit" || !slices.Equal(evidenceA.Tests, []string{"TestSharedEvidence"}) {
		t.Fatalf("envA failure evidence = %+v, want unit/TestSharedEvidence", evidenceA)
	}
	if failures := envB.failures(segB.ID); len(failures) != 0 {
		t.Fatalf("envB failure rows after envA failure = %+v, want none", failures)
	}
	if failures, err := envA.st.failuresForSegment(pair.db, envA.repo, segB.ID); err != nil || len(failures) != 0 {
		t.Fatalf("envA query of envB failures = %+v err=%v, want none", failures, err)
	}
	if failures, err := envB.st.failuresForSegment(pair.db, envB.repo, segA.ID); err != nil || len(failures) != 0 {
		t.Fatalf("envB query of envA failures = %+v err=%v, want none", failures, err)
	}
	allFailures := eiFailureRecords(t, pair.db)
	if len(allFailures) != 1 || allFailures[0].Repo != envA.repo || allFailures[0].SegmentID != segA.ID {
		t.Fatalf("raw failure rows after envA poll = %+v, want only project A segment", allFailures)
	}

	eventsA := envA.events()
	if got, want := lcEventTypes(eventsA), []string{"run_started", "run_finished", "segment_failed"}; !slices.Equal(got, want) {
		t.Fatalf("envA event types = %v, want %v", got, want)
	}
	var failedEventA *Event
	for i := range eventsA {
		if eventsA[i].Target != envA.target || eventsA[i].SegmentID != segA.ID {
			t.Fatalf("envA event = %+v, want target %s segment %d", eventsA[i], envA.target, segA.ID)
		}
		if eventsA[i].Type == "segment_failed" {
			failedEventA = &eventsA[i]
		}
	}
	if failedEventA == nil || failedEventA.Failure == nil {
		t.Fatalf("envA segment_failed event missing failure: %+v", eventsA)
	}
	if failedEventA.Failure.Attempts != 2 || failedEventA.Failure.DiffFileCount != 2 ||
		!slices.Equal(failedEventA.Failure.DiffFiles, []string{"a/one.go", "a/two.go"}) ||
		len(failedEventA.Failure.Checks) != 1 || !slices.Equal(failedEventA.Failure.Checks[0].Tests, []string{"TestSharedEvidence"}) {
		t.Fatalf("envA failure event payload = %+v", failedEventA.Failure)
	}
	for _, row := range ciRawEventRows(t, pair.db, envA.repo) {
		if row.Repo != envA.repo || row.Target != envA.target {
			t.Fatalf("envA raw event row = %+v, want repo %s target %s", row, envA.repo, envA.target)
		}
	}
	if events := envB.events(); len(events) != 0 {
		t.Fatalf("envB events after envA failure = %+v, want none", events)
	}
	if raw := ciRawEventRows(t, pair.db, envB.repo); len(raw) != 0 {
		t.Fatalf("envB raw event rows after envA failure = %+v, want none", raw)
	}
	if eventsA[1].FailedJobs != nil && len(eventsA[1].FailedJobs) != 1 {
		t.Fatalf("envA run_finished failed jobs = %v, want [unit]", eventsA[1].FailedJobs)
	}
	if runs := envA.runs(segA.ID); len(runs) != 1 || runs[0].Repo != envA.repo || runs[0].GitHubRunID != runA.ID ||
		runs[0].FailedJobs != `["unit"]` || runs[0].FailedTests != `["TestSharedEvidence"]` {
		t.Fatalf("envA runs = %+v", runs)
	}
	if runs := envB.runs(segB.ID); len(runs) != 0 {
		t.Fatalf("envB runs after envA failure = %+v, want none", runs)
	}
	if rows := ciCheckRunRows(t, pair.db, envA.repo); len(rows) != 1 || rows[0].CheckRunID != 561 || rows[0].SegmentID != segA.ID {
		t.Fatalf("envA check run rows = %+v, want check 561 on segment %d", rows, segA.ID)
	}
	if rows := ciCheckRunRows(t, pair.db, envB.repo); len(rows) != 0 {
		t.Fatalf("envB check run rows after envA failure = %+v, want none", rows)
	}

	if err := envB.pollChecks(); err != nil {
		t.Fatalf("envB pollChecks: %v", err)
	}
	gotB = envB.segment(segB.ID)
	if gotB.State != checkStateFailed || gotB.FailedAt == nil || !gotB.FailedAt.Equal(envB.now) || gotB.DiffFiles != `["b/only.go"]` {
		t.Fatalf("envB segment after own failure = %+v", gotB)
	}
	gotA = envA.segment(segA.ID)
	if gotA.State != checkStateFailed || gotA.DiffFiles != `["a/one.go","a/two.go"]` {
		t.Fatalf("envA segment changed after envB poll = %+v", gotA)
	}
	callsA = extA.callsSnapshot()
	callsB = extB.callsSnapshot()
	wantB := []evidenceDiffCall{{projectID: 72, base: base, head: head}}
	if !slices.Equal(callsA, wantA) {
		t.Fatalf("extA SegmentDiffFiles calls after envB poll = %+v, want %+v", callsA, wantA)
	}
	if !slices.Equal(callsB, wantB) {
		t.Fatalf("extB SegmentDiffFiles calls = %+v, want %+v", callsB, wantB)
	}
	failuresA = envA.failures(segA.ID)
	if len(failuresA) != 1 || failuresA[0].ID != rowA.ID || failuresA[0].DiffFilesJSON != `["a/one.go","a/two.go"]` {
		t.Fatalf("envA failure rows changed after envB poll = %+v", failuresA)
	}
	failuresB := envB.failures(segB.ID)
	if len(failuresB) != 1 {
		t.Fatalf("envB failure rows = %d, want 1", len(failuresB))
	}
	rowB := failuresB[0]
	if rowB.Repo != envB.repo || rowB.SegmentID != segB.ID || rowB.Test != "TestSharedEvidence" ||
		rowB.DiffFileCount != 1 || rowB.DiffFilesJSON != `["b/only.go"]` {
		t.Fatalf("envB failure row = %+v", rowB)
	}
	allFailures = eiFailureRecords(t, pair.db)
	if len(allFailures) != 2 {
		t.Fatalf("raw failure rows = %d, want 2", len(allFailures))
	}
	for _, row := range allFailures {
		switch row.Repo {
		case envA.repo:
			if row.SegmentID != segA.ID || row.DiffFilesJSON != `["a/one.go","a/two.go"]` {
				t.Fatalf("project A failure row = %+v", row)
			}
		case envB.repo:
			if row.SegmentID != segB.ID || row.DiffFilesJSON != `["b/only.go"]` {
				t.Fatalf("project B failure row = %+v", row)
			}
		default:
			t.Fatalf("failure row with foreign repo = %+v", row)
		}
	}
	eventsB := envB.events()
	if got, want := lcEventTypes(eventsB), []string{"run_started", "run_finished", "segment_failed"}; !slices.Equal(got, want) {
		t.Fatalf("envB event types = %v, want %v", got, want)
	}
	for _, ev := range eventsB {
		if ev.Target != envB.target || ev.SegmentID != segB.ID {
			t.Fatalf("envB event = %+v, want target %s segment %d", ev, envB.target, segB.ID)
		}
	}
	if got := len(envA.events()); got != len(eventsA) {
		t.Fatalf("envA events changed after envB poll = %d, want %d", got, len(eventsA))
	}
	if runs := envB.runs(segB.ID); len(runs) != 1 || runs[0].Repo != envB.repo || runs[0].GitHubRunID != runB.ID {
		t.Fatalf("envB runs = %+v", runs)
	}
}

// TestEvidenceIsolationSegmentTargetExternalBoundary checks buildSegmentFailure,
// buildTargetFailure and the external diff boundary with project-specific
// fakes, errors and cancellation.
func TestEvidenceIsolationSegmentTargetExternalBoundary(t *testing.T) {
	t.Run("segment and target failures use own project clients", func(t *testing.T) {
		extA := newEvidenceExternal("a.txt")
		extB := newEvidenceExternal("b.txt", "c.txt")
		svcA := evidenceNewService(t, 71, extA, nil)
		svcB := evidenceNewService(t, 72, extB, nil)
		ghA := newEvidenceLogGitHub()
		ghB := newEvidenceLogGitHub()
		ghA.setLog(11, "--- FAIL: TestAlpha (0.01s)\n")
		ghB.setLog(22, "--- FAIL: TestBeta (0.02s)\n")

		inputsA := []failedCheckInput{{
			GitHubRunID: 801, Source: "check_run", CheckName: "unit", AppID: 9,
			Conclusion: "failure", JobName: "unit", JobID: 11,
			LogURL: "https://example.test/a/801",
		}}
		inputsB := []failedCheckInput{{
			GitHubRunID: 802, Source: "check_run", CheckName: "unit", AppID: 9,
			Conclusion: "failure", JobName: "unit", JobID: 22,
			LogURL: "https://example.test/b/802",
		}}
		segA := segmentFailureRef{SegmentID: 1, Target: "main", Base: "base-a", Head: "head-a", Branch: "train/main/shared"}
		segB := segmentFailureRef{SegmentID: 2, Target: "main", Base: "base-b", Head: "head-b", Branch: "train/main/shared"}

		failureA, rowsA, err := buildSegmentFailure(context.Background(), svcA, ghA, segA, inputsA, 2)
		if err != nil {
			t.Fatalf("buildSegmentFailure A: %v", err)
		}
		failureB, rowsB, err := buildSegmentFailure(context.Background(), svcB, ghB, segB, inputsB, 3)
		if err != nil {
			t.Fatalf("buildSegmentFailure B: %v", err)
		}
		if failureA.Attempts != 2 || failureA.DiffFileCount != 1 || !slices.Equal(failureA.DiffFiles, []string{"a.txt"}) {
			t.Fatalf("failureA diff = attempts:%d count:%d files:%v, want 2/1/[a.txt]", failureA.Attempts, failureA.DiffFileCount, failureA.DiffFiles)
		}
		if failureB.Attempts != 3 || failureB.DiffFileCount != 2 || !slices.Equal(failureB.DiffFiles, []string{"b.txt", "c.txt"}) {
			t.Fatalf("failureB diff = attempts:%d count:%d files:%v, want 3/2/[b.txt c.txt]", failureB.Attempts, failureB.DiffFileCount, failureB.DiffFiles)
		}
		if len(failureA.Checks) != 1 || failureA.Checks[0].Check != "unit" || !slices.Equal(failureA.Checks[0].Tests, []string{"TestAlpha"}) {
			t.Fatalf("failureA checks = %+v, want unit/TestAlpha", failureA.Checks)
		}
		if len(failureB.Checks) != 1 || failureB.Checks[0].Check != "unit" || !slices.Equal(failureB.Checks[0].Tests, []string{"TestBeta"}) {
			t.Fatalf("failureB checks = %+v, want unit/TestBeta", failureB.Checks)
		}
		if len(rowsA) != 1 || rowsA[0].Test != "TestAlpha" || rowsA[0].CheckName != "unit" || rowsA[0].Job != "unit" || rowsA[0].LogURL != "https://example.test/a/801" {
			t.Fatalf("failureA rows = %+v", rowsA)
		}
		if len(rowsB) != 1 || rowsB[0].Test != "TestBeta" || rowsB[0].CheckName != "unit" || rowsB[0].Job != "unit" || rowsB[0].LogURL != "https://example.test/b/802" {
			t.Fatalf("failureB rows = %+v", rowsB)
		}
		if strings.Contains(rowsA[0].Evidence, "TestBeta") || strings.Contains(rowsB[0].Evidence, "TestAlpha") {
			t.Fatalf("evidence crossed projects: A=%q B=%q", rowsA[0].Evidence, rowsB[0].Evidence)
		}
		callsA := extA.callsSnapshot()
		callsB := extB.callsSnapshot()
		if !slices.Equal(callsA, []evidenceDiffCall{{projectID: 71, base: "base-a", head: "head-a"}}) {
			t.Fatalf("extA calls = %+v, want project 71 base-a head-a", callsA)
		}
		if !slices.Equal(callsB, []evidenceDiffCall{{projectID: 72, base: "base-b", head: "head-b"}}) {
			t.Fatalf("extB calls = %+v, want project 72 base-b head-b", callsB)
		}
		maxA := ghA.recordedMaxBytes()
		maxB := ghB.recordedMaxBytes()
		if !slices.Equal(maxA, []int64{evidenceLogTailBytes}) || !slices.Equal(maxB, []int64{evidenceLogTailBytes}) {
			t.Fatalf("JobLog max bytes = A:%v B:%v, want one call each with %d", maxA, maxB, evidenceLogTailBytes)
		}

		targetsA, err := buildTargetFailure(context.Background(), svcA, ghA, inputsA)
		if err != nil {
			t.Fatalf("buildTargetFailure A: %v", err)
		}
		targetsB, err := buildTargetFailure(context.Background(), svcB, ghB, inputsB)
		if err != nil {
			t.Fatalf("buildTargetFailure B: %v", err)
		}
		if len(targetsA) != 1 || !slices.Equal(targetsA[0].Tests, []string{"TestAlpha"}) {
			t.Fatalf("targetsA = %+v, want TestAlpha", targetsA)
		}
		if len(targetsB) != 1 || !slices.Equal(targetsB[0].Tests, []string{"TestBeta"}) {
			t.Fatalf("targetsB = %+v, want TestBeta", targetsB)
		}
		if got := extA.callsSnapshot(); !slices.Equal(got, callsA) {
			t.Fatalf("extA calls changed by target failure = %+v, want %+v", got, callsA)
		}
		if got := extB.callsSnapshot(); !slices.Equal(got, callsB) {
			t.Fatalf("extB calls changed by target failure = %+v, want %+v", got, callsB)
		}
	})

	t.Run("external error fallback stays project-local", func(t *testing.T) {
		var bufA bytes.Buffer
		extA := newEvidenceExternal("a.txt")
		extA.setError(errors.New("project-a clone unavailable"))
		extB := newEvidenceExternal("b.txt")
		svcA := evidenceNewService(t, 71, extA, slog.New(slog.NewTextHandler(&bufA, nil)))
		svcB := evidenceNewService(t, 72, extB, nil)
		input := failedCheckInput{
			Source: "commit_status", CheckName: "ci/status", State: "failure",
			CommitContext: "ci/status", TargetURL: "https://ci.example.test/status/1",
		}
		segA := segmentFailureRef{SegmentID: 1, Target: "main", Base: "base-a", Head: "head-a", Branch: "train/main/shared"}
		segB := segmentFailureRef{SegmentID: 2, Target: "main", Base: "base-b", Head: "head-b", Branch: "train/main/shared"}

		failureA, rowsA, err := buildSegmentFailure(context.Background(), svcA, newEvidenceLogGitHub(), segA, []failedCheckInput{input}, 1)
		if err != nil {
			t.Fatalf("buildSegmentFailure A with external error: %v", err)
		}
		failureB, rowsB, err := buildSegmentFailure(context.Background(), svcB, newEvidenceLogGitHub(), segB, []failedCheckInput{input}, 1)
		if err != nil {
			t.Fatalf("buildSegmentFailure B: %v", err)
		}
		if failureA.DiffFiles == nil || len(failureA.DiffFiles) != 0 || failureA.DiffFileCount != 0 || len(rowsA) != 1 {
			t.Fatalf("failureA fallback = diff:%#v count:%d rows:%d, want empty fallback and one row", failureA.DiffFiles, failureA.DiffFileCount, len(rowsA))
		}
		if failureB.DiffFiles == nil || !slices.Equal(failureB.DiffFiles, []string{"b.txt"}) || failureB.DiffFileCount != 1 || len(rowsB) != 1 {
			t.Fatalf("failureB = diff:%#v count:%d rows:%d, want [b.txt] and one row", failureB.DiffFiles, failureB.DiffFileCount, len(rowsB))
		}
		if got := extA.callsSnapshot(); !slices.Equal(got, []evidenceDiffCall{{projectID: 71, base: "base-a", head: "head-a"}}) {
			t.Fatalf("extA calls = %+v, want one project A call", got)
		}
		if got := extB.callsSnapshot(); !slices.Equal(got, []evidenceDiffCall{{projectID: 72, base: "base-b", head: "head-b"}}) {
			t.Fatalf("extB calls = %+v, want one project B call", got)
		}
		logText := bufA.String()
		if !strings.Contains(logText, "reading segment diff failed") || !strings.Contains(logText, "project_id=71") {
			t.Fatalf("project A warning log = %q, want project-local warning", logText)
		}
	})

	t.Run("cancellation and external cancellation stay project-local", func(t *testing.T) {
		input := failedCheckInput{
			Source: "commit_status", CheckName: "ci/status", State: "failure",
			CommitContext: "ci/status", TargetURL: "https://ci.example.test/status/2",
		}
		segA := segmentFailureRef{SegmentID: 1, Target: "main", Base: "base-a", Head: "head-a", Branch: "train/main/shared"}
		segB := segmentFailureRef{SegmentID: 2, Target: "main", Base: "base-b", Head: "head-b", Branch: "train/main/shared"}

		extA := newEvidenceExternal("a.txt")
		extB := newEvidenceExternal("b.txt")
		svcA := evidenceNewService(t, 71, extA, nil)
		svcB := evidenceNewService(t, 72, extB, nil)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, _, err := buildSegmentFailure(ctx, svcA, newEvidenceLogGitHub(), segA, []failedCheckInput{input}, 1)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled buildSegmentFailure A error = %v, want context.Canceled", err)
		}
		if got := extA.callsSnapshot(); len(got) != 0 {
			t.Fatalf("extA calls after canceled context = %+v, want none", got)
		}
		failureB, _, err := buildSegmentFailure(context.Background(), svcB, newEvidenceLogGitHub(), segB, []failedCheckInput{input}, 1)
		if err != nil {
			t.Fatalf("buildSegmentFailure B after A cancellation: %v", err)
		}
		if !slices.Equal(failureB.DiffFiles, []string{"b.txt"}) {
			t.Fatalf("failureB diff after A cancellation = %v, want [b.txt]", failureB.DiffFiles)
		}
		if got := extB.callsSnapshot(); !slices.Equal(got, []evidenceDiffCall{{projectID: 72, base: "base-b", head: "head-b"}}) {
			t.Fatalf("extB calls after A cancellation = %+v, want one project B call", got)
		}

		extA.setError(context.Canceled)
		_, _, err = buildSegmentFailure(context.Background(), svcA, newEvidenceLogGitHub(), segA, []failedCheckInput{input}, 1)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("external canceled buildSegmentFailure A error = %v, want context.Canceled", err)
		}
		if got := extA.callsSnapshot(); !slices.Equal(got, []evidenceDiffCall{{projectID: 71, base: "base-a", head: "head-a"}}) {
			t.Fatalf("extA calls after external cancellation = %+v, want one project A call", got)
		}
		extB2 := newEvidenceExternal("b2.txt")
		svcB2 := evidenceNewService(t, 72, extB2, nil)
		failureB2, _, err := buildSegmentFailure(context.Background(), svcB2, newEvidenceLogGitHub(), segB, []failedCheckInput{input}, 1)
		if err != nil {
			t.Fatalf("buildSegmentFailure B after external A cancellation: %v", err)
		}
		if !slices.Equal(failureB2.DiffFiles, []string{"b2.txt"}) {
			t.Fatalf("failureB2 diff = %v, want [b2.txt]", failureB2.DiffFiles)
		}
		if got := extB2.callsSnapshot(); !slices.Equal(got, []evidenceDiffCall{{projectID: 72, base: "base-b", head: "head-b"}}) {
			t.Fatalf("extB2 calls = %+v, want one project B call", got)
		}
	})
}
