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
			"p": {{Labels: []string{"x"}, Assignees: []string{"u"}, Comments: []IssueComment{{Body: "c"}}}},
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
	if original.Heads["p"]["main"] != "abc" || original.Local["p"][0] != "task/x" || original.Files["a.md"] != "one" {
		t.Errorf("original maps mutated: %+v %+v %+v", original.Heads, original.Local, original.Files)
	}
}
