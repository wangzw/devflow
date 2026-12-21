package l1train

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/train"
)

type failureEvidenceRow struct {
	ID            int64
	SegmentID     int64
	RunID         sql.NullInt64
	Source        string
	CheckName     string
	AppID         int64
	Context       string
	Test          string
	Job           string
	Conclusion    string
	State         string
	LogURL        string
	TargetURL     string
	Evidence      string
	DiffFilesJSON string
	DiffFileCount int
}

type failureEvidenceObserved struct {
	SegmentID int64
	Head      string
	Failure   *train.FailureEvidence
	Rows      []failureEvidenceRow
	Events    []train.Event
}

type failureEvidencePrepared struct {
	fx        *Fixture
	segmentID int64
	head      string
}

const failureEvidenceJobURL = "https://example.test/jobs/9501"

func failureEvidencePrepare(t *testing.T, logText string, files map[string]string) *failureEvidencePrepared {
	t.Helper()
	f := NewFixture(t).Start()
	f.MustSync()
	base := f.TargetHead()

	f.GitHub().SetProtection(f.Name, f.Target, fakegithub.RequiredCheck{Context: "unit", AppID: 1})
	f.GitHub().SetChecks(f.Name, base, fakegithub.CheckRun{
		ID: 9001, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 9101,
	})
	if len(files) == 0 {
		files = map[string]string{"change.txt": "change\n"}
	}
	const branch = "train/main/failure"
	head, branchBase := f.CreateSegmentBranch(branch, files)
	if branchBase != base {
		t.Fatalf("segment base = %q, want initial target head %q", branchBase, base)
	}
	submitted := f.MustSubmit(train.SubmitRequest{
		Branch: branch,
		Head:   head,
		Base:   branchBase,
		Tag:    "failure",
	})
	f.MustTick()
	status := f.MustStatus()
	seg, ok := openSegment(status, submitted.SegmentID)
	if !ok {
		t.Fatalf("segment %d missing from status after starting checks: %+v", submitted.SegmentID, status)
	}
	if seg.State != "checking" || seg.CheckPR == nil || *seg.CheckPR <= 0 {
		t.Fatalf("segment %d after starting checks = %+v, want checking with check_pr", submitted.SegmentID, seg)
	}
	pr := *seg.CheckPR

	f.GitHub().SetChecks(f.Name, head, fakegithub.CheckRun{
		ID: 9201, Name: "unit", AppID: 1, Status: "completed", Conclusion: "failure",
		CheckSuiteID: 9301, HeadSHA: head, DetailsURL: "https://example.test/checks/9201",
	})
	f.GitHub().SetWorkflowRuns(f.Name, fakegithub.WorkflowRun{
		ID: 9401, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "failure",
		HeadSHA: head, CheckSuiteID: 9301, RunAttempt: 1, URL: "https://example.test/runs/9401",
		PullRequests: []int{pr},
	})
	f.GitHub().SetJobs(f.Name, 9401, fakegithub.Job{
		ID: 9501, RunID: 9401, Name: "unit", Status: "completed", Conclusion: "failure", URL: failureEvidenceJobURL,
	})
	f.GitHub().SetJobLog(f.Name, 9501, logText)
	return &failureEvidencePrepared{fx: f, segmentID: submitted.SegmentID, head: head}
}

func (p *failureEvidencePrepared) fail(t *testing.T) {
	t.Helper()
	p.fx.MustTick()
	p.fx.RequireState(p.segmentID, "failed")
}

func failureEvidenceObserve(t *testing.T, p *failureEvidencePrepared) failureEvidenceObserved {
	t.Helper()
	status := p.fx.MustStatus()
	seg, ok := openSegment(status, p.segmentID)
	if !ok {
		t.Fatalf("segment %d missing from status %+v", p.segmentID, status)
	}
	if seg.Failure == nil {
		t.Fatalf("failed segment %d has nil failure evidence: %+v", p.segmentID, seg)
	}
	rows := failureEvidenceReadRows(t, p.fx, p.segmentID)
	events := p.fx.MustEvents("0")
	return failureEvidenceObserved{
		SegmentID: p.segmentID,
		Head:      p.head,
		Failure:   seg.Failure,
		Rows:      rows,
		Events:    events.Events,
	}
}

