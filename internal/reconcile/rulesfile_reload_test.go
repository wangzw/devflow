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
	if !strings.Contains(problem, path) || !strings.Contains(problem, parseErr.Error()) {
		t.Fatalf("second invalid problem = %q, want path %q and error %q", problem, path, parseErr)
	}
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
	if !strings.Contains(problem, path) || !strings.Contains(problem, secondErr.Error()) {
		t.Fatalf("problem = %q, want path %q and latest error %q", problem, path, secondErr)
	}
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
	if !strings.Contains(problem, path) || !strings.Contains(problem, readErr.Error()) {
		t.Fatalf("missing problem = %q, want path %q and error %q", problem, path, readErr)
	}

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
	if !strings.Contains(problem, path) || !strings.Contains(problem, readErr.Error()) {
		t.Fatalf("missing problem = %q, want path %q and error %q", problem, path, readErr)
	}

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

// TestRulesReloadResultDoesNotCount checks that reusing the last result does
// not advance the consecutive invalid count.
func TestRulesReloadResultDoesNotCount(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "rules.yaml")
	writeRules(t, path, rulesReloadInvalidMissing)
	f := newRulesFile(path)

	initial, problem := f.refresh()
	if initial != nil || problem != "" {
		t.Fatalf("first invalid = (%v, %q), want (nil, empty)", initial, problem)
	}
	for range 2 {
		got, reused := f.result()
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
	if !strings.Contains(problem, path) || !strings.Contains(problem, parseErr.Error()) {
		t.Fatalf("second invalid problem = %q, want path %q and error %q", problem, path, parseErr)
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
	if !strings.Contains(problem, path) || !strings.Contains(problem, parseErr.Error()) {
		t.Fatalf("startup problem = %q, want path %q and error %q", problem, path, parseErr)
	}

	writeRules(t, path, rulesReloadValidA)
	fixed, problem := f.refresh()
	if problem != "" {
		t.Fatalf("fixed problem = %q, want empty", problem)
	}
	if got := rulesLabels(t, fixed); !slices.Equal(got, []string{"in-progress"}) {
		t.Fatalf("fixed labels = %q, want [in-progress]", got)
	}
}
