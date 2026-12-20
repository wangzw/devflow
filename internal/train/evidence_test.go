package train

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	github "github.com/wangzw/devflow/internal/external/github/rest"
)

type evidenceLogGitHub struct {
	github.Client
	mu       sync.Mutex
	maxBytes []int64
	logs     map[int64]string
	errs     map[int64]error
}

func newEvidenceLogGitHub() *evidenceLogGitHub {
	return &evidenceLogGitHub{
		logs: make(map[int64]string),
		errs: make(map[int64]error),
	}
}

func (g *evidenceLogGitHub) setLog(jobID int64, text string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.logs[jobID] = text
}

func (g *evidenceLogGitHub) setLogError(jobID int64, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.errs[jobID] = err
}

func (g *evidenceLogGitHub) recordedMaxBytes() []int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]int64(nil), g.maxBytes...)
}

func (g *evidenceLogGitHub) JobLog(ctx context.Context, jobID int64, maxBytes int64) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.maxBytes = append(g.maxBytes, maxBytes)
	if err := g.errs[jobID]; err != nil {
		return "", err
	}
	text, ok := g.logs[jobID]
	if !ok {
		return "", fmt.Errorf("missing log for job %d", jobID)
	}
	if maxBytes > 0 && int64(len(text)) > maxBytes {
		text = text[int64(len(text))-maxBytes:]
	}
	return text, nil
}

type evidenceDiffCall struct {
	projectID external.ProjectID
	base      string
	head      string
}

type evidenceExternal struct {
	external.Service
	mu    sync.Mutex
	calls []evidenceDiffCall
	files []string
	err   error
}

func newEvidenceExternal(files ...string) *evidenceExternal {
	e := &evidenceExternal{}
	if files != nil {
		e.files = cloneEvidenceFiles(files)
	}
	return e
}

func cloneEvidenceFiles(files []string) []string {
	if files == nil {
		return nil
	}
	out := make([]string, len(files))
	copy(out, files)
	return out
}

func (e *evidenceExternal) setFiles(files []string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.files = cloneEvidenceFiles(files)
}

func (e *evidenceExternal) setError(err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.err = err
}

func (e *evidenceExternal) callsSnapshot() []evidenceDiffCall {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]evidenceDiffCall(nil), e.calls...)
}

func (e *evidenceExternal) SegmentDiffFiles(ctx context.Context, id external.ProjectID, base, head string) ([]string, error) {
	e.mu.Lock()
	e.calls = append(e.calls, evidenceDiffCall{projectID: id, base: base, head: head})
	files := cloneEvidenceFiles(e.files)
	err := e.err
	e.mu.Unlock()
	if ctx != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			if cause := context.Cause(ctx); cause != nil {
				return nil, cause
			}
			return nil, ctxErr
		}
	}
	if err != nil {
		return nil, err
	}
	return files, nil
}

