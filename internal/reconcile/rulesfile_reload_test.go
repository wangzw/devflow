package reconcile

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/reconcile/rules"
)

const (
	rulesReloadValidA = `status-labels: [in-progress]
within: []
previous: []
issue-state: []
`
	rulesReloadValidB = `status-labels: [in-progress, needs-info]
within:
  - {after: returned, kind: unit, expect: [started], limit: 30m, tell: [assignee]}
previous: []
issue-state: []
`
	rulesReloadInvalidMissing = `status-labels: []`
	rulesReloadInvalidUnknown = `status-labels: []
within: []
previous: []
issue-state: []
extra: true
`
)

func writeRules(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write rules file: %v", err)
	}
}

func countingParse(calls *int) func([]byte) (*rules.Rules, error) {
	return func(data []byte) (*rules.Rules, error) {
		*calls++
		return rules.Parse(data)
	}
}

func rulesLabels(t *testing.T, got *rules.Rules) []string {
	t.Helper()
	if got == nil {
		t.Fatal("rules are nil")
	}
	return got.StatusLabels
}

func checkReloadProblem(t *testing.T, problem, path string, wantErr error) {
	t.Helper()
	if !strings.Contains(problem, path) {
		t.Fatalf("problem = %q, want path %q", problem, path)
	}
	if n := strings.Count(problem, path); n != 1 {
		t.Fatalf("problem = %q contains path %d times, want 1", problem, n)
	}
	if !strings.Contains(problem, wantErr.Error()) {
		t.Fatalf("problem = %q, want error %q", problem, wantErr)
	}
}

// TestRulesReloadValidStaysValid checks that unchanged valid content keeps the
// parsed rules without parsing again and changed content replaces them.
func TestRulesReloadValidStaysValid(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "rules.yaml")
	writeRules(t, path, rulesReloadValidA)

	calls := 0
	f := newRulesFile(path)
	f.parse = countingParse(&calls)

	first, problem := f.refresh()
	if problem != "" {
		t.Fatalf("first refresh problem = %q, want empty", problem)
	}
	if got := rulesLabels(t, first); !slices.Equal(got, []string{"in-progress"}) {
		t.Fatalf("first refresh labels = %q, want [in-progress]", got)
	}
	if calls != 1 {
		t.Fatalf("parse calls after first refresh = %d, want 1", calls)
	}

	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatalf("change modification time: %v", err)
	}
	second, problem := f.refresh()
	if problem != "" {
		t.Fatalf("unchanged refresh problem = %q, want empty", problem)
	}
	if second != first {
		t.Fatal("unchanged content returned a different *rules.Rules")
	}
	if calls != 1 {
		t.Fatalf("parse calls after unchanged refresh = %d, want 1", calls)
	}

	writeRules(t, path, rulesReloadValidB)
	third, problem := f.refresh()
	if problem != "" {
		t.Fatalf("changed refresh problem = %q, want empty", problem)
	}
	if got := rulesLabels(t, third); !slices.Equal(got, []string{"in-progress", "needs-info"}) {
		t.Fatalf("changed refresh labels = %q, want [in-progress needs-info]", got)
	}
	if len(third.Within) != 1 {
		t.Fatalf("changed refresh within rules = %d, want 1", len(third.Within))
	}
	if calls != 2 {
		t.Fatalf("parse calls after changed refresh = %d, want 2", calls)
	}

	writeRules(t, path, rulesReloadValidA)
	fourth, problem := f.refresh()
	if problem != "" {
		t.Fatalf("reverted refresh problem = %q, want empty", problem)
	}
	if got := rulesLabels(t, fourth); !slices.Equal(got, []string{"in-progress"}) {
		t.Fatalf("reverted refresh labels = %q, want [in-progress]", got)
	}
	if calls != 3 {
		t.Fatalf("parse calls after reverted refresh = %d, want 3", calls)
	}
}