func failureEvidenceReadRows(t *testing.T, f *Fixture, segmentID int64) []failureEvidenceRow {
	t.Helper()
	rows, err := f.SQLDB().QueryContext(f.Context(),
		`SELECT id, segment_id, run_id, source, check_name, app_id, context, test, job, conclusion, state, log_url, target_url, evidence, diff_files_json, diff_file_count
		 FROM train_failures WHERE segment_id = ? ORDER BY id`, segmentID)
	if err != nil {
		t.Fatalf("querying train_failures: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var out []failureEvidenceRow
	for rows.Next() {
		var row failureEvidenceRow
		if err := rows.Scan(
			&row.ID, &row.SegmentID, &row.RunID, &row.Source, &row.CheckName, &row.AppID,
			&row.Context, &row.Test, &row.Job, &row.Conclusion, &row.State, &row.LogURL,
			&row.TargetURL, &row.Evidence, &row.DiffFilesJSON, &row.DiffFileCount,
		); err != nil {
			t.Fatalf("scanning failure row: %v", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterating failure rows: %v", err)
	}
	return out
}

func failureEvidenceRun(t *testing.T, logText string, files map[string]string) failureEvidenceObserved {
	t.Helper()
	prepared := failureEvidencePrepare(t, logText, files)
	prepared.fail(t)
	return failureEvidenceObserve(t, prepared)
}

func failureEvidenceSegmentFailedEvent(t *testing.T, obs failureEvidenceObserved) train.Event {
	t.Helper()
	for _, event := range obs.Events {
		if event.Type == "segment_failed" && event.SegmentID == obs.SegmentID {
			if event.Target != DefaultTarget || event.SchemaVersion != 1 {
				t.Fatalf("segment_failed event target/schema_version = %q/%d, want %q/1", event.Target, event.SchemaVersion, DefaultTarget)
			}
			if event.Failure == nil {
				t.Fatalf("segment_failed event has nil failure: %+v", event)
			}
			return event
		}
	}
	t.Fatalf("segment_failed event for segment %d not found in %+v", obs.SegmentID, obs.Events)
	return train.Event{}
}

func failureEvidenceAssertEvidence(t *testing.T, obs failureEvidenceObserved, wantTests []string, wantDiffCount int) {
	t.Helper()
	if len(obs.Failure.Checks) != 1 {
		t.Fatalf("failure checks len = %d, want 1", len(obs.Failure.Checks))
	}
	check := obs.Failure.Checks[0]
	if check.Check != "unit" || check.AppID != 1 || check.Source != "check_run" {
		t.Fatalf("failure check identity = %+v, want unit app 1 check_run", check)
	}
	if !slices.Equal(check.Tests, wantTests) || check.Tests == nil {
		t.Fatalf("failure check tests = %#v, want %#v", check.Tests, wantTests)
	}
	if check.RunID == nil || *check.RunID != 9401 {
		t.Fatalf("failure check run_id = %v, want 9401", check.RunID)
	}
	if check.Job == nil || *check.Job != "unit" {
		t.Fatalf("failure check job = %v, want unit", check.Job)
	}
	if check.Conclusion == nil || *check.Conclusion != "failure" {
		t.Fatalf("failure check conclusion = %v, want failure", check.Conclusion)
	}
	if check.LogURL == nil || *check.LogURL != failureEvidenceJobURL {
		t.Fatalf("failure check log_url = %v, want %s", check.LogURL, failureEvidenceJobURL)
	}
	if check.State != nil || check.TargetURL != nil {
		t.Fatalf("failure check state/target_url = %v/%v, want nil", check.State, check.TargetURL)
	}

	wantRows := len(wantTests)
	if wantRows == 0 {
		wantRows = 1
	}
	if len(obs.Rows) != wantRows {
		t.Fatalf("failure rows len = %d, want %d: %+v", len(obs.Rows), wantRows, obs.Rows)
	}
	for i, row := range obs.Rows {
		wantTest := ""
		if len(wantTests) > 0 {
			wantTest = wantTests[i]
		}
		if row.SegmentID != obs.SegmentID || !row.RunID.Valid || row.Source != "check_run" ||
			row.CheckName != "unit" || row.AppID != 1 || row.Context != "" || row.Test != wantTest ||
			row.Job != "unit" || row.Conclusion != "failure" || row.State != "" ||
			row.LogURL != failureEvidenceJobURL || row.TargetURL != "" || row.Evidence == "" ||
			row.DiffFileCount != wantDiffCount {
			t.Fatalf("failure row %d = %+v, want test %q run/check/job metadata and diff count %d", i, row, wantTest, wantDiffCount)
		}
		var diffFiles []string
		if err := json.Unmarshal([]byte(row.DiffFilesJSON), &diffFiles); err != nil {
			t.Fatalf("failure row %d diff_files_json %q: %v", i, row.DiffFilesJSON, err)
		}
		if len(diffFiles) != wantDiffCount {
			t.Fatalf("failure row %d diff files = %d, want %d", i, len(diffFiles), wantDiffCount)
		}
	}

	event := failureEvidenceSegmentFailedEvent(t, obs)
	if len(event.Failure.Checks) != 1 {
		t.Fatalf("segment_failed event checks len = %d, want 1", len(event.Failure.Checks))
	}
	if !slices.Equal(event.Failure.Checks[0].Tests, wantTests) || event.Failure.Checks[0].Tests == nil {
		t.Fatalf("segment_failed event tests = %#v, want %#v", event.Failure.Checks[0].Tests, wantTests)
	}
	if event.Failure.DiffFileCount != wantDiffCount {
		t.Fatalf("segment_failed event diff_file_count = %d, want %d", event.Failure.DiffFileCount, wantDiffCount)
	}
}

// TestFailureEvidenceLogFormats checks failed test extraction for every supported log format with positive and negative logs.
func TestFailureEvidenceLogFormats(t *testing.T) {
	cases := []struct {
		name         string
		positiveLog  string
		want         []string
		negativeLog  string
		negativeWant []string
	}{
		{
			name:        "go",
			positiveLog: "=== RUN   TestCacheEviction\n--- FAIL: TestCacheEviction (0.01s)\n    --- FAIL: TestCacheEviction/expired (0.00s)\n",
			want:        []string{"TestCacheEviction", "TestCacheEviction/expired"},
			negativeLog: "=== RUN   TestCacheEviction\n--- PASS: TestCacheEviction (0.01s)\nPASS\nok  github.com/example/cache  0.012s\n",
		},
		{
			name:        "jest",
			positiveLog: "  ✕ renders missing files (12 ms)\n  ● cache › evicts oldest entry\n",
			want:        []string{"renders missing files", "cache › evicts oldest entry"},
			negativeLog: "PASS src/cache.test.ts\nTests: 2 passed, 2 total\n",
		},
		{
			name:        "vitest",
			positiveLog: "   × vitest failure name\n",
			want:        []string{"vitest failure name"},
			negativeLog: " ✓ vitest success name\nTests 2 passed\n",
		},
		{
			name:        "pytest",
			positiveLog: "FAILED tests/test_cache.py::test_eviction - AssertionError: assert 1 == 2\n",
			want:        []string{"tests/test_cache.py::test_eviction"},
			negativeLog: "tests/test_cache.py::test_eviction PASSED\n1 passed in 0.02s\n",
		},
		{
			name:        "maven",
			positiveLog: "[ERROR] com.example.CacheTest.testEvictsAll FAILED\n[ERROR] testEvictsOldest(com.example.CacheTest) Time elapsed: 0.01 s <<< FAILURE!\n",
			want:        []string{"com.example.CacheTest.testEvictsAll", "testEvictsOldest(com.example.CacheTest)"},
			negativeLog: "[INFO] BUILD SUCCESS\nTests run: 10, Failures: 0, Errors: 0, Skipped: 0\n",
		},
		{
			name:        "gradle",
			positiveLog: "com.example.CacheTest > testEvictsOldest FAILED\n",
			want:        []string{"com.example.CacheTest > testEvictsOldest"},
			negativeLog: "> Task :app:test FAILED\nBUILD FAILED\n",
		},
		{
			name:        "generic fail line",
			positiveLog: "FAIL: generic failure name\nFAIL: another generic - expected 1\n",
			want:        []string{"generic failure name", "another generic"},
			negativeLog: "XFAIL: known issue\n--- FAIL:\nFAIL\n",
		},
		{
			name: "ansi escapes",
			positiveLog: "\x1b[31m--- FAIL:\x1b[0m \x1b[1mTestColored\x1b[0m (0.01s)\n" +
				"\x1b[33m  ✕ \x1b[0mcolored jest name\x1b[0m\n" +
				"\x1b]8;;https://example.test\x07--- FAIL: TestOSC\x1b]8;;\x07\n",
			want:        []string{"TestColored", "colored jest name", "TestOSC"},
			negativeLog: "\x1b[32mPASS\x1b[0m\n\x1b[32mok  github.com/example/cache\x1b[0m\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name+"/positive", func(t *testing.T) {
			obs := failureEvidenceRun(t, tc.positiveLog, nil)
			failureEvidenceAssertEvidence(t, obs, tc.want, 1)
		})
		t.Run(tc.name+"/negative", func(t *testing.T) {
			obs := failureEvidenceRun(t, tc.negativeLog, nil)
			failureEvidenceAssertEvidence(t, obs, tc.negativeWant, 1)
		})
	}
}

// TestFailureEvidenceTailTruncatesToOneMiB checks test names are extracted only from the trailing 1 MiB of a job log.
func TestFailureEvidenceTailTruncatesToOneMiB(t *testing.T) {
	noiseUnit := "noise line without failure markers\n"
	noise := strings.Repeat(noiseUnit, (1<<20)/len(noiseUnit)+64)
	headOnly := "--- FAIL: HeadOnly (0.00s)\n" + noise

	t.Run("marker in tail is extracted", func(t *testing.T) {
		obs := failureEvidenceRun(t, headOnly+"  ✕ TailOnly (3 ms)\n", nil)
		failureEvidenceAssertEvidence(t, obs, []string{"TailOnly"}, 1)
	})

	t.Run("marker before tail is ignored", func(t *testing.T) {
		obs := failureEvidenceRun(t, headOnly, nil)
		failureEvidenceAssertEvidence(t, obs, nil, 1)
	})
}

// TestFailureEvidenceDedupAndLimit checks first-seen deduplication and the 50-name cap.
func TestFailureEvidenceDedupAndLimit(t *testing.T) {
	t.Run("duplicate names are removed in first-seen order", func(t *testing.T) {
		logText := strings.Join([]string{
			"--- FAIL: TestAlpha (0.01s)",
			"  ✕ renders view (5 ms)",
			"FAILED tests/test_x.py::test_y - boom",
			"--- FAIL: TestAlpha (0.02s)",
			"  ● renders view",
			"FAIL: TestAlpha",
			"  ✕ tests/test_x.py::test_y",
		}, "\n")
		obs := failureEvidenceRun(t, logText, nil)
		failureEvidenceAssertEvidence(t, obs, []string{"TestAlpha", "renders view", "tests/test_x.py::test_y"}, 1)
	})

	t.Run("at most fifty unique names are kept", func(t *testing.T) {
		var b strings.Builder
		for i := 0; i < 60; i++ {
			fmt.Fprintf(&b, "--- FAIL: Test%02d (0.00s)\n", i)
			if i < 10 {
				fmt.Fprintf(&b, "  ✕ Test%02d\n", i)
			}
		}
		want := make([]string, 50)
		for i := range want {
			want[i] = fmt.Sprintf("Test%02d", i)
		}
		obs := failureEvidenceRun(t, b.String(), nil)
		failureEvidenceAssertEvidence(t, obs, want, 1)
		if len(obs.Rows) != 50 {
			t.Fatalf("failure rows len = %d, want 50", len(obs.Rows))
		}
		if obs.Rows[0].Test != "Test00" || obs.Rows[49].Test != "Test49" {
			t.Fatalf("failure rows bounds = %q..%q, want Test00..Test49", obs.Rows[0].Test, obs.Rows[49].Test)
		}
	})
}

// TestFailureEvidenceDiffFilesCappedInEvent checks events cap diff files at 100 while the failure table holds the full list.
func TestFailureEvidenceDiffFilesCappedInEvent(t *testing.T) {
	files := make(map[string]string, 105)
	expected := make([]string, 0, 105)
	for i := 0; i < 105; i++ {
		name := fmt.Sprintf("diff/f%03d.txt", i)
		files[name] = fmt.Sprintf("file %d\n", i)
		expected = append(expected, name)
	}
	obs := failureEvidenceRun(t, "--- FAIL: TestBigDiff\n", files)
	failureEvidenceAssertEvidence(t, obs, []string{"TestBigDiff"}, 105)
	if obs.Failure.DiffFileCount != 105 {
		t.Fatalf("status failure diff_file_count = %d, want 105", obs.Failure.DiffFileCount)
	}

	event := failureEvidenceSegmentFailedEvent(t, obs)
	if len(event.Failure.DiffFiles) != 100 || event.Failure.DiffFileCount != 105 {
		t.Fatalf("segment_failed event diff_files = %d diff_file_count = %d, want 100/105",
			len(event.Failure.DiffFiles), event.Failure.DiffFileCount)
	}
	if !slices.Equal(event.Failure.DiffFiles, expected[:100]) {
		t.Fatalf("segment_failed event diff_files = %v, want first 100 files", event.Failure.DiffFiles)
	}

	var rowDiff []string
	if err := json.Unmarshal([]byte(obs.Rows[0].DiffFilesJSON), &rowDiff); err != nil {
		t.Fatalf("decoding row diff_files_json: %v", err)
	}
	if !slices.Equal(rowDiff, expected) {
		t.Fatalf("failure row diff files = %d entries, want full 105-file list", len(rowDiff))
	}
}

// TestFailureEvidenceNoMatchPreservesMetadata checks unrecognized logs keep mutation metadata with an empty test name.
func TestFailureEvidenceNoMatchPreservesMetadata(t *testing.T) {
	logText := strings.Join([]string{
		"PASS",
		"ok  github.com/example/cache  0.002s",
		"XFAIL: known issue",
		"BUILD FAILED",
		"> Task :app:test FAILED",
		"Tests run: 1, Failures: 1, Errors: 0, Skipped: 0",
		"--- FAIL:",
		"FAIL",
	}, "\n")
	obs := failureEvidenceRun(t, logText, nil)
	failureEvidenceAssertEvidence(t, obs, nil, 1)
}

// TestFailureEvidenceMissingDiffFallback checks a missing registered clone diff logs a warning and records empty fallback diff evidence through the real external boundary.
func TestFailureEvidenceMissingDiffFallback(t *testing.T) {
	const logText = "--- FAIL: TestMissingDiff (0.01s)\n"
	prepared := failureEvidencePrepare(t, logText, nil)
	f := prepared.fx
	clone := f.Repo.Path()
	shallowPath := filepath.Join(clone, ".git", "shallow")
	f.WaitIdle()
	f.Repo.Edit(clone, func() {
		if err := os.WriteFile(shallowPath, []byte(prepared.head+"\n"), 0o600); err != nil {
			t.Fatalf("marking clone shallow at %s: %v", shallowPath, err)
		}
	})
	prepared.fail(t)
	f.Repo.Edit(clone, func() {
		if err := os.Remove(shallowPath); err != nil {
			t.Fatalf("restoring clone from shallow at %s: %v", shallowPath, err)
		}
	})

	obs := failureEvidenceObserve(t, prepared)
	failureEvidenceAssertEvidence(t, obs, []string{"TestMissingDiff"}, 0)
	if obs.Failure.DiffFiles == nil || len(obs.Failure.DiffFiles) != 0 || obs.Failure.DiffFileCount != 0 {
		t.Fatalf("status failure diff = %#v count %d, want empty fallback", obs.Failure.DiffFiles, obs.Failure.DiffFileCount)
	}
	for i, row := range obs.Rows {
		if row.DiffFilesJSON != "[]" || row.DiffFileCount != 0 {
			t.Fatalf("failure row %d diff = %q count %d, want empty fallback", i, row.DiffFilesJSON, row.DiffFileCount)
		}
	}
	event := failureEvidenceSegmentFailedEvent(t, obs)
	if event.Failure.DiffFiles == nil || len(event.Failure.DiffFiles) != 0 || event.Failure.DiffFileCount != 0 {
		t.Fatalf("segment_failed event diff = %#v count %d, want empty fallback", event.Failure.DiffFiles, event.Failure.DiffFileCount)
	}

	logData, err := os.ReadFile(filepath.Join(f.Harness.DataDir(), "logs", "devflow.log"))
	if err != nil {
		t.Fatalf("reading service log: %v", err)
	}
	logTextContent := string(logData)
	if !strings.Contains(logTextContent, "reading segment diff failed") {
		t.Fatalf("service log lacks missing diff warning: %s", logTextContent)
	}
}