func evidenceNewService(t *testing.T, projectID external.ProjectID, ext external.Service, logger *slog.Logger) *Service {
	t.Helper()
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	cfg := DefaultConfig()
	cfg.DefaultTarget = "main"
	svc, err := New(Options{
		Project:  external.Project{ID: projectID, Name: "acme/app", Target: "main"},
		Config:   cfg,
		External: ext,
		Logger:   logger,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return svc
}

// TestEvidenceExtractFailedTestsFormats checks recognition of every supported failure marker.
func TestEvidenceExtractFailedTestsFormats(t *testing.T) {
	cases := []struct {
		name string
		log  string
		want []string
	}{
		{
			name: "go",
			log:  "=== RUN   TestCacheEviction\n--- FAIL: TestCacheEviction (0.01s)\n    --- FAIL: TestCacheEviction/expired (0.00s)\n",
			want: []string{"TestCacheEviction", "TestCacheEviction/expired"},
		},
		{
			name: "jest cross",
			log:  "  ✕ renders missing files (12 ms)\n",
			want: []string{"renders missing files"},
		},
		{
			name: "jest bullet",
			log:  "  ● cache › evicts oldest entry\n",
			want: []string{"cache › evicts oldest entry"},
		},
		{
			name: "vitest cross",
			log:  "   × vitest failure name\n",
			want: []string{"vitest failure name"},
		},
		{
			name: "vitest cross unparenthesized milliseconds",
			log:  "   × vitest slow failure 12ms\n",
			want: []string{"vitest slow failure"},
		},
		{
			name: "vitest cross unparenthesized seconds",
			log:  "   × vitest slower failure 1.5s\n",
			want: []string{"vitest slower failure"},
		},
		{
			name: "pytest failed",
			log:  "FAILED tests/test_cache.py::test_eviction - AssertionError: assert 1 == 2\n",
			want: []string{"tests/test_cache.py::test_eviction"},
		},
		{
			name: "gradle failed",
			log:  "com.example.CacheTest > testEvictsOldest FAILED\n",
			want: []string{"com.example.CacheTest > testEvictsOldest"},
		},
		{
			name: "maven failed",
			log:  "[ERROR] com.example.CacheTest.testEvictsAll FAILED\n",
			want: []string{"com.example.CacheTest.testEvictsAll"},
		},
		{
			name: "maven failure marker",
			log:  "[ERROR] testEvictsAll(com.example.CacheTest) Time elapsed: 0.01 s <<< FAILURE!\n",
			want: []string{"testEvictsAll(com.example.CacheTest)"},
		},
		{
			name: "generic fail",
			log:  "FAIL: generic failure name\n",
			want: []string{"generic failure name"},
		},
		{
			name: "generic fail reason",
			log:  "FAIL: another generic - expected 1\n",
			want: []string{"another generic"},
		},
		{
			name: "go subtest apostrophe in name",
			log:  "--- FAIL: TestParent/doesn't_retry (0.00s)\n",
			want: []string{"TestParent/doesn't_retry"},
		},
		{
			name: "go subtest double quote in name",
			log:  "--- FAIL: TestParent/quoted\"name (0.00s)\n",
			want: []string{"TestParent/quoted\"name"},
		},
		{
			name: "generic fail double quoted name",
			log:  "FAIL: \"quoted generic\"\n",
			want: []string{"\"quoted generic\""},
		},
		{
			name: "generic fail apostrophe in name",
			log:  "FAIL: can't parse\n",
			want: []string{"can't parse"},
		},
		{
			name: "first seen order",
			log: strings.Join([]string{
				"--- FAIL: TestFirst (0.01s)",
				"  ✕ jest second (5 ms)",
				"  ● jest third",
				"FAILED tests/test_x.py::test_fourth - boom",
				"com.example.FifthTest > testFifth FAILED",
				"FAIL: sixth test",
			}, "\n"),
			want: []string{
				"TestFirst",
				"jest second",
				"jest third",
				"tests/test_x.py::test_fourth",
				"com.example.FifthTest > testFifth",
				"sixth test",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := extractFailedTests(tc.log)
			evidenceAssertStrings(t, got, tc.want, "extractFailedTests")
		})
	}
}

// TestEvidenceExtractFailedTestsANSI checks ANSI escape removal before matching.
func TestEvidenceExtractFailedTestsANSI(t *testing.T) {
	log := "\x1b[31m--- FAIL:\x1b[0m \x1b[1mTestColored\x1b[0m (0.01s)\n" +
		"\x1b[33m  ✕ \x1b[0mcolored jest name\x1b[0m\n" +
		"\x1b]8;;https://example.test\x07--- FAIL: TestOSC\x1b]8;;\x07\n"
	want := []string{"TestColored", "colored jest name", "TestOSC"}
	got := extractFailedTests(log)
	evidenceAssertStrings(t, got, want, "extractFailedTests")
}

// TestEvidenceExtractFailedTestsTailLimit checks only the last 1 MiB of a job log is scanned.
func TestEvidenceExtractFailedTestsTailLimit(t *testing.T) {
	noiseUnit := "noise line without failure markers\n"
	noise := strings.Repeat(noiseUnit, evidenceLogTailBytes/len(noiseUnit)+2)

	got := extractFailedTests(noise + "--- FAIL: TailTest (0.00s)\n")
	evidenceAssertStrings(t, got, []string{"TailTest"}, "tail with marker")

	got = extractFailedTests("--- FAIL: HeadTest (0.00s)\n" + noise)
	evidenceAssertStrings(t, got, []string{}, "marker only before tail")

	got = extractFailedTests("--- FAIL: HeadTest (0.00s)\n" + noise + "  ✕ tail jest test\n")
	evidenceAssertStrings(t, got, []string{"tail jest test"}, "tail marker after early marker")

	marker := "--- FAIL: BoundaryTest (0.00s)\n"
	exact := marker + strings.Repeat("x", evidenceLogTailBytes-len(marker))
	got = extractFailedTests(exact)
	evidenceAssertStrings(t, got, []string{"BoundaryTest"}, "marker at start of exact tail")

	truncatedTailLog := func(prefix, firstLine string, cut int, extraLines ...string) string {
		t.Helper()
		content := firstLine + strings.Join(extraLines, "")
		padLen := cut + evidenceLogTailBytes - len(prefix) - len(content)
		if padLen < 1 {
			t.Fatalf("tail construction padding = %d, want positive", padLen)
		}
		logText := prefix + content + strings.Repeat("x", padLen)
		if len(logText) <= evidenceLogTailBytes {
			t.Fatalf("log length = %d, want > %d", len(logText), evidenceLogTailBytes)
		}
		return logText
	}

	timestampPrefix := "2026-12-16T03:21:10.1234567Z "
	got = extractFailedTests(truncatedTailLog(timestampPrefix, "--- FAIL: BoundaryTimestampTest (0.00s)\n", 5))
	evidenceAssertStrings(t, got, []string{"BoundaryTimestampTest"}, "marker after truncated actions timestamp")

	ansiPrefix := "\x1b[31m"
	got = extractFailedTests(truncatedTailLog(ansiPrefix, "--- FAIL: BoundaryAnsiTest (0.00s)\n", 3, "  ✕ BoundaryFollowingTest (3 ms)\n"))
	evidenceAssertStrings(t, got, []string{"BoundaryAnsiTest", "BoundaryFollowingTest"}, "marker after truncated ANSI escape with following line")

	mixedPrefix := "2026-12-16T03:21:10.1234567Z \x1b[31m"
	got = extractFailedTests(truncatedTailLog(mixedPrefix, "--- FAIL: BoundaryMixedTest (0.00s)\n", 5))
	evidenceAssertStrings(t, got, []string{"BoundaryMixedTest"}, "marker after truncated actions timestamp and ANSI escape")

	oscPrefix := "\x1b]8;;https://example.test\x07"
	got = extractFailedTests(truncatedTailLog(oscPrefix, "--- FAIL: BoundaryOSCTest (0.00s)\n", 12))
	evidenceAssertStrings(t, got, []string{"BoundaryOSCTest"}, "marker after truncated OSC escape")
}

// TestEvidenceExtractFailedTestsDedupAndLimit checks first-occurrence deduplication and the 50-name cap.
func TestEvidenceExtractFailedTestsDedupAndLimit(t *testing.T) {
	log := strings.Join([]string{
		"--- FAIL: TestA (0.00s)",
		"  ✕ TestB",
		"--- FAIL: TestA (0.00s)",
		"  ● TestB",
		"FAILED TestA - duplicate",
		"--- FAIL: TestC (0.00s)",
	}, "\n")
	got := extractFailedTests(log)
	evidenceAssertStrings(t, got, []string{"TestA", "TestB", "TestC"}, "deduplication")

	var b strings.Builder
	for i := 0; i < 60; i++ {
		fmt.Fprintf(&b, "--- FAIL: Test%02d (0.00s)\n", i)
	}
	got = extractFailedTests(b.String())
	if len(got) != evidenceMaxTests {
		t.Fatalf("extractFailedTests returned %d names, want %d", len(got), evidenceMaxTests)
	}
	if got[0] != "Test00" || got[evidenceMaxTests-1] != "Test49" {
		t.Fatalf("extractFailedTests cap bounds = %q..%q, want Test00..Test49", got[0], got[evidenceMaxTests-1])
	}
}

// TestEvidenceExtractFailedTestsNoMatches checks unrecognized logs return an empty non-nil slice.
func TestEvidenceExtractFailedTestsNoMatches(t *testing.T) {
	logs := []string{
		"",
		"PASS\nok  github.com/example/pkg  0.005s\n",
		"tests passed successfully\nFAIL\n",
		"ERROR: failed to compile\n",
		"--- FAIL:\n",
		"XFAIL: known issue\n",
		"Tests run: 1, Failures: 1, Errors: 0, Skipped: 0\n",
	}
	for i, log := range logs {
		got := extractFailedTests(log)
		if got == nil {
			t.Fatalf("case %d: extractFailedTests returned nil, want empty array", i)
		}
		if len(got) != 0 {
			t.Fatalf("case %d: extractFailedTests = %v, want empty", i, got)
		}
	}
}

// TestEvidenceExtractFailedTestsGradleBuildStatus checks Gradle build and task status lines never become failed test names.
func TestEvidenceExtractFailedTestsGradleBuildStatus(t *testing.T) {
	logs := []string{
		"BUILD FAILED\n",
		"> Task :x FAILED\n",
		"BUILD FAILED in 3s\n",
		"> Task :app:test FAILED\nBUILD FAILED\n",
	}
	for i, log := range logs {
		got := extractFailedTests(log)
		if got == nil {
			t.Fatalf("case %d: extractFailedTests returned nil, want empty non-nil slice", i)
		}
		if len(got) != 0 {
			t.Fatalf("case %d: extractFailedTests = %q, want no failed test names", i, got)
		}
	}

	mixed := "> Task :app:test FAILED\ncom.example.CacheTest > testEvictsOldest FAILED\nBUILD FAILED\n"
	got := extractFailedTests(mixed)
	evidenceAssertStrings(t, got, []string{"com.example.CacheTest > testEvictsOldest"}, "gradle test among status lines")
}

// TestEvidenceExtractFailedTestsActionsLogReproduction checks echoed workflow commands with GitHub Actions prefixes never become failed tests.
func TestEvidenceExtractFailedTestsActionsLogReproduction(t *testing.T) {
	plain := strings.Join([]string{
		`2026-12-16T03:21:10.1234567Z echo "--- FAIL: TestForcedFailure"`,
		`2026-12-16T03:21:10.1234568Z echo "--- FAIL: TestRetryOnce"`,
		`2026-12-16T03:21:10.1234569Z shell: /usr/bin/bash -e {0}`,
		`2026-12-16T03:21:10.1234570Z --- FAIL: TestRetryOnce (0.01s)`,
		`2026-12-16T03:21:10.1234571Z --- FAIL: TestRetryOnce (0.02s)`,
	}, "\n") + "\n"
	evidenceAssertStrings(t, extractFailedTests(plain), []string{"TestRetryOnce"}, "actions echo reproduction")

	decorated := "\x1b[31m2026-12-16T03:21:10.1234567Z echo \"--- FAIL: TestForcedFailure\"\x1b[0m\r\n" +
		"\x1b[33m2026-12-16T03:21:10.1234568Z echo \"--- FAIL: TestRetryOnce\"\x1b[0m\r\n" +
		"\x1b[0m2026-12-16T03:21:10.1234569Z shell: /usr/bin/bash -e {0}\x1b[0m\r\n" +
		"\x1b[32m2026-12-16T03:21:10.1234570Z --- FAIL: TestRetryOnce (0.01s)\x1b[0m\r\n"
	evidenceAssertStrings(t, extractFailedTests(decorated), []string{"TestRetryOnce"}, "actions echo reproduction with ANSI and CRLF")
}

// TestEvidenceExtractFailedTestsMarkerFamilies checks every marker family with Actions prefixes, ANSI decoration, and format-specific names.
func TestEvidenceExtractFailedTestsMarkerFamilies(t *testing.T) {
	cases := []struct {
		name string
		log  string
		want []string
	}{
		{
			name: "go actions prefix",
			log:  "2026-12-16T03:21:10.1234567Z --- FAIL: TestPrefixed (0.01s)\n",
			want: []string{"TestPrefixed"},
		},
		{
			name: "go actions prefix without fraction",
			log:  "2026-12-16T03:21:10Z --- FAIL: TestNoFraction (0.01s)\n",
			want: []string{"TestNoFraction"},
		},
		{
			name: "go actions prefix ansi",
			log:  "\x1b[31m2026-12-16T03:21:10Z \x1b[1m--- FAIL:\x1b[0m \x1b[1mTestAnsi\x1b[0m (0.00s)\x1b[0m\n",
			want: []string{"TestAnsi"},
		},
		{
			name: "go actions prefix subtest",
			log:  "2026-12-16T03:21:10.1234567Z     --- FAIL: TestParent/child (0.00s)\n",
			want: []string{"TestParent/child"},
		},
		{
			name: "go actions prefix log level",
			log:  "2026-12-16T03:21:10.1234567Z [ERROR] --- FAIL: TestLevel (0.00s)\n",
			want: []string{"TestLevel"},
		},
		{
			name: "jest cross actions prefix",
			log:  "2026-12-16T03:21:10.1234567Z   ✕ renders missing files (12 ms)\n",
			want: []string{"renders missing files"},
		},
		{
			name: "jest bullet actions prefix ansi and quotes",
			log:  "\x1b[31m2026-12-16T03:21:10Z \x1b[1m● \x1b[0mcache › evicts \"old\" entry\x1b[0m\n",
			want: []string{"cache › evicts \"old\" entry"},
		},
		{
			name: "vitest cross actions prefix duration quotes",
			log:  "2026-12-16T03:21:10.1234567Z    × vitest \"quoted\" failure (1.5 s)\n",
			want: []string{"vitest \"quoted\" failure"},
		},
		{
			name: "vitest cross actions prefix unparenthesized duration",
			log:  "2026-12-16T03:21:10.1234567Z    × vitest \"quoted\" failure 12ms\n",
			want: []string{"vitest \"quoted\" failure"},
		},
		{
			name: "pytest actions prefix",
			log:  "2026-12-16T03:21:10.1234567Z FAILED tests/test_cache.py::test_eviction - AssertionError: assert 1 == 2\n",
			want: []string{"tests/test_cache.py::test_eviction"},
		},
		{
			name: "pytest actions prefix ansi and quotes",
			log:  "\x1b[31m2026-12-16T03:21:10Z \x1b[0mFAILED\x1b[1m tests/test_x.py::test_quote[\"a b\"]\x1b[0m - boom\n",
			want: []string{"tests/test_x.py::test_quote[\"a b\"]"},
		},
		{
			name: "gradle actions prefix",
			log:  "2026-12-16T03:21:10.1234567Z com.example.CacheTest > testEvictsOldest FAILED\n",
			want: []string{"com.example.CacheTest > testEvictsOldest"},
		},
		{
			name: "gradle actions prefix ansi",
			log:  "\x1b[31m2026-12-16T03:21:10Z com.example.CacheTest > testEvictsOldest FAILED\x1b[0m\n",
			want: []string{"com.example.CacheTest > testEvictsOldest"},
		},
		{
			name: "maven failed actions prefix level",
			log:  "2026-12-16T03:21:10.1234567Z [ERROR] com.example.CacheTest.testEvictsAll FAILED\n",
			want: []string{"com.example.CacheTest.testEvictsAll"},
		},
		{
			name: "maven failure marker actions prefix ansi",
			log:  "\x1b[31m2026-12-16T03:21:10.1234567Z [ERROR] testEvictsOldest(com.example.CacheTest) Time elapsed: 0.01 s \x1b[1m<<< FAILURE!\x1b[0m\x1b[0m\n",
			want: []string{"testEvictsOldest(com.example.CacheTest)"},
		},
		{
			name: "maven failure marker name containing errors",
			log:  "2026-12-16T03:21:10.1234567Z [ERROR] testErrors: retries(com.example.CacheTest) Time elapsed: 0.01 s <<< FAILURE!\n",
			want: []string{"testErrors: retries(com.example.CacheTest)"},
		},
		{
			name: "maven failed name containing failures",
			log:  "2026-12-16T03:21:10.1234567Z [ERROR] com.example.CacheTest.testFailures: edge FAILED\n",
			want: []string{"com.example.CacheTest.testFailures: edge"},
		},
		{
			name: "gradle failed name containing errors",
			log:  "2026-12-16T03:21:10.1234567Z com.example.Errors:Test > testErrors FAILED\n",
			want: []string{"com.example.Errors:Test > testErrors"},
		},
		{
			name: "generic fail actions prefix level",
			log:  "2026-12-16T03:21:10.1234567Z [ERROR] FAIL: generic prefixed - expected 1\n",
			want: []string{"generic prefixed"},
		},
		{
			name: "generic fail actions prefix ansi",
			log:  "\x1b[31m2026-12-16T03:21:10Z \x1b[0m\x1b[1mFAIL:\x1b[0m ansi generic\n",
			want: []string{"ansi generic"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := extractFailedTests(tc.log)
			evidenceAssertStrings(t, got, tc.want, "extractFailedTests")
		})
	}
}

// TestEvidenceExtractFailedTestsIgnoresNonTestLines checks echoed source, unanchored markers, and build summaries produce no test names.
func TestEvidenceExtractFailedTestsIgnoresNonTestLines(t *testing.T) {
	cases := []struct {
		name string
		log  string
	}{
		{name: "echoed go", log: "2026-12-16T03:21:10.1234567Z echo \"--- FAIL: TestForcedFailure\"\n"},
		{name: "echoed jest cross", log: "2026-12-16T03:21:10.1234567Z echo \"✕ echoed jest (1 ms)\"\n"},
		{name: "echoed jest bullet", log: "2026-12-16T03:21:10.1234567Z echo \"● echoed bullet\"\n"},
		{name: "echoed vitest", log: "2026-12-16T03:21:10.1234567Z echo \"× echoed vitest\"\n"},
		{name: "echoed pytest", log: "2026-12-16T03:21:10.1234567Z echo \"FAILED tests/test_echo.py::test_echo - boom\"\n"},
		{name: "echoed gradle", log: "2026-12-16T03:21:10.1234567Z echo com.example.CacheTest > testEcho FAILED\n"},
		{name: "echoed maven marker", log: "2026-12-16T03:21:10.1234567Z make check || echo testEcho(com.example.CacheTest) Time elapsed: 0.01 s <<< FAILURE!\n"},
		{name: "echoed trailing failed shell fallback", log: "2026-12-16T03:21:10.1234567Z make check || echo FAILED\n"},
		{name: "echoed trailing failed bare echo", log: "2026-12-16T03:21:10.1234567Z echo FAILED\n"},
		{name: "echoed maven failed", log: "2026-12-16T03:21:10.1234567Z echo com.example.CacheTest.testEcho FAILED\n"},
		{name: "echoed generic", log: "2026-12-16T03:21:10.1234567Z echo \"FAIL: echoed generic\"\n"},
		{name: "go marker inline", log: "prefix --- FAIL: TestInline (0.00s)\n"},
		{name: "go empty name", log: "2026-12-16T03:21:10.1234567Z --- FAIL:\n"},
		{name: "go duration only", log: "2026-12-16T03:21:10.1234567Z --- FAIL: (0.01s)\n"},
		{name: "jest marker inline", log: "prefix ✕ jest inline\n"},
		{name: "vitest marker inline", log: "prefix × vitest inline\n"},
		{name: "generic xfail prefixed", log: "2026-12-16T03:21:10.1234567Z XFAIL: known issue\n"},
		{name: "generic marker inline", log: "prefix FAIL: generic inline\n"},
		{name: "gradle task status prefixed", log: "2026-12-16T03:21:10.1234567Z > Task :app:test FAILED\n"},
		{name: "gradle build failed prefixed", log: "2026-12-16T03:21:10.1234567Z BUILD FAILED\n"},
		{name: "gradle build failed duration", log: "2026-12-16T03:21:10.1234567Z BUILD FAILED in 3s\n"},
		{name: "gradle build successful prefixed", log: "2026-12-16T03:21:10.1234567Z BUILD SUCCESSFUL\n"},
		{name: "gradle build successful duration", log: "2026-12-16T03:21:10.1234567Z BUILD SUCCESSFUL in 2s\n"},
		{
			name: "maven tests run summary",
			log:  "2026-12-16T03:21:10.1234567Z [ERROR] Tests run: 1, Failures: 1, Errors: 0, Skipped: 0, Time elapsed: 0.01 s <<< FAILURE!\n",
		},
		{
			name: "maven failures summary",
			log:  "2026-12-16T03:21:10.1234567Z Failures: 1, Errors: 0 <<< FAILURE!\n",
		},
		{
			name: "maven errors summary",
			log:  "2026-12-16T03:21:10.1234567Z Errors: 1 <<< FAILURE!\n",
		},
		{
			name: "maven marker not at line end",
			log:  "2026-12-16T03:21:10.1234567Z testEcho(com.example.CacheTest) Time elapsed: 0.01 s <<< FAILURE! - in com.example\n",
		},
		{name: "maven marker only", log: "2026-12-16T03:21:10.1234567Z <<< FAILURE!\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := extractFailedTests(tc.log)
			if got == nil {
				t.Fatalf("extractFailedTests returned nil, want empty non-nil slice")
			}
			if len(got) != 0 {
				t.Errorf("extractFailedTests = %#v, want empty", got)
			}
		})
	}
}

// TestEvidenceExtractFailedTestsActionsDedupAndLimit checks Actions-prefixed markers keep first-seen deduplication and the 50-name cap.
func TestEvidenceExtractFailedTestsActionsDedupAndLimit(t *testing.T) {
	log := strings.Join([]string{
		"2026-12-16T03:21:10.1234567Z --- FAIL: TestA (0.00s)",
		"2026-12-16T03:21:10.1234567Z   ✕ TestB (1 ms)",
		"2026-12-16T03:21:10.1234567Z echo \"--- FAIL: TestA\"",
		"2026-12-16T03:21:10.1234567Z --- FAIL: TestA (0.01s)",
		"2026-12-16T03:21:10.1234567Z   ● TestB",
		"2026-12-16T03:21:10.1234567Z FAILED TestC - boom",
		"2026-12-16T03:21:10.1234567Z --- FAIL: TestA (0.02s)",
	}, "\n")
	evidenceAssertStrings(t, extractFailedTests(log), []string{"TestA", "TestB", "TestC"}, "actions deduplication")

	var b strings.Builder
	for i := 0; i < 60; i++ {
		fmt.Fprintf(&b, "2026-12-16T03:21:10.1234567Z --- FAIL: Test%02d (0.00s)\n", i)
	}
	got := extractFailedTests(b.String())
	if len(got) != evidenceMaxTests {
		t.Fatalf("extractFailedTests returned %d names, want %d", len(got), evidenceMaxTests)
	}
	if got[0] != "Test00" || got[evidenceMaxTests-1] != "Test49" {
		t.Fatalf("extractFailedTests cap bounds = %q..%q, want Test00..Test49", got[0], got[evidenceMaxTests-1])
	}
}

// TestEvidenceDiffNameOnly checks the external diff boundary maps arguments, results, and errors.
func TestEvidenceDiffNameOnly(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		ext := newEvidenceExternal("README.md", "internal/cache/eviction.go")
		svc := evidenceNewService(t, 77, ext, nil)
		got, err := diffNameOnly(context.Background(), svc, "base-sha", "head-sha")
		if err != nil {
			t.Fatalf("diffNameOnly() error = %v", err)
		}
		evidenceAssertStrings(t, got, []string{"README.md", "internal/cache/eviction.go"}, "diffNameOnly")
		calls := ext.callsSnapshot()
		if len(calls) != 1 || calls[0] != (evidenceDiffCall{projectID: 77, base: "base-sha", head: "head-sha"}) {
			t.Fatalf("SegmentDiffFiles calls = %+v, want one call with project 77 and base/head", calls)
		}
	})

	t.Run("empty and nil results", func(t *testing.T) {
		for _, setup := range []struct {
			name string
			set  func(*evidenceExternal)
		}{
			{name: "empty slice", set: func(e *evidenceExternal) { e.setFiles([]string{}) }},
			{name: "nil slice", set: func(e *evidenceExternal) { e.setFiles(nil) }},
		} {
			t.Run(setup.name, func(t *testing.T) {
				ext := newEvidenceExternal()
				setup.set(ext)
				svc := evidenceNewService(t, 77, ext, nil)
				got, err := diffNameOnly(context.Background(), svc, "base-sha", "head-sha")
				if err != nil {
					t.Fatalf("diffNameOnly() error = %v", err)
				}
				if got == nil || len(got) != 0 {
					t.Fatalf("diffNameOnly() = %#v, want empty non-nil slice", got)
				}
			})
		}
	})

	t.Run("external error logs warning and returns empty", func(t *testing.T) {
		var buf bytes.Buffer
		ext := newEvidenceExternal("ignored.go")
		ext.setError(errors.New("clone unavailable"))
		svc := evidenceNewService(t, 77, ext, slog.New(slog.NewTextHandler(&buf, nil)))
		got, err := diffNameOnly(context.Background(), svc, "base-sha", "head-sha")
		if err == nil || !strings.Contains(err.Error(), "clone unavailable") {
			t.Fatalf("diffNameOnly() error = %v, want clone unavailable", err)
		}
		if got == nil || len(got) != 0 {
			t.Fatalf("diffNameOnly() = %#v, want empty non-nil slice", got)
		}
		if !strings.Contains(buf.String(), "reading segment diff failed") {
			t.Fatalf("warning log = %q, want segment diff failure", buf.String())
		}
		if calls := ext.callsSnapshot(); len(calls) != 1 || calls[0].projectID != 77 || calls[0].base != "base-sha" || calls[0].head != "head-sha" {
			t.Fatalf("SegmentDiffFiles calls = %+v", calls)
		}
	})

	t.Run("external returns canceled", func(t *testing.T) {
		var buf bytes.Buffer
		ext := newEvidenceExternal("ignored.go")
		ext.setError(context.Canceled)
		svc := evidenceNewService(t, 77, ext, slog.New(slog.NewTextHandler(&buf, nil)))
		got, err := diffNameOnly(context.Background(), svc, "base-sha", "head-sha")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("diffNameOnly() error = %v, want context.Canceled", err)
		}
		if got == nil || len(got) != 0 {
			t.Fatalf("diffNameOnly() = %#v, want empty non-nil slice", got)
		}
		if buf.Len() != 0 {
			t.Fatalf("canceled external call logged warning = %q", buf.String())
		}
	})

	t.Run("canceled context", func(t *testing.T) {
		var buf bytes.Buffer
		ext := newEvidenceExternal("ignored.go")
		svc := evidenceNewService(t, 77, ext, slog.New(slog.NewTextHandler(&buf, nil)))
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		got, err := diffNameOnly(ctx, svc, "base-sha", "head-sha")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("diffNameOnly() error = %v, want context.Canceled", err)
		}
		if got == nil || len(got) != 0 {
			t.Fatalf("diffNameOnly() = %#v, want empty non-nil slice", got)
		}
		if calls := ext.callsSnapshot(); len(calls) != 0 {
			t.Fatalf("SegmentDiffFiles calls = %+v, want none for canceled context", calls)
		}
	})

	t.Run("nil service and nil external", func(t *testing.T) {
		got, err := diffNameOnly(context.Background(), nil, "base-sha", "head-sha")
		if err == nil || got == nil || len(got) != 0 {
			t.Fatalf("diffNameOnly(nil service) = %#v, %v; want empty non-nil and error", got, err)
		}
		svc := evidenceNewService(t, 77, nil, nil)
		got, err = diffNameOnly(context.Background(), svc, "base-sha", "head-sha")
		if err == nil || got == nil || len(got) != 0 {
			t.Fatalf("diffNameOnly(nil external) = %#v, %v; want empty non-nil and error", got, err)
		}
	})
}

