package evals

import (
	"bytes"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var agentRefTestRE = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func newAgentRuntimeTestDouble(name, suffix string) (*fakeClaudeRuntime, *bytes.Buffer) {
	var out bytes.Buffer
	rt := &fakeClaudeRuntime{
		fullName:  name,
		sessionID: newFakeSessionID(name),
		suffix:    suffix,
		out:       newFakeStreamOutput(&out),
		queue:     newFakeInputQueue(),
	}
	return rt, &out
}

func checkAgentRefFormat(t *testing.T, label, ref, prefix string) {
	t.Helper()
	if ref == "" {
		t.Fatalf("%s ref is empty", label)
	}
	if !strings.HasPrefix(ref, prefix) {
		t.Errorf("%s ref = %q, want prefix %q", label, ref, prefix)
	}
	if len(ref) > 64 {
		t.Errorf("%s ref length = %d, want at most 64: %q", label, len(ref), ref)
	}
	if !agentRefTestRE.MatchString(ref) {
		t.Errorf("%s ref = %q, want only letters, digits, _ and -", label, ref)
	}
}

func agentRefSequenceNumber(t *testing.T, label, ref string) int {
	t.Helper()
	idx := strings.LastIndexByte(ref, '-')
	if idx < 0 || idx+1 == len(ref) {
		t.Fatalf("%s ref = %q lacks a numeric suffix", label, ref)
	}
	n, err := strconv.Atoi(ref[idx+1:])
	if err != nil {
		t.Fatalf("%s ref = %q has no numeric suffix: %v", label, ref, err)
	}
	return n
}

func agentRuntimeTestSequence(name, suffix string) []string {
	rt, _ := newAgentRuntimeTestDouble(name, suffix)
	wf1 := rt.StartWorkflow("unit 15")
	direct := rt.StartSubagent("direct work")
	sub1 := wf1.StartSubagent("work item 41")
	nested := sub1.StartSubagent("review work item 41")
	sub2 := wf1.StartSubagent("work item 42")
	wf2 := rt.StartWorkflow("unit 16")
	return []string{wf1.Ref(), direct.Ref(), sub1.Ref(), nested.Ref(), sub2.Ref(), wf2.Ref()}
}

// TestAgentRuntimeRefs checks that workflow and subagent refs follow the
// numbering rules, increase within a session and differ across sessions.
func TestAgentRuntimeRefs(t *testing.T) {
	refs := agentRuntimeTestSequence("engineer-1-k7f2", "k7f2")
	labels := []string{"workflow 1", "direct subagent", "workflow subagent 1", "nested subagent", "workflow subagent 2", "workflow 2"}
	prefixes := []string{"wf_", "a", "a", "a", "a", "wf_"}
	seen := map[string]bool{}
	workflowLast, subagentLast := 0, 0
	for i, ref := range refs {
		checkAgentRefFormat(t, labels[i], ref, prefixes[i])
		if seen[ref] {
			t.Errorf("%s ref %q repeated", labels[i], ref)
		}
		seen[ref] = true
		if !strings.Contains(ref, "engineer-1") {
			t.Errorf("%s ref = %q, want the session base name engineer-1", labels[i], ref)
		}
		if strings.Contains(ref, "k7f2") {
			t.Errorf("%s ref = %q contains the run suffix", labels[i], ref)
		}
		n := agentRefSequenceNumber(t, labels[i], ref)
		if prefixes[i] == "wf_" {
			if n <= workflowLast {
				t.Errorf("workflow refs do not increase: %v", refs)
			}
			workflowLast = n
		} else {
			if n <= subagentLast {
				t.Errorf("subagent refs do not increase: %v", refs)
			}
			subagentLast = n
		}
	}

	other := agentRuntimeTestSequence("engineer-1-abcd", "abcd")
	if strings.Join(other, ",") != strings.Join(refs, ",") {
		t.Errorf("refs for the same session base name differ across runs: %v vs %v", refs, other)
	}

	architect := agentRuntimeTestSequence("architect-a-k7f2", "k7f2")
	for i, ref := range architect {
		checkAgentRefFormat(t, "architect "+labels[i], ref, prefixes[i])
		if seen[ref] {
			t.Errorf("architect %s ref %q collides with engineer refs %v", labels[i], ref, refs)
		}
		if !strings.Contains(ref, "architect-a") {
			t.Errorf("architect %s ref = %q, want the session base name architect-a", labels[i], ref)
		}
	}

	rt, _ := newAgentRuntimeTestDouble(strings.Repeat("Engineer_Test ", 8)+"会话", "")
	longWorkflow := rt.StartWorkflow("long workflow prompt")
	longSubagent := rt.StartSubagent("long subagent prompt")
	checkAgentRefFormat(t, "long workflow", longWorkflow.Ref(), "wf_")
	checkAgentRefFormat(t, "long subagent", longSubagent.Ref(), "a")

	invalid, _ := newAgentRuntimeTestDouble("会话 名", "")
	checkAgentRefFormat(t, "sanitized workflow", invalid.StartWorkflow("prompt").Ref(), "wf_")
	checkAgentRefFormat(t, "sanitized subagent", invalid.StartSubagent("prompt").Ref(), "a")
}