// TestRulesReloadValidInvalidValid checks that invalid content keeps the last
// valid rules, reports a problem only on the second consecutive check, and
// clears the count when valid content returns.
func TestRulesReloadValidInvalidValid(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "rules.yaml")
	writeRules(t, path, rulesReloadValidA)

	calls := 0
	f := newRulesFile(path)
	f.parse = countingParse(&calls)

	valid, problem := f.refresh()
	if problem != "" {
		t.Fatalf("valid refresh problem = %q, want empty", problem)
	}
	rulesLabels(t, valid)

	writeRules(t, path, rulesReloadInvalidMissing)
	_, parseErr := rules.Parse([]byte(rulesReloadInvalidMissing))
	if parseErr == nil {
		t.Fatal("invalid fixture parsed without error")
	}

	firstInvalid, problem := f.refresh()
	if problem != "" {
		t.Fatalf("first invalid problem = %q, want empty", problem)
	}
	if firstInvalid != valid {
		t.Fatal("first invalid refresh did not keep the previous valid rules")
	}
	if calls != 2 {
		t.Fatalf("parse calls after first invalid = %d, want 2", calls)
	}

	secondInvalid, problem := f.refresh()
	if secondInvalid != valid {
		t.Fatal("second invalid refresh did not keep the previous valid rules")
	}
	checkReloadProblem(t, problem, path, parseErr)
	if calls != 2 {
		t.Fatalf("unchanged invalid content reparsed: calls = %d, want 2", calls)
	}

	writeRules(t, path, rulesReloadValidB)
	recovered, problem := f.refresh()
	if problem != "" {
		t.Fatalf("recovered problem = %q, want empty", problem)
	}
	if got := rulesLabels(t, recovered); !slices.Equal(got, []string{"in-progress", "needs-info"}) {
		t.Fatalf("recovered labels = %q, want [in-progress needs-info]", got)
	}
	if calls != 3 {
		t.Fatalf("parse calls after recovery = %d, want 3", calls)
	}

	writeRules(t, path, rulesReloadInvalidMissing)
	invalidAgain, problem := f.refresh()
	if problem != "" {
		t.Fatalf("invalid after recovery problem = %q, want empty", problem)
	}
	if invalidAgain != recovered {
		t.Fatal("invalid after recovery did not keep the recovered rules")
	}
}

// TestRulesReloadConsecutiveInvalidUsesLatestError checks that a second
// consecutive invalid check names the path and the most recent error.
func TestRulesReloadConsecutiveInvalidUsesLatestError(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "rules.yaml")
	writeRules(t, path, rulesReloadInvalidMissing)

	f := newRulesFile(path)
	first, problem := f.refresh()
	if first != nil || problem != "" {
		t.Fatalf("first invalid = (%v, %q), want (nil, empty)", first, problem)
	}
	_, firstErr := rules.Parse([]byte(rulesReloadInvalidMissing))

	writeRules(t, path, rulesReloadInvalidUnknown)
	_, secondErr := rules.Parse([]byte(rulesReloadInvalidUnknown))
	if secondErr == nil || firstErr == nil {
		t.Fatal("invalid fixtures parsed without error")
	}
	if firstErr.Error() == secondErr.Error() {
		t.Fatal("invalid fixtures produced the same error")
	}

	second, problem := f.refresh()
	if second != nil {
		t.Fatal("invalid refresh returned non-nil rules")
	}
	checkReloadProblem(t, problem, path, secondErr)
	if strings.Contains(problem, firstErr.Error()) {
		t.Fatalf("problem = %q still contains earlier error %q", problem, firstErr)
	}

	third, sameProblem := f.refresh()
	if third != nil {
		t.Fatal("unchanged invalid refresh returned non-nil rules")
	}
	if sameProblem != problem {
		t.Fatalf("unchanged invalid problem = %q, want %q", sameProblem, problem)
	}
}

// TestRulesReloadMissingFile checks that a missing file counts as invalid only
// after two checks and recovers once the file is created.
func TestRulesReloadMissingFile(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "missing.yaml")
	f := newRulesFile(path)

	first, problem := f.refresh()
	if first != nil || problem != "" {
		t.Fatalf("first missing refresh = (%v, %q), want (nil, empty)", first, problem)
	}
	_, readErr := os.ReadFile(path)
	if readErr == nil {
		t.Fatal("missing fixture file was readable")
	}

	second, problem := f.refresh()
	if second != nil {
		t.Fatal("second missing refresh returned non-nil rules")
	}
	checkReloadProblem(t, problem, path, readErr)

	writeRules(t, path, rulesReloadValidA)
	recovered, problem := f.refresh()
	if problem != "" {
		t.Fatalf("recovered missing file problem = %q, want empty", problem)
	}
	if got := rulesLabels(t, recovered); !slices.Equal(got, []string{"in-progress"}) {
		t.Fatalf("recovered labels = %q, want [in-progress]", got)
	}
}