// TestEvidenceFailedCheckInputs checks failed check observations map to evidence inputs.
func TestEvidenceFailedCheckInputs(t *testing.T) {
	runID := int64(501)
	inputs := failedCheckInputs([]failedCheck{
		{
			Source:        "check_run",
			CheckName:     "unit",
			AppID:         9,
			WorkflowRunID: 902,
			JobName:       "unit",
			JobID:         11,
			CommitContext: "ctx",
			Conclusion:    "failure",
			URL:           "https://example.test/job/11",
		},
		{
			Source:        "commit_status",
			CheckName:     "ci/status",
			AppID:         42,
			CommitContext: "ci/status",
			State:         "error",
			TargetURL:     "https://ci.example.test/status/1",
		},
	}, map[int64]int64{902: runID})
	if len(inputs) != 2 {
		t.Fatalf("failedCheckInputs len = %d, want 2", len(inputs))
	}
	first := inputs[0]
	if first.InternalRunID == nil || *first.InternalRunID != runID || first.GitHubRunID != 902 ||
		first.Source != "check_run" || first.CheckName != "unit" || first.AppID != 9 ||
		first.CommitContext != "ctx" || first.Conclusion != "failure" || first.JobName != "unit" ||
		first.JobID != 11 || first.LogURL != "https://example.test/job/11" || first.TargetURL != "" {
		t.Fatalf("failedCheckInputs[0] = %+v", first)
	}
	second := inputs[1]
	if second.InternalRunID != nil || second.GitHubRunID != 0 || second.Source != "commit_status" ||
		second.CheckName != "ci/status" || second.AppID != 42 || second.CommitContext != "ci/status" ||
		second.State != "error" || second.TargetURL != "https://ci.example.test/status/1" {
		t.Fatalf("failedCheckInputs[1] = %+v", second)
	}
	if got := failedCheckInputs(nil, nil); got == nil || len(got) != 0 {
		t.Fatalf("failedCheckInputs(nil) = %#v, want empty non-nil slice", got)
	}
}

