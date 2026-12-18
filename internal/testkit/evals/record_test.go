package evals

import (
	"testing"
	"time"
)

// TestJudgeMergeAndClone checks that merging orders actions and renumbers
// them, and that cloning a record detaches its mutable fields.
func TestJudgeMergeAndClone(t *testing.T) {
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	first := Action{Start: base.Add(time.Second), End: base.Add(2 * time.Second), Seq: 7}
	before := Action{Start: base, End: base.Add(time.Second), Seq: 9}
	merged := MergeActions([]Action{first, before, {Start: base, End: base.Add(3 * time.Second), Seq: 11}})
	if len(merged) != 3 {
		t.Fatalf("merged length = %d", len(merged))
	}
	if !merged[0].Start.Equal(base) || merged[0].Seq != 0 || !merged[1].Start.Equal(base) || merged[1].Seq != 1 || !merged[2].Start.Equal(base.Add(time.Second)) || merged[2].Seq != 2 {
		t.Errorf("merged order = %+v", merged)
	}
	if first.Seq != 7 || before.Seq != 9 {
		t.Errorf("input mutated: %+v, %+v", first, before)
	}

	original := Record{
		Actions: []Action{{Args: []byte(`{"a":1}`), Result: []byte(`"ok"`)}},
		Ledger:  []byte(`{"p":{}}`),
		Issues: map[string][]Issue{
			"p": {{
				Labels:     []string{"x"},
				ReopenedAt: []time.Time{base.Add(-time.Hour), base},
				Assignees:  []string{"u"},
				Comments:   []IssueComment{{Body: "c"}},
			}},
		},
		Heads: map[string]map[string]string{"p": {"main": "abc"}},
		Local: map[string][]string{"p": {"task/x"}},
		Files: map[string]string{"a.md": "one"},
	}
	clone := original.Clone()
	clone.Actions[0].Args[0] = 'X'
	clone.Actions[0].Result[0] = 'Y'
	clone.Ledger[0] = 'Z'
	clone.Issues["p"][0].Labels[0] = "changed"
	clone.Issues["p"][0].ReopenedAt[0] = base.Add(-2 * time.Hour)
	clone.Issues["p"][0].Assignees[0] = "changed"
	clone.Issues["p"][0].Comments[0].Body = "changed"
	clone.Heads["p"]["main"] = "changed"
	clone.Local["p"][0] = "changed"
	clone.Files["a.md"] = "changed"

	if string(original.Actions[0].Args) != `{"a":1}` || string(original.Actions[0].Result) != `"ok"` {
		t.Errorf("original action mutated: %+v", original.Actions[0])
	}
	if string(original.Ledger) != `{"p":{}}` {
		t.Errorf("original ledger mutated: %s", original.Ledger)
	}
	if original.Issues["p"][0].Labels[0] != "x" || original.Issues["p"][0].Assignees[0] != "u" || original.Issues["p"][0].Comments[0].Body != "c" {
		t.Errorf("original issue mutated: %+v", original.Issues["p"][0])
	}
	if !original.Issues["p"][0].ReopenedAt[0].Equal(base.Add(-time.Hour)) {
		t.Errorf("original ReopenedAt mutated: %v", original.Issues["p"][0].ReopenedAt)
	}
	if original.Heads["p"]["main"] != "abc" || original.Local["p"][0] != "task/x" || original.Files["a.md"] != "one" {
		t.Errorf("original maps mutated: %+v %+v %+v", original.Heads, original.Local, original.Files)
	}
}