// TestRulesReloadReadFailureKeepsRules checks that an unreadable file retains
// the previous valid rules and recovers when the file is readable again.
func TestRulesReloadReadFailureKeepsRules(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "rules.yaml")
	backup := filepath.Join(dir, "rules.yaml.bak")
	writeRules(t, path, rulesReloadValidA)

	f := newRulesFile(path)
	valid, problem := f.refresh()
	if problem != "" {
		t.Fatalf("valid refresh problem = %q, want empty", problem)
	}
	rulesLabels(t, valid)

	if err := os.Rename(path, backup); err != nil {
		t.Fatalf("move rules file aside: %v", err)
	}
	firstMissing, problem := f.refresh()
	if problem != "" {
		t.Fatalf("first missing problem = %q, want empty", problem)
	}
	if firstMissing != valid {
		t.Fatal("first missing refresh did not keep the previous valid rules")
	}
	_, readErr := os.ReadFile(path)
	if readErr == nil {
		t.Fatal("moved rules file was readable")
	}
	secondMissing, problem := f.refresh()
	if secondMissing != valid {
		t.Fatal("second missing refresh did not keep the previous valid rules")
	}
	checkReloadProblem(t, problem, path, readErr)

	if err := os.Rename(backup, path); err != nil {
		t.Fatalf("restore rules file: %v", err)
	}
	restored, problem := f.refresh()
	if problem != "" {
		t.Fatalf("restored problem = %q, want empty", problem)
	}
	if got := rulesLabels(t, restored); !slices.Equal(got, []string{"in-progress"}) {
		t.Fatalf("restored labels = %q, want [in-progress]", got)
	}
}

// TestRulesReloadEmptyFile checks that an empty file is invalid, keeps the
// previous valid rules, and reports the empty-content error after two checks.
func TestRulesReloadEmptyFile(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "rules.yaml")
	writeRules(t, path, rulesReloadValidA)
	f := newRulesFile(path)

	valid, problem := f.refresh()
	if problem != "" {
		t.Fatalf("valid refresh problem = %q, want empty", problem)
	}
	rulesLabels(t, valid)

	writeRules(t, path, "")
	_, parseErr := rules.Parse(nil)
	if parseErr == nil {
		t.Fatal("empty fixture parsed without error")
	}
	firstEmpty, problem := f.refresh()
	if problem != "" {
		t.Fatalf("first empty problem = %q, want empty", problem)
	}
	if firstEmpty != valid {
		t.Fatal("first empty refresh did not keep the previous valid rules")
	}
	secondEmpty, problem := f.refresh()
	if secondEmpty != valid {
		t.Fatal("second empty refresh did not keep the previous valid rules")
	}
	checkReloadProblem(t, problem, path, parseErr)

	writeRules(t, path, rulesReloadValidB)
	recovered, problem := f.refresh()
	if problem != "" {
		t.Fatalf("recovered empty file problem = %q, want empty", problem)
	}
	if got := rulesLabels(t, recovered); !slices.Equal(got, []string{"in-progress", "needs-info"}) {
		t.Fatalf("recovered labels = %q, want [in-progress needs-info]", got)
	}
}

// TestRulesReloadReadErrorThenParseError checks that a read error followed by a
// parse error counts as two consecutive invalid checks and reports the parse error.
func TestRulesReloadReadErrorThenParseError(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "rules.yaml")
	_, readErr := os.ReadFile(path)
	if readErr == nil {
		t.Fatal("missing fixture file was readable")
	}
	f := newRulesFile(path)

	first, problem := f.refresh()
	if first != nil || problem != "" {
		t.Fatalf("first missing refresh = (%v, %q), want (nil, empty)", first, problem)
	}

	writeRules(t, path, rulesReloadInvalidMissing)
	_, parseErr := rules.Parse([]byte(rulesReloadInvalidMissing))
	if parseErr == nil {
		t.Fatal("invalid fixture parsed without error")
	}
	second, problem := f.refresh()
	if second != nil {
		t.Fatal("second invalid returned non-nil rules")
	}
	checkReloadProblem(t, problem, path, parseErr)
	if strings.Contains(problem, readErr.Error()) {
		t.Fatalf("problem = %q still contains earlier read error %q", problem, readErr)
	}

	third, sameProblem := f.refresh()
	if third != nil {
		t.Fatal("unchanged invalid refresh returned non-nil rules")
	}
	if sameProblem != problem {
		t.Fatalf("unchanged invalid problem = %q, want %q", sameProblem, problem)
	}
}

// TestRulesReloadRecoversOriginalContent checks that restoring content that
// was valid before an invalid change recovers the original rules.
func TestRulesReloadRecoversOriginalContent(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "rules.yaml")
	writeRules(t, path, rulesReloadValidA)
	calls := 0
	f := newRulesFile(path)
	f.parse = countingParse(&calls)

	valid, problem := f.refresh()
	if problem != "" {
		t.Fatalf("valid refresh problem = %q, want empty", problem)
	}
	rulesLabels(t, valid)

	writeRules(t, path, rulesReloadInvalidMissing)
	invalid, problem := f.refresh()
	if problem != "" {
		t.Fatalf("first invalid problem = %q, want empty", problem)
	}
	if invalid != valid {
		t.Fatal("first invalid refresh did not keep the previous valid rules")
	}

	writeRules(t, path, rulesReloadValidA)
	recovered, problem := f.refresh()
	if problem != "" {
		t.Fatalf("recovered problem = %q, want empty", problem)
	}
	if got := rulesLabels(t, recovered); !slices.Equal(got, []string{"in-progress"}) {
		t.Fatalf("recovered labels = %q, want [in-progress]", got)
	}
	if calls != 3 {
		t.Fatalf("parse calls after recovery = %d, want 3", calls)
	}
}