// TestEvidenceBuildSegmentFailure checks segment failure evidence, failure rows, and log handling.
func TestEvidenceBuildSegmentFailure(t *testing.T) {
	ext := newEvidenceExternal("README.md", "internal/cache/eviction.go")
	svc := evidenceNewService(t, 77, ext, nil)
	gh := newEvidenceLogGitHub()
	gh.setLog(11, "\x1b[31m--- FAIL: TestCacheEviction (0.01s)\x1b[0m\n  ✕ renders missing files (12 ms)\n")
	gh.setLog(22, "all tests passed\n")
	gh.setLogError(33, errors.New("log storage unavailable"))
	gh.setLog(44, "--- FAIL: IgnoredCommitStatusTest\n")

	runA := int64(501)
	runB := int64(502)
	inputs := []failedCheckInput{
		{
			InternalRunID: &runA,
			GitHubRunID:   902,
			Source:        "check_run",
			CheckName:     "unit",
			AppID:         15368,
			Conclusion:    "failure",
			JobName:       "unit",
			JobID:         11,
			LogURL:        "https://github.com/acme/app/actions/runs/902",
		},
		{
			InternalRunID: &runB,
			GitHubRunID:   902,
			Source:        "check_run",
			CheckName:     "lint",
			AppID:         15368,
			Conclusion:    "failure",
			JobName:       "lint",
			JobID:         22,
			LogURL:        "https://github.com/acme/app/actions/runs/902/job/22",
		},
		{
			GitHubRunID:   999,
			Source:        "commit_status",
			CheckName:     "ci/status",
			AppID:         42,
			CommitContext: "ci/status",
			Conclusion:    "failure",
			State:         "failure",
			JobName:       "ignored-job",
			JobID:         44,
			LogURL:        "https://ignored.test/log",
			TargetURL:     "https://ci.example.test/status/1",
		},
		{
			InternalRunID: &runA,
			GitHubRunID:   902,
			Source:        "check_run",
			CheckName:     "integration",
			AppID:         15368,
			Conclusion:    "timed_out",
			JobName:       "integration",
			JobID:         33,
			LogURL:        "https://github.com/acme/app/actions/runs/902/job/33",
		},
		{
			InternalRunID: &runA,
			GitHubRunID:   902,
			Source:        "check_run",
			CheckName:     "compile",
			AppID:         15368,
			Conclusion:    "failure",
			JobName:       "compile",
			LogURL:        "https://github.com/acme/app/actions/runs/902",
		},
	}

	failure, rows, err := buildSegmentFailure(context.Background(), svc, gh, segmentFailureRef{
		SegmentID: 42,
		Target:    "main",
		Base:      "base-sha",
		Head:      "head-sha",
		Branch:    "train/main/seg",
	}, inputs, 3)
	if err != nil {
		t.Fatalf("buildSegmentFailure returned error: %v", err)
	}
	if failure.Attempts != 3 {
		t.Errorf("failure.Attempts = %d, want 3", failure.Attempts)
	}
	evidenceAssertStrings(t, failure.DiffFiles, []string{"README.md", "internal/cache/eviction.go"}, "diff files")
	if failure.DiffFileCount != 2 {
		t.Errorf("failure.DiffFileCount = %d, want 2", failure.DiffFileCount)
	}
	if len(failure.Checks) != 5 {
		t.Fatalf("len(failure.Checks) = %d, want 5", len(failure.Checks))
	}
	calls := ext.callsSnapshot()
	if len(calls) != 1 || calls[0] != (evidenceDiffCall{projectID: 77, base: "base-sha", head: "head-sha"}) {
		t.Fatalf("SegmentDiffFiles calls = %+v, want one call with project 77 and base/head", calls)
	}

	unit := failure.Checks[0]
	if unit.Check != "unit" || unit.AppID != 15368 || unit.Source != "check_run" {
		t.Errorf("unit check identity = %+v", unit)
	}
	evidenceRequireInt64Ptr(t, "unit.run_id", unit.RunID, 902)
	evidenceRequireStringPtr(t, "unit.job", unit.Job, "unit")
	evidenceAssertStrings(t, unit.Tests, []string{"TestCacheEviction", "renders missing files"}, "unit tests")
	evidenceRequireStringPtr(t, "unit.conclusion", unit.Conclusion, "failure")
	evidenceRequireStringPtr(t, "unit.log_url", unit.LogURL, "https://github.com/acme/app/actions/runs/902")
	evidenceRequireNilString(t, "unit.state", unit.State)
	evidenceRequireNilString(t, "unit.target_url", unit.TargetURL)

	lint := failure.Checks[1]
	if lint.Tests == nil || len(lint.Tests) != 0 {
		t.Errorf("lint.Tests = %#v, want empty non-nil slice", lint.Tests)
	}
	evidenceRequireStringPtr(t, "lint.job", lint.Job, "lint")
	evidenceRequireStringPtr(t, "lint.conclusion", lint.Conclusion, "failure")
	evidenceRequireStringPtr(t, "lint.log_url", lint.LogURL, "https://github.com/acme/app/actions/runs/902/job/22")

	status := failure.Checks[2]
	if status.Check != "ci/status" || status.AppID != 42 || status.Source != "commit_status" {
		t.Errorf("commit status check identity = %+v", status)
	}
	evidenceRequireNilInt64Ptr(t, "commit_status.run_id", status.RunID)
	evidenceRequireNilString(t, "commit_status.job", status.Job)
	evidenceRequireNilString(t, "commit_status.conclusion", status.Conclusion)
	if status.Tests == nil || len(status.Tests) != 0 {
		t.Errorf("commit_status.Tests = %#v, want empty non-nil slice", status.Tests)
	}
	evidenceRequireStringPtr(t, "commit_status.state", status.State, "failure")
	evidenceRequireStringPtr(t, "commit_status.target_url", status.TargetURL, "https://ci.example.test/status/1")
	evidenceRequireNilString(t, "commit_status.log_url", status.LogURL)

	integration := failure.Checks[3]
	if integration.Tests == nil || len(integration.Tests) != 0 {
		t.Errorf("integration.Tests = %#v, want empty non-nil slice", integration.Tests)
	}
	evidenceRequireStringPtr(t, "integration.job", integration.Job, "integration")
	evidenceRequireStringPtr(t, "integration.conclusion", integration.Conclusion, "timed_out")
	evidenceRequireStringPtr(t, "integration.log_url", integration.LogURL, "https://github.com/acme/app/actions/runs/902/job/33")

	compile := failure.Checks[4]
	if compile.Tests == nil || len(compile.Tests) != 0 {
		t.Errorf("compile.Tests = %#v, want empty non-nil slice", compile.Tests)
	}
	evidenceRequireStringPtr(t, "compile.job", compile.Job, "compile")
	evidenceRequireStringPtr(t, "compile.conclusion", compile.Conclusion, "failure")
	evidenceRequireStringPtr(t, "compile.log_url", compile.LogURL, "https://github.com/acme/app/actions/runs/902")

	maxBytes := gh.recordedMaxBytes()
	if len(maxBytes) != 3 {
		t.Fatalf("JobLog calls = %d, want 3", len(maxBytes))
	}
	for i, got := range maxBytes {
		if got != evidenceLogTailBytes {
			t.Errorf("JobLog call %d maxBytes = %d, want %d", i, got, evidenceLogTailBytes)
		}
	}

	if len(rows) != 6 {
		t.Fatalf("failure rows = %d, want 6", len(rows))
	}
	evidenceRequireRow(t, rows[0], failureRow{
		Source: "check_run", CheckName: "unit", AppID: 15368, Test: "TestCacheEviction",
		Job: "unit", Conclusion: "failure", LogURL: "https://github.com/acme/app/actions/runs/902",
	}, runA)
	evidenceRequireRow(t, rows[1], failureRow{
		Source: "check_run", CheckName: "unit", AppID: 15368, Test: "renders missing files",
		Job: "unit", Conclusion: "failure", LogURL: "https://github.com/acme/app/actions/runs/902",
	}, runA)
	evidenceRequireRow(t, rows[2], failureRow{
		Source: "check_run", CheckName: "lint", AppID: 15368,
		Job: "lint", Conclusion: "failure", LogURL: "https://github.com/acme/app/actions/runs/902/job/22",
	}, runB)
	evidenceRequireRow(t, rows[3], failureRow{
		Source: "commit_status", CheckName: "ci/status", AppID: 42, Context: "ci/status",
		State: "failure", TargetURL: "https://ci.example.test/status/1",
	}, 0)
	evidenceRequireRow(t, rows[4], failureRow{
		Source: "check_run", CheckName: "integration", AppID: 15368,
		Job: "integration", Conclusion: "timed_out", LogURL: "https://github.com/acme/app/actions/runs/902/job/33",
	}, runA)
	evidenceRequireRow(t, rows[5], failureRow{
		Source: "check_run", CheckName: "compile", AppID: 15368,
		Job: "compile", Conclusion: "failure", LogURL: "https://github.com/acme/app/actions/runs/902",
	}, runA)
	for i, row := range rows {
		if row.Evidence == "" {
			t.Errorf("row %d evidence is empty", i)
			continue
		}
		var decoded FailureCheck
		if err := json.Unmarshal([]byte(row.Evidence), &decoded); err != nil {
			t.Errorf("row %d evidence is not JSON: %v", i, err)
			continue
		}
		if decoded.Check != row.CheckName || decoded.Source != row.Source {
			t.Errorf("row %d evidence = %+v, want check %q source %q", i, decoded, row.CheckName, row.Source)
		}
		if decoded.Tests == nil {
			t.Errorf("row %d evidence tests is nil", i)
		}
	}
}