// TestJudgeMergeStableOrder checks that actions with the same Start keep their
// input order even when End and Name distinguish them.
func TestJudgeMergeStableOrder(t *testing.T) {
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	first := Action{Start: base, End: base.Add(2 * time.Second), Name: "second"}
	second := Action{Start: base, End: base.Add(time.Second), Name: "first"}
	third := Action{Start: base.Add(-time.Second), End: base, Name: "earlier"}

	merged := MergeActions([]Action{first, second, third})
	want := []Action{third, first, second}
	if len(merged) != len(want) {
		t.Fatalf("merged length = %d, want %d", len(merged), len(want))
	}
	for i := range want {
		if merged[i].Name != want[i].Name || !merged[i].End.Equal(want[i].End) {
			t.Errorf("merged[%d] = name %q end %s, want name %q end %s",
				i, merged[i].Name, merged[i].End.Format(time.RFC3339Nano),
				want[i].Name, want[i].End.Format(time.RFC3339Nano))
		}
		if merged[i].Seq != i {
			t.Errorf("merged[%d].Seq = %d, want %d", i, merged[i].Seq, i)
		}
	}
}

// TestJudgeClonePreservesNilAndEmpty checks that cloning keeps nil and empty
// maps and slices distinct.
func TestJudgeClonePreservesNilAndEmpty(t *testing.T) {
	nilClone := (Record{}).Clone()
	if nilClone.Actions != nil || nilClone.Ledger != nil || nilClone.Issues != nil ||
		nilClone.Heads != nil || nilClone.Local != nil || nilClone.Files != nil {
		t.Errorf("clone of nil fields = %+v, want nil fields", nilClone)
	}

	emptyClone := (Record{
		Actions: []Action{},
		Ledger:  []byte{},
		Issues:  map[string][]Issue{},
		Heads:   map[string]map[string]string{},
		Local:   map[string][]string{},
		Files:   map[string]string{},
	}).Clone()
	if emptyClone.Actions == nil || emptyClone.Ledger == nil || emptyClone.Issues == nil ||
		emptyClone.Heads == nil || emptyClone.Local == nil || emptyClone.Files == nil {
		t.Errorf("clone of empty fields = %+v, want non-nil fields", emptyClone)
	}

	emptyIssue := Issue{
		Labels:     []string{},
		ReopenedAt: []time.Time{},
		Assignees:  []string{},
		Comments:   []IssueComment{},
	}
	nested := Record{
		Issues: map[string][]Issue{
			"nil":         nil,
			"empty":       {},
			"issue-nil":   {{}},
			"issue-empty": {emptyIssue},
		},
		Heads: map[string]map[string]string{
			"nil":   nil,
			"empty": {},
		},
		Local: map[string][]string{
			"nil":   nil,
			"empty": {},
		},
	}
	cloned := nested.Clone()
	if cloned.Issues["nil"] != nil {
		t.Errorf("nil project issues = %#v, want nil", cloned.Issues["nil"])
	}
	if cloned.Issues["empty"] == nil || len(cloned.Issues["empty"]) != 0 {
		t.Errorf("empty project issues = %#v, want non-nil empty", cloned.Issues["empty"])
	}
	nilIssue := cloned.Issues["issue-nil"][0]
	if nilIssue.Labels != nil || nilIssue.ReopenedAt != nil ||
		nilIssue.Assignees != nil || nilIssue.Comments != nil {
		t.Errorf("nil issue slices = %+v, want nil", nilIssue)
	}
	clonedEmptyIssue := cloned.Issues["issue-empty"][0]
	if clonedEmptyIssue.Labels == nil || clonedEmptyIssue.ReopenedAt == nil ||
		clonedEmptyIssue.Assignees == nil || clonedEmptyIssue.Comments == nil {
		t.Errorf("empty issue slices = %+v, want non-nil", clonedEmptyIssue)
	}
	if cloned.Heads["nil"] != nil || cloned.Heads["empty"] == nil || len(cloned.Heads["empty"]) != 0 {
		t.Errorf("project heads nil/empty = %#v / %#v", cloned.Heads["nil"], cloned.Heads["empty"])
	}
	if cloned.Local["nil"] != nil || cloned.Local["empty"] == nil || len(cloned.Local["empty"]) != 0 {
		t.Errorf("project local nil/empty = %#v / %#v", cloned.Local["nil"], cloned.Local["empty"])
	}
}
