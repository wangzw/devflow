package evals

import (
	"fmt"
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

	clone.Issues["extra"] = []Issue{{Title: "extra"}}
	delete(clone.Issues, "p")
	clone.Heads["extra"] = map[string]string{"main": "def"}
	delete(clone.Heads, "p")
	clone.Local["extra"] = []string{"task/y"}
	delete(clone.Local, "p")
	clone.Files["b.md"] = "two"
	delete(clone.Files, "a.md")

	if len(original.Issues) != 1 || original.Issues["p"] == nil {
		t.Errorf("original Issues keys changed: %+v", original.Issues)
	}
	if _, ok := original.Issues["extra"]; ok {
		t.Errorf("original Issues gained extra key: %+v", original.Issues)
	}
	if len(original.Heads) != 1 || original.Heads["p"]["main"] != "abc" {
		t.Errorf("original Heads keys changed: %+v", original.Heads)
	}
	if _, ok := original.Heads["extra"]; ok {
		t.Errorf("original Heads gained extra key: %+v", original.Heads)
	}
	if len(original.Local) != 1 || original.Local["p"][0] != "task/x" {
		t.Errorf("original Local keys changed: %+v", original.Local)
	}
	if _, ok := original.Local["extra"]; ok {
		t.Errorf("original Local gained extra key: %+v", original.Local)
	}
	if len(original.Files) != 1 || original.Files["a.md"] != "one" {
		t.Errorf("original Files keys changed: %+v", original.Files)
	}
	if _, ok := original.Files["b.md"]; ok {
		t.Errorf("original Files gained extra key: %+v", original.Files)
	}
	if _, ok := clone.Issues["p"]; ok || len(clone.Issues["extra"]) != 1 {
		t.Errorf("clone Issues mutations not applied: %+v", clone.Issues)
	}
	if _, ok := clone.Heads["p"]; ok || clone.Heads["extra"]["main"] != "def" {
		t.Errorf("clone Heads mutations not applied: %+v", clone.Heads)
	}
	if _, ok := clone.Local["p"]; ok || len(clone.Local["extra"]) != 1 {
		t.Errorf("clone Local mutations not applied: %+v", clone.Local)
	}
	if _, ok := clone.Files["a.md"]; ok || clone.Files["b.md"] != "two" {
		t.Errorf("clone Files mutations not applied: %+v", clone.Files)
	}
}

// TestJudgeMergeStableOrder checks that more than twelve actions with the same
// Start keep their input order.
func TestJudgeMergeStableOrder(t *testing.T) {
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	actions := make([]Action, 0, 15)
	for i := 0; i < 14; i++ {
		actions = append(actions, Action{
			Start: base.Add(time.Second),
			End:   base.Add(time.Duration(i+2) * time.Second),
			Name:  fmt.Sprintf("same-%02d", i),
		})
	}
	actions = append(actions, Action{Start: base, End: base.Add(time.Second), Name: "earlier"})

	merged := MergeActions(actions)
	if len(merged) != len(actions) {
		t.Fatalf("merged length = %d, want %d", len(merged), len(actions))
	}
	wantNames := make([]string, len(actions))
	wantNames[0] = "earlier"
	for i := 0; i < 14; i++ {
		wantNames[i+1] = fmt.Sprintf("same-%02d", i)
	}
	for i, want := range wantNames {
		if merged[i].Name != want {
			t.Errorf("merged[%d].Name = %q, want %q", i, merged[i].Name, want)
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

	actionClone := (Record{Actions: []Action{
		{},
		{Args: []byte{}, Result: []byte{}},
	}}).Clone()
	if actionClone.Actions[0].Args != nil || actionClone.Actions[0].Result != nil {
		t.Errorf("clone of nil action args/result = %+v, want nil", actionClone.Actions[0])
	}
	emptyAction := actionClone.Actions[1]
	if emptyAction.Args == nil || emptyAction.Result == nil || len(emptyAction.Args) != 0 || len(emptyAction.Result) != 0 {
		t.Errorf("clone of empty action args/result = %+v, want non-nil empty", emptyAction)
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