// TestEvidenceBuildTargetFailure checks target failure details reuse the same check mapping.
func TestEvidenceBuildTargetFailure(t *testing.T) {
	svc := evidenceNewService(t, 77, nil, nil)
	gh := newEvidenceLogGitHub()
	gh.setLog(11, "--- FAIL: TestTarget (0.00s)\n")
	gh.setLogError(22, errors.New("log unavailable"))

	inputs := []failedCheckInput{
		{
			GitHubRunID: 700,
			Source:      "check_run",
			CheckName:   "unit",
			AppID:       15368,
			Conclusion:  "failure",
			JobName:     "unit",
			JobID:       11,
			LogURL:      "https://github.com/acme/app/actions/runs/700",
		},
		{
			GitHubRunID: 700,
			Source:      "check_run",
			CheckName:   "e2e",
			AppID:       15368,
			Conclusion:  "failure",
			JobName:     "e2e",
			JobID:       22,
			LogURL:      "https://github.com/acme/app/actions/runs/700/job/22",
		},
		{
			Source:        "commit_status",
			CheckName:     "ci/status",
			State:         "failure",
			CommitContext: "ci/status",
			TargetURL:     "https://ci.example.test/status/2",
		},
	}
	got, err := buildTargetFailure(context.Background(), svc, gh, inputs)
	if err != nil {
		t.Fatalf("buildTargetFailure returned error: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("len(buildTargetFailure) = %d, want 3", len(got))
	}
	evidenceRequireInt64Ptr(t, "target unit run_id", got[0].RunID, 700)
	evidenceRequireStringPtr(t, "target unit job", got[0].Job, "unit")
	evidenceAssertStrings(t, got[0].Tests, []string{"TestTarget"}, "target unit tests")
	evidenceRequireStringPtr(t, "target e2e conclusion", got[1].Conclusion, "failure")
	evidenceRequireStringPtr(t, "target e2e log_url", got[1].LogURL, "https://github.com/acme/app/actions/runs/700/job/22")
	if got[1].Tests == nil || len(got[1].Tests) != 0 {
		t.Errorf("target e2e tests = %#v, want empty non-nil slice", got[1].Tests)
	}
	evidenceRequireNilInt64Ptr(t, "target status run_id", got[2].RunID)
	evidenceRequireNilString(t, "target status job", got[2].Job)
	evidenceRequireStringPtr(t, "target status state", got[2].State, "failure")
	evidenceRequireStringPtr(t, "target status target_url", got[2].TargetURL, "https://ci.example.test/status/2")
	if got[2].Tests == nil || len(got[2].Tests) != 0 {
		t.Errorf("target status tests = %#v, want empty non-nil slice", got[2].Tests)
	}
	if calls := len(gh.recordedMaxBytes()); calls != 2 {
		t.Errorf("target JobLog calls = %d, want 2", calls)
	}

	empty, err := buildTargetFailure(context.Background(), svc, gh, nil)
	if err != nil {
		t.Fatalf("buildTargetFailure(nil) returned error: %v", err)
	}
	if empty == nil || len(empty) != 0 {
		t.Errorf("buildTargetFailure(nil) = %#v, want empty non-nil slice", empty)
	}

	nilClient, err := buildTargetFailure(context.Background(), svc, nil, inputs[:1])
	if err != nil {
		t.Fatalf("buildTargetFailure(nil client) returned error: %v", err)
	}
	if len(nilClient) != 1 || nilClient[0].Tests == nil || len(nilClient[0].Tests) != 0 {
		t.Errorf("buildTargetFailure(nil client) = %#v, want empty non-nil tests", nilClient)
	}
}

// TestEvidenceDiffCap checks diff files are capped for events while counting all files.
func TestEvidenceDiffCap(t *testing.T) {
	full := make([]string, 0, 105)
	for i := 0; i < 105; i++ {
		full = append(full, fmt.Sprintf("dir/file-%03d.txt", i))
	}
	ext := newEvidenceExternal(full...)
	svc := evidenceNewService(t, 77, ext, nil)
	gh := newEvidenceLogGitHub()
	failure, rows, err := buildSegmentFailure(context.Background(), svc, gh, segmentFailureRef{
		SegmentID: 7,
		Target:    "main",
		Base:      "base-sha",
		Head:      "head-sha",
		Branch:    "train/main/seg",
	}, []failedCheckInput{{
		Source:    "commit_status",
		CheckName: "ci/status",
		State:     "failure",
		TargetURL: "https://ci.example.test/status/3",
	}}, 2)
	if err != nil {
		t.Fatalf("buildSegmentFailure returned error: %v", err)
	}
	if failure.DiffFileCount != 105 {
		t.Errorf("failure.DiffFileCount = %d, want 105", failure.DiffFileCount)
	}
	if len(failure.DiffFiles) != evidenceEventDiffLimit {
		t.Errorf("len(failure.DiffFiles) = %d, want %d", len(failure.DiffFiles), evidenceEventDiffLimit)
	}
	evidenceAssertStrings(t, failure.DiffFiles, full[:evidenceEventDiffLimit], "capped diff files")
	if len(rows) != 1 {
		t.Errorf("failure rows = %d, want 1", len(rows))
	}
	calls := ext.callsSnapshot()
	if len(calls) != 1 || calls[0] != (evidenceDiffCall{projectID: 77, base: "base-sha", head: "head-sha"}) {
		t.Fatalf("SegmentDiffFiles calls = %+v, want one call with project 77 and base/head", calls)
	}
}

// TestEvidenceDiffFailure checks diff errors leave failure evidence intact with an empty diff list.
func TestEvidenceDiffFailure(t *testing.T) {
	cases := []struct {
		name     string
		setup    func(t *testing.T, logger *slog.Logger) *Service
		wantWarn bool
	}{
		{
			name: "external error",
			setup: func(_ *testing.T, logger *slog.Logger) *Service {
				ext := newEvidenceExternal("ignored.go")
				ext.setError(errors.New("external-unavailable: clone unreadable"))
				return evidenceNewService(t, 77, ext, logger)
			},
			wantWarn: true,
		},
		{
			name: "nil external",
			setup: func(_ *testing.T, logger *slog.Logger) *Service {
				return evidenceNewService(t, 77, nil, logger)
			},
			wantWarn: true,
		},
		{
			name: "empty diff",
			setup: func(_ *testing.T, logger *slog.Logger) *Service {
				ext := newEvidenceExternal()
				ext.setFiles([]string{})
				return evidenceNewService(t, 77, ext, logger)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			svc := tc.setup(t, slog.New(slog.NewTextHandler(&buf, nil)))
			gh := newEvidenceLogGitHub()
			failure, rows, err := buildSegmentFailure(context.Background(), svc, gh, segmentFailureRef{
				SegmentID: 9,
				Target:    "main",
				Base:      "base-sha",
				Head:      "head-sha",
				Branch:    "train/main/seg",
			}, []failedCheckInput{{
				Source:        "commit_status",
				CheckName:     "ci/status",
				State:         "failure",
				CommitContext: "ci/status",
				TargetURL:     "https://ci.example.test/status/4",
			}}, 1)
			if err != nil {
				t.Fatalf("buildSegmentFailure returned error: %v", err)
			}
			if failure.DiffFiles == nil || len(failure.DiffFiles) != 0 {
				t.Errorf("failure.DiffFiles = %#v, want empty non-nil slice", failure.DiffFiles)
			}
			if failure.DiffFileCount != 0 {
				t.Errorf("failure.DiffFileCount = %d, want 0", failure.DiffFileCount)
			}
			if len(failure.Checks) != 1 {
				t.Errorf("failure checks = %d, want 1", len(failure.Checks))
			}
			if len(rows) != 1 {
				t.Errorf("failure rows = %d, want 1", len(rows))
			}
			if got := strings.Contains(buf.String(), "reading segment diff failed"); got != tc.wantWarn {
				t.Errorf("warning logged = %v, want %v (log %q)", got, tc.wantWarn, buf.String())
			}
		})
	}
}

// TestEvidenceBuildSegmentFailureCanceled checks context cancellation propagates from diff extraction.
func TestEvidenceBuildSegmentFailureCanceled(t *testing.T) {
	baseInput := failedCheckInput{
		Source:        "commit_status",
		CheckName:     "ci/status",
		State:         "failure",
		CommitContext: "ci/status",
		TargetURL:     "https://ci.example.test/status/4",
	}
	seg := segmentFailureRef{SegmentID: 9, Target: "main", Base: "base-sha", Head: "head-sha", Branch: "train/main/seg"}

	t.Run("canceled context", func(t *testing.T) {
		var buf bytes.Buffer
		ext := newEvidenceExternal("a.go")
		svc := evidenceNewService(t, 77, ext, slog.New(slog.NewTextHandler(&buf, nil)))
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		failure, rows, err := buildSegmentFailure(ctx, svc, newEvidenceLogGitHub(), seg, []failedCheckInput{baseInput}, 1)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("buildSegmentFailure error = %v, want context.Canceled", err)
		}
		if failure.DiffFiles == nil || len(failure.DiffFiles) != 0 || failure.DiffFileCount != 0 {
			t.Fatalf("failure diff = %#v/%d, want empty", failure.DiffFiles, failure.DiffFileCount)
		}
		if len(failure.Checks) != 1 || len(rows) != 1 {
			t.Fatalf("failure checks/rows = %d/%d, want 1/1", len(failure.Checks), len(rows))
		}
		if calls := ext.callsSnapshot(); len(calls) != 0 {
			t.Fatalf("SegmentDiffFiles calls = %+v, want none", calls)
		}
		if buf.Len() != 0 {
			t.Fatalf("canceled context logged warning = %q", buf.String())
		}
	})

	t.Run("external returns canceled", func(t *testing.T) {
		ext := newEvidenceExternal("a.go")
		ext.setError(context.Canceled)
		svc := evidenceNewService(t, 77, ext, nil)
		_, _, err := buildSegmentFailure(context.Background(), svc, newEvidenceLogGitHub(), seg, []failedCheckInput{baseInput}, 1)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("buildSegmentFailure error = %v, want context.Canceled", err)
		}
		if calls := ext.callsSnapshot(); len(calls) != 1 {
			t.Fatalf("SegmentDiffFiles calls = %d, want 1", len(calls))
		}
	})
}