// TestRulesReloadCurrentBeforeRefresh checks that current returns nil rules and
// no problem before the first refresh without reading the file.
func TestRulesReloadCurrentBeforeRefresh(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "missing.yaml")
	calls := 0
	f := newRulesFile(path)
	f.parse = countingParse(&calls)

	for range 3 {
		got, problem := f.current()
		if got != nil || problem != "" {
			t.Fatalf("current before refresh = (%v, %q), want (nil, empty)", got, problem)
		}
	}
	if calls != 0 {
		t.Fatalf("parse calls after current before refresh = %d, want 0", calls)
	}
}

// TestRulesReloadCurrentDoesNotCount checks that current returns the latest
// refresh result without reading the file or advancing the invalid count.
func TestRulesReloadCurrentDoesNotCount(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "rules.yaml")
	writeRules(t, path, rulesReloadInvalidMissing)
	f := newRulesFile(path)

	initial, problem := f.refresh()
	if initial != nil || problem != "" {
		t.Fatalf("first invalid = (%v, %q), want (nil, empty)", initial, problem)
	}
	for range 2 {
		got, reused := f.current()
		if got != nil || reused != "" {
			t.Fatalf("reused result = (%v, %q), want (nil, empty)", got, reused)
		}
	}

	_, parseErr := rules.Parse([]byte(rulesReloadInvalidMissing))
	if parseErr == nil {
		t.Fatal("invalid fixture parsed without error")
	}
	second, problem := f.refresh()
	if second != nil {
		t.Fatal("second invalid returned non-nil rules")
	}
	checkReloadProblem(t, problem, path, parseErr)

	writeRules(t, path, rulesReloadValidA)
	stale, staleProblem := f.current()
	if stale != nil || staleProblem != problem {
		t.Fatalf("current after file change = (%v, %q), want latest refresh (%v, %q)", stale, staleProblem, nil, problem)
	}
	valid, problem := f.refresh()
	if problem != "" {
		t.Fatalf("recovered problem = %q, want empty", problem)
	}
	rulesLabels(t, valid)
	same, sameProblem := f.current()
	if same != valid || sameProblem != "" {
		t.Fatalf("current after recovery = (%v, %q), want latest refresh (%v, empty)", same, sameProblem, valid)
	}
}

// TestRulesReloadInvalidAtStartupThenFixed checks that invalid content at
// startup yields no rules and no problem at first, then recovers when fixed.
func TestRulesReloadInvalidAtStartupThenFixed(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "rules.yaml")
	writeRules(t, path, rulesReloadInvalidMissing)
	f := newRulesFile(path)

	startup, problem := f.refresh()
	if startup != nil || problem != "" {
		t.Fatalf("startup invalid = (%v, %q), want (nil, empty)", startup, problem)
	}

	writeRules(t, path, rulesReloadValidB)
	fixed, problem := f.refresh()
	if problem != "" {
		t.Fatalf("fixed problem = %q, want empty", problem)
	}
	if got := rulesLabels(t, fixed); !slices.Equal(got, []string{"in-progress", "needs-info"}) {
		t.Fatalf("fixed labels = %q, want [in-progress needs-info]", got)
	}
}

// TestRulesReloadInvalidAtStartupTwiceThenFixed checks that invalid content at
// startup reports a problem on the second check and recovers when fixed.
func TestRulesReloadInvalidAtStartupTwiceThenFixed(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "rules.yaml")
	writeRules(t, path, rulesReloadInvalidMissing)
	_, parseErr := rules.Parse([]byte(rulesReloadInvalidMissing))
	if parseErr == nil {
		t.Fatal("invalid fixture parsed without error")
	}

	f := newRulesFile(path)
	first, problem := f.refresh()
	if first != nil || problem != "" {
		t.Fatalf("first invalid = (%v, %q), want (nil, empty)", first, problem)
	}
	second, problem := f.refresh()
	if second != nil {
		t.Fatal("second invalid returned non-nil rules")
	}
	checkReloadProblem(t, problem, path, parseErr)

	writeRules(t, path, rulesReloadValidA)
	fixed, problem := f.refresh()
	if problem != "" {
		t.Fatalf("fixed problem = %q, want empty", problem)
	}
	if got := rulesLabels(t, fixed); !slices.Equal(got, []string{"in-progress"}) {
		t.Fatalf("fixed labels = %q, want [in-progress]", got)
	}
}