// TestEvidenceProjectIsolation checks each Service passes its own project ID to the external boundary.
func TestEvidenceProjectIsolation(t *testing.T) {
	extA := newEvidenceExternal("a.go")
	extB := newEvidenceExternal("b.go")
	svcA := evidenceNewService(t, 71, extA, nil)
	svcB := evidenceNewService(t, 72, extB, nil)
	segA := segmentFailureRef{SegmentID: 1, Target: "main", Base: "base-a", Head: "head-a", Branch: "branch-a"}
	segB := segmentFailureRef{SegmentID: 2, Target: "main", Base: "base-b", Head: "head-b", Branch: "branch-b"}
	input := failedCheckInput{Source: "commit_status", CheckName: "ci/status", State: "failure"}
	failureA, _, err := buildSegmentFailure(context.Background(), svcA, newEvidenceLogGitHub(), segA, []failedCheckInput{input}, 1)
	if err != nil {
		t.Fatalf("buildSegmentFailure A: %v", err)
	}
	failureB, _, err := buildSegmentFailure(context.Background(), svcB, newEvidenceLogGitHub(), segB, []failedCheckInput{input}, 1)
	if err != nil {
		t.Fatalf("buildSegmentFailure B: %v", err)
	}
	evidenceAssertStrings(t, failureA.DiffFiles, []string{"a.go"}, "project A diff files")
	evidenceAssertStrings(t, failureB.DiffFiles, []string{"b.go"}, "project B diff files")
	callsA := extA.callsSnapshot()
	callsB := extB.callsSnapshot()
	wantA := []evidenceDiffCall{{projectID: 71, base: "base-a", head: "head-a"}}
	wantB := []evidenceDiffCall{{projectID: 72, base: "base-b", head: "head-b"}}
	if !slices.Equal(callsA, wantA) {
		t.Fatalf("project A SegmentDiffFiles calls = %+v, want %+v", callsA, wantA)
	}
	if !slices.Equal(callsB, wantB) {
		t.Fatalf("project B SegmentDiffFiles calls = %+v, want %+v", callsB, wantB)
	}
}

// TestEvidenceEmptyArraysAndPayload checks empty failure collections serialize as arrays and attempts default to one.
func TestEvidenceEmptyArraysAndPayload(t *testing.T) {
	ext := newEvidenceExternal()
	ext.setFiles([]string{})
	svc := evidenceNewService(t, 77, ext, nil)
	gh := newEvidenceLogGitHub()

	failure, rows, err := buildSegmentFailure(context.Background(), svc, gh, segmentFailureRef{
		SegmentID: 1,
		Target:    "main",
		Base:      "base-sha",
		Head:      "base-sha",
		Branch:    "train/main/seg",
	}, nil, 0)
	if err != nil {
		t.Fatalf("buildSegmentFailure returned error: %v", err)
	}
	if failure.Attempts != 1 {
		t.Errorf("failure.Attempts = %d, want 1", failure.Attempts)
	}
	if failure.Checks == nil || len(failure.Checks) != 0 {
		t.Errorf("failure.Checks = %#v, want empty non-nil slice", failure.Checks)
	}
	if failure.DiffFiles == nil || len(failure.DiffFiles) != 0 {
		t.Errorf("failure.DiffFiles = %#v, want empty non-nil slice", failure.DiffFiles)
	}
	if rows == nil || len(rows) != 0 {
		t.Errorf("failure rows = %#v, want empty non-nil slice", rows)
	}
	raw, err := json.Marshal(failure)
	if err != nil {
		t.Fatalf("marshalling failure evidence: %v", err)
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("decoding failure evidence: %v", err)
	}
	if string(fields["checks"]) != "[]" {
		t.Errorf("failure.checks JSON = %s, want []", fields["checks"])
	}
	if string(fields["diff_files"]) != "[]" {
		t.Errorf("failure.diff_files JSON = %s, want []", fields["diff_files"])
	}

	checks, err := buildTargetFailure(context.Background(), svc, gh, []failedCheckInput{{
		Source:    "commit_status",
		CheckName: "ci/status",
		State:     "failure",
		TargetURL: "https://ci.example.test/status/5",
	}})
	if err != nil {
		t.Fatalf("buildTargetFailure returned error: %v", err)
	}
	checkRaw, err := json.Marshal(checks[0])
	if err != nil {
		t.Fatalf("marshalling failure check: %v", err)
	}
	var checkFields map[string]json.RawMessage
	if err = json.Unmarshal(checkRaw, &checkFields); err != nil {
		t.Fatalf("decoding failure check: %v", err)
	}
	if string(checkFields["tests"]) != "[]" {
		t.Errorf("failure check tests JSON = %s, want []", checkFields["tests"])
	}

	payloadRaw, err := json.Marshal(SegmentFailedPayload{
		Target:        "main",
		SchemaVersion: storeEventSchemaVersion,
		SegmentID:     1,
		RunIDs:        []int64{},
		Failure:       eventFailureEvidence(failure),
	})
	if err != nil {
		t.Fatalf("marshalling segment_failed payload: %v", err)
	}
	var payloadFields map[string]json.RawMessage
	if err = json.Unmarshal(payloadRaw, &payloadFields); err != nil {
		t.Fatalf("decoding segment_failed payload: %v", err)
	}
	var payloadFailure FailureEvidence
	if err = json.Unmarshal(payloadFields["failure"], &payloadFailure); err != nil {
		t.Fatalf("decoding payload failure: %v", err)
	}
	if payloadFailure.Checks == nil || payloadFailure.DiffFiles == nil || payloadFailure.Attempts != 1 {
		t.Fatalf("payload failure = %#v, want non-nil arrays and attempts 1", payloadFailure)
	}
}

// TestEvidenceEventReadyPayload checks populated failure evidence remains event-ready.
func TestEvidenceEventReadyPayload(t *testing.T) {
	ext := newEvidenceExternal("a.go", "b.go")
	svc := evidenceNewService(t, 77, ext, nil)
	gh := newEvidenceLogGitHub()
	gh.setLog(11, "--- FAIL: TestPayload (0.00s)\n")
	runID := int64(501)
	failure, _, err := buildSegmentFailure(context.Background(), svc, gh, segmentFailureRef{
		SegmentID: 5, Target: "main", Base: "base-sha", Head: "head-sha", Branch: "train/main/seg",
	}, []failedCheckInput{{
		InternalRunID: &runID,
		GitHubRunID:   902,
		Source:        "check_run",
		CheckName:     "unit",
		AppID:         9,
		Conclusion:    "failure",
		JobName:       "unit",
		JobID:         11,
		LogURL:        "https://example.test/job/11",
	}}, 2)
	if err != nil {
		t.Fatalf("buildSegmentFailure returned error: %v", err)
	}
	raw, err := json.Marshal(SegmentFailedPayload{
		Target:        "main",
		SchemaVersion: storeEventSchemaVersion,
		SegmentID:     5,
		RunIDs:        []int64{902},
		Failure:       eventFailureEvidence(failure),
	})
	if err != nil {
		t.Fatalf("marshalling segment_failed payload: %v", err)
	}
	var decoded SegmentFailedPayload
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decoding segment_failed payload: %v", err)
	}
	if decoded.Target != "main" || decoded.SegmentID != 5 || !slices.Equal(decoded.RunIDs, []int64{902}) {
		t.Fatalf("decoded payload identity = %+v", decoded)
	}
	ev := decoded.Failure
	if ev.Attempts != 2 || ev.DiffFileCount != 2 || !slices.Equal(ev.DiffFiles, []string{"a.go", "b.go"}) {
		t.Fatalf("decoded payload failure = %+v", ev)
	}
	if len(ev.Checks) != 1 || ev.Checks[0].Check != "unit" || !slices.Equal(ev.Checks[0].Tests, []string{"TestPayload"}) {
		t.Fatalf("decoded payload checks = %+v", ev.Checks)
	}
	if ev.Checks[0].RunID == nil || *ev.Checks[0].RunID != 902 {
		t.Fatalf("decoded payload check run_id = %v, want 902", ev.Checks[0].RunID)
	}
}

// TestEvidenceCollectRunFailureDetails checks failed required jobs fetch logs and extract deduplicated tests.
func TestEvidenceCollectRunFailureDetails(t *testing.T) {
	var buf bytes.Buffer
	svc := evidenceNewService(t, 77, nil, slog.New(slog.NewTextHandler(&buf, nil)))
	gh := newEvidenceLogGitHub()
	gh.setLog(11, "--- FAIL: TestFirst (0.01s)\n  ✕ renders missing files (12 ms)\n--- FAIL: TestDup (0.00s)\n")
	gh.setLogError(22, errors.New("log storage unavailable"))
	gh.setLog(12, "--- FAIL: TestDup (0.00s)\n--- FAIL: TestSecond (0.00s)\n")
	gh.setLog(33, "--- FAIL: TestIgnored (0.00s)\n")

	obs := runObservation{Jobs: []github.Job{
		{ID: 11, Name: "unit", Conclusion: "failure"},
		{ID: 22, Name: "lint", Conclusion: "timed_out"},
		{ID: 12, Name: "integration", Conclusion: "failure"},
		{ID: 33, Name: "ignored", Conclusion: "failure"},
		{ID: 44, Name: "docs", Conclusion: "success"},
		{ID: 0, Name: "compile", Conclusion: "failure"},
	}}
	required := map[string]bool{"unit": true, "lint": true, "integration": true, "docs": true, "compile": true}
	failedJobs, failedTests := collectRunFailureDetails(context.Background(), svc, gh, obs, required)
	evidenceAssertStrings(t, failedJobs, []string{"unit", "lint", "integration", "compile"}, "failed jobs")
	evidenceAssertStrings(t, failedTests, []string{"TestFirst", "renders missing files", "TestDup", "TestSecond"}, "failed tests")
	maxBytes := gh.recordedMaxBytes()
	if len(maxBytes) != 3 {
		t.Fatalf("JobLog calls = %d, want 3", len(maxBytes))
	}
	for i, got := range maxBytes {
		if got != evidenceLogTailBytes {
			t.Errorf("JobLog call %d maxBytes = %d, want %d", i, got, evidenceLogTailBytes)
		}
	}
	if !strings.Contains(buf.String(), "reading failed job log") {
		t.Fatalf("warning log = %q, want failed job log warning", buf.String())
	}

	jobs, tests := collectRunFailureDetails(context.Background(), svc, nil, obs, required)
	if len(jobs) != 4 || tests == nil || len(tests) != 0 {
		t.Fatalf("collectRunFailureDetails(nil client) = %v/%#v, want jobs and empty non-nil tests", jobs, tests)
	}
}

// TestEvidenceLifecycleFailureUsesExternalAndLogs checks check lifecycle failures use external diff and job log parsing.
func TestEvidenceLifecycleFailureUsesExternalAndLogs(t *testing.T) {
	env := newLCEnv(t, nil)
	env.seedTarget(nil)
	pr := 107
	seg := env.seedSegment("train/main/evidence", "head-evidence", "segment", checkStateChecking, &pr, nil)
	env.gh.setRequired("main", github.RequiredCheck{Context: "unit", AppID: 9})
	started := env.now.Add(-2 * time.Minute)
	ended := env.now.Add(-time.Minute)
	env.gh.setCheckRuns(seg.Head, github.CheckRun{
		ID: 561, Name: "unit", AppID: 9, Status: "completed", Conclusion: "failure",
		CheckSuiteID: 760, HeadSHA: seg.Head, StartedAt: started, CompletedAt: ended,
		DetailsURL: "https://example.test/check/561",
	})
	run := github.WorkflowRun{
		ID: 960, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "failure",
		HeadSHA: seg.Head, CheckSuiteID: 760, RunAttempt: 2,
		StartedAt: started, UpdatedAt: ended, URL: "https://example.test/runs/960", PullRequests: []int{pr},
	}
	env.gh.setWorkflowRuns(seg.Head, run)
	env.gh.setJobs(run.ID, github.Job{
		ID: 82, RunID: run.ID, Name: "unit", Status: "completed", Conclusion: "failure",
		URL: "https://example.test/jobs/82", Labels: []string{"ubuntu-latest"},
	})
	env.gh.mu.Lock()
	env.gh.logs[82] = "--- FAIL: TestLifecycleEvidence (0.00s)\n"
	env.gh.mu.Unlock()
	ext := newEvidenceExternal("a.go", "b.go")
	env.svc.external = ext

	if err := env.pollChecks(); err != nil {
		t.Fatalf("pollChecks: %v", err)
	}
	got := env.segment(seg.ID)
	if got.State != checkStateFailed || got.DiffFiles != `["a.go","b.go"]` {
		t.Fatalf("failed segment = %+v", got)
	}
	runs := env.runs(seg.ID)
	if len(runs) != 1 || runs[0].FailedJobs != `["unit"]` || runs[0].FailedTests != `["TestLifecycleEvidence"]` {
		t.Fatalf("stored failed run = %+v", runs)
	}
	events := env.events()
	var failedEvent *Event
	for i := range events {
		if events[i].Type == "segment_failed" {
			failedEvent = &events[i]
		}
	}
	if failedEvent == nil || failedEvent.Failure == nil {
		t.Fatalf("segment_failed event missing failure: %+v", events)
	}
	failure := failedEvent.Failure
	if failure.Attempts != 2 || failure.DiffFileCount != 2 || !slices.Equal(failure.DiffFiles, []string{"a.go", "b.go"}) {
		t.Fatalf("failure summary = %+v", failure)
	}
	if len(failure.Checks) != 1 || !slices.Equal(failure.Checks[0].Tests, []string{"TestLifecycleEvidence"}) {
		t.Fatalf("failure check = %+v", failure.Checks)
	}
	rows := env.failures(seg.ID)
	if len(rows) != 1 {
		t.Fatalf("failure rows len = %d, want 1", len(rows))
	}
	row := rows[0]
	if row.Test != "TestLifecycleEvidence" || row.DiffFileCount != 2 || row.DiffFilesJSON != `["a.go","b.go"]` {
		t.Fatalf("failure row = %+v", row)
	}
	var evidence FailureCheck
	if err := json.Unmarshal([]byte(row.Evidence), &evidence); err != nil {
		t.Fatalf("failure row evidence = %q err=%v", row.Evidence, err)
	}
	if !slices.Equal(evidence.Tests, []string{"TestLifecycleEvidence"}) {
		t.Fatalf("failure row evidence tests = %v", evidence.Tests)
	}
	calls := ext.callsSnapshot()
	if len(calls) != 1 || calls[0] != (evidenceDiffCall{projectID: 7, base: seg.Base, head: seg.Head}) {
		t.Fatalf("SegmentDiffFiles calls = %+v, want one call with segment project/base/head", calls)
	}
}

func evidenceAssertStrings(t *testing.T, got, want []string, label string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s = %#v, want %#v", label, got, want)
	}
}

func evidenceRequireStringPtr(t *testing.T, label string, got *string, want string) {
	t.Helper()
	if got == nil || *got != want {
		t.Errorf("%s = %v, want %q", label, got, want)
	}
}

func evidenceRequireNilString(t *testing.T, label string, got *string) {
	t.Helper()
	if got != nil {
		t.Errorf("%s = %q, want nil", label, *got)
	}
}

func evidenceRequireInt64Ptr(t *testing.T, label string, got *int64, want int64) {
	t.Helper()
	if got == nil || *got != want {
		t.Errorf("%s = %v, want %d", label, got, want)
	}
}

func evidenceRequireNilInt64Ptr(t *testing.T, label string, got *int64) {
	t.Helper()
	if got != nil {
		t.Errorf("%s = %d, want nil", label, *got)
	}
}

func evidenceRequireRow(t *testing.T, got, want failureRow, internalRunID int64) {
	t.Helper()
	if want.RunID == nil && internalRunID != 0 {
		id := internalRunID
		want.RunID = &id
	}
	if (got.RunID == nil) != (want.RunID == nil) {
		t.Errorf("row %q run_id = %v, want %v", want.CheckName, got.RunID, want.RunID)
	} else if got.RunID != nil && *got.RunID != *want.RunID {
		t.Errorf("row %q run_id = %d, want %d", want.CheckName, *got.RunID, *want.RunID)
	}
	if got.Source != want.Source || got.CheckName != want.CheckName || got.AppID != want.AppID {
		t.Errorf("row identity = {%q %q %d}, want {%q %q %d}",
			got.Source, got.CheckName, got.AppID, want.Source, want.CheckName, want.AppID)
	}
	if got.Context != want.Context || got.Test != want.Test || got.Job != want.Job {
		t.Errorf("row fields = {context %q test %q job %q}, want {%q %q %q}",
			got.Context, got.Test, got.Job, want.Context, want.Test, want.Job)
	}
	if got.Conclusion != want.Conclusion || got.State != want.State || got.LogURL != want.LogURL || got.TargetURL != want.TargetURL {
		t.Errorf("row fields = {conclusion %q state %q log_url %q target_url %q}, want {%q %q %q %q}",
			got.Conclusion, got.State, got.LogURL, got.TargetURL,
			want.Conclusion, want.State, want.LogURL, want.TargetURL)
	}
}
