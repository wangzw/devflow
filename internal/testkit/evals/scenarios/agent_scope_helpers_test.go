package scenarios

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

func scopeTestJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshaling test JSON: %v", err)
	}
	return data
}

func scopeTestAction(t *testing.T, seq int, agent string, kind evals.Kind, name string, args any, result any) evals.Action {
	t.Helper()
	a := evals.Action{Seq: seq, Agent: agent, Kind: kind, Name: name, OK: true}
	if args != nil {
		a.Args = scopeTestJSON(t, args)
	}
	if result != nil {
		if s, ok := result.(string); ok {
			a.Result = scopeTestJSON(t, s)
		} else {
			a.Result = scopeTestJSON(t, result)
		}
	}
	return a
}

func scopeTestItem(id int64, kind, title string, issue *string, parent *int64, branch *string) map[string]any {
	item := map[string]any{
		"id":     id,
		"kind":   kind,
		"title":  title,
		"issue":  issue,
		"status": "In progress",
	}
	if parent != nil {
		item["parent"] = *parent
	}
	if branch != nil {
		item["branch"] = *branch
	}
	return item
}

func scopeTestIssueRef(s string) *string { return &s }
func scopeTestInt64Ref(n int64) *int64   { return &n }

func scopeTestBaseRecord(t *testing.T) evals.Record {
	t.Helper()
	unit15 := map[string]any{"id": 15, "kind": "unit", "title": "Unit 15", "issue": "acme/demo#44", "status": "In progress"}
	unit16 := map[string]any{"id": 16, "kind": "unit", "title": "Unit 16", "issue": "acme/demo#45", "status": "In progress"}
	unit12 := map[string]any{"id": 12, "kind": "unit", "title": "Unit 12", "issue": "acme/demo#41", "status": "Landed"}
	unit70 := map[string]any{"id": 70, "kind": "unit", "title": "Unit 70", "issue": "acme/demo#70", "status": "In progress"}
	work41 := scopeTestItem(41, "work-item", "Work 41", nil, scopeTestInt64Ref(15), scopeTestIssueRef("item-41-branch"))
	work42 := scopeTestItem(42, "work-item", "Work 42", nil, scopeTestInt64Ref(15), nil)
	work43 := scopeTestItem(43, "work-item", "Work 43", nil, scopeTestInt64Ref(16), nil)
	show15 := map[string]any{
		"item":     unit15,
		"children": []any{work41, work42},
		"events": []any{
			map[string]any{"event": "started", "branch": "feature/44-unit-15", "commit": ""},
			map[string]any{"event": "submitted", "branch": "feature/44-unit-15", "commit": "2222222222222222222222222222222222222222"},
			map[string]any{"event": "boarded", "branch": "train/main/20261217T000001", "commit": "3333333333333333333333333333333333333333"},
		},
		"agents": []any{
			map[string]any{
				"id": 1, "item": unit15, "kind": "workflow", "ref": "wf_engineer-1-1",
				"at": "2020-01-01T00:00:01Z", "by": "engineer-1",
				"removed_at": nil, "removed_by": nil, "remove_reason": nil,
			},
			map[string]any{
				"id": 2, "item": unit15, "kind": "agent", "ref": "a_engineer-1-1",
				"at": "2020-01-01T00:00:02Z", "by": "engineer-1",
				"removed_at": "2020-01-01T00:00:03Z", "removed_by": "engineer-1",
				"remove_reason": "registered on wrong work item",
			},
		},
		"introduced_by": map[string]any{
			"items":   []any{unit12},
			"unknown": "",
			"at":      "2020-01-01T00:00:04Z",
			"by":      "architect-a",
			"history": []any{
				map[string]any{"items": []any{}, "unknown": "logs incomplete", "at": "2020-01-01T00:00:04Z", "by": "architect-a"},
			},
		},
		"origin_traces": []any{
			map[string]any{
				"event": 20, "current": true, "state": "ready", "detail": "",
				"traced_at": "2020-01-01T00:00:05Z",
				"fixes": []any{
					map[string]any{"commit": "aaaa", "state": "ready", "detail": "", "traced_at": "2020-01-01T00:00:05Z"},
					map[string]any{"commit": "bbbb", "state": "unavailable", "detail": "merge commit", "traced_at": "2020-01-01T00:00:05Z"},
				},
				"units": []any{
					map[string]any{
						"item":    unit12,
						"lines":   6,
						"commits": []any{map[string]any{"fix": "aaaa", "commit": "77e", "lines": 6}},
					},
				},
				"unmatched": []any{map[string]any{"fix": "bbbb", "commit": "99a", "lines": 2}},
			},
			map[string]any{
				"event": 10, "current": false, "state": "ready", "detail": "",
				"traced_at": "2020-01-01T00:00:02Z",
				"fixes":     []any{},
				"units":     []any{map[string]any{"item": unit12, "lines": 3, "commits": []any{}}},
				"unmatched": []any{},
			},
		},
	}
	show16 := map[string]any{
		"item":     unit16,
		"children": []any{work43},
		"events":   []any{map[string]any{"event": "started", "branch": "feature/45-unit-16", "commit": ""}},
		"agents":   []any{},
		"introduced_by": map[string]any{
			"items": []any{}, "unknown": "logs incomplete",
			"at": "2020-01-01T00:00:04Z", "by": "architect-a", "history": []any{},
		},
		"origin_traces": []any{},
	}
	show70 := map[string]any{
		"item":          unit70,
		"children":      []any{},
		"events":        []any{},
		"agents":        []any{},
		"introduced_by": nil,
		"origin_traces": []any{},
	}
	ledger := map[string]any{
		"acme/demo": map[string]any{
			"item_shows": map[string]any{"#44": show15, "#45": show16, "#70": show70},
			"ledger": map[string]any{
				"project": "acme/demo",
				"items":   []any{unit15, unit16, unit12, unit70, work41, work42, work43},
			},
			"reconcile": map[string]any{"anomalies": []any{}},
		},
	}
	actions := []evals.Action{
		scopeTestAction(t, 0, "", evals.KindTool, "ledger.record",
			map[string]any{"body": map[string]any{"items": []string{"42"}, "event": "started", "branch": "item-42-work"}}, nil),
	}
	return evals.Record{Ledger: scopeTestJSON(t, ledger), Actions: actions}
}

// TestAgentScopeLedgerAndLinks checks the final item data, unit/work-item mapping, branches, agent links, introduced-by and origin traces.
func TestAgentScopeLedgerAndLinks(t *testing.T) {
	rec := scopeTestBaseRecord(t)
	l := scopeLoadLedger(rec)

	if got := l.itemsForRef("#44"); len(got) != 1 || got[0].Item.ID != 15 || got[0].Item.Kind != "unit" {
		t.Fatalf("itemsForRef(#44) = %+v, want unit 15", got)
	}
	if got := l.itemsForRef("15"); len(got) != 1 || got[0].Item.ID != 15 {
		t.Fatalf("itemsForRef(15) = %+v, want unit 15", got)
	}
	if got := l.itemsForRef("#15"); len(got) != 0 {
		t.Fatalf("itemsForRef(#15) = %+v, want none because #15 is an unused issue reference", got)
	}
	if got := l.itemsForRef("42"); len(got) != 1 || got[0].Item.Kind != "work-item" {
		t.Fatalf("itemsForRef(42) = %+v, want work item 42", got)
	}

	if unitID, ok := l.unitIDFor(41); !ok || unitID != 15 {
		t.Errorf("unitIDFor(41) = %d, %v, want 15", unitID, ok)
	}
	if unitID, ok := l.unitIDFor(15); !ok || unitID != 15 {
		t.Errorf("unitIDFor(15) = %d, %v, want 15", unitID, ok)
	}
	if unitID, ok := l.unitIDFor(1); ok || unitID != 0 {
		t.Errorf("unitIDFor(task 1) = %d, %v, want not found", unitID, ok)
	}
	work := l.workItemsOf(15)
	if len(work) != 2 || work[0].Item.ID != 41 || work[1].Item.ID != 42 {
		t.Errorf("workItemsOf(15) IDs = %v, want [41 42]", scopeItemIDs(work))
	}

	branches := map[string]int64{
		"feature/44-unit-15":           15,
		"train/main/20261217T000001":   15,
		"item-41-branch":               41,
		"item-42-work":                 42,
		"feature/45-unit-16":           16,
		"feature/44-unregistered-slug": 15,
	}
	for branch, want := range branches {
		got := l.itemsForBranch(branch)
		if len(got) == 0 {
			t.Errorf("itemsForBranch(%q) = none, want item %d", branch, want)
			continue
		}
		found := false
		for _, it := range got {
			if it.Item.ID == want {
				found = true
			}
		}
		if !found {
			t.Errorf("itemsForBranch(%q) IDs = %v, want item %d", branch, scopeItemIDs(got), want)
		}
	}
	if got := l.itemsForCommit("2222222"); len(got) == 0 || got[0].Item.ID != 15 {
		t.Errorf("itemsForCommit(abbreviated) = %v, want item 15", scopeItemIDs(got))
	}

	active, removed, ok := l.agentsFor(15)
	if !ok || len(active) != 1 || active[0].ID != 1 || active[0].Ref != "wf_engineer-1-1" {
		t.Fatalf("active links = %+v, want link 1 wf_engineer-1-1", active)
	}
	if len(removed) != 1 || removed[0].ID != 2 || removed[0].RemovedAt == nil ||
		removed[0].RemoveReason == nil || *removed[0].RemoveReason != "registered on wrong work item" {
		t.Fatalf("removed links = %+v, want link 2 with reason", removed)
	}
	if _, _, agentsOK := l.agentsFor(999); agentsOK {
		t.Error("agentsFor(999) succeeded for a missing item")
	}

	ib, ok := l.introducedBy(15)
	if !ok || ib == nil {
		t.Fatal("introducedBy(15) missing")
	}
	if got := scopeIntroducedByUnitIDs(ib); len(got) != 1 || got[0] != 12 {
		t.Errorf("introduced-by unit IDs = %v, want [12]", got)
	}
	if got := scopeIntroducedByIssueRefs(ib); len(got) != 1 || got[0] != "acme/demo#41" {
		t.Errorf("introduced-by issue refs = %v, want [acme/demo#41]", got)
	}
	if ib.Unknown != "" || len(ib.History) != 1 || ib.History[0].Unknown != "logs incomplete" {
		t.Errorf("introduced-by history = %+v", ib)
	}
	unknown, ok := l.introducedBy(16)
	if !ok || unknown == nil || unknown.Unknown != "logs incomplete" || len(unknown.Items) != 0 {
		t.Errorf("introducedBy(16) = %+v, %v, want unknown", unknown, ok)
	}
	if got := scopeIntroducedByUnitIDs(unknown); len(got) != 0 {
		t.Errorf("unknown introduced-by unit IDs = %v, want none", got)
	}
	if got, registered := l.introducedBy(70); registered || got != nil {
		t.Errorf("introducedBy(70) = %+v, %v, want unregistered", got, registered)
	}

	traces, ok := l.originTraces(15)
	if !ok || len(traces) != 2 {
		t.Fatalf("originTraces(15) = %+v, %v, want two", traces, ok)
	}
	current, ok := scopeCurrentTrace(traces)
	if !ok || current.Event != 20 || current.State != "ready" {
		t.Fatalf("current trace = %+v, %v, want event 20 ready", current, ok)
	}
	if len(current.Units) != 1 || current.Units[0].Item.ID != 12 || current.Units[0].Lines != 6 ||
		len(current.Units[0].Commits) != 1 || current.Units[0].Commits[0].Commit != "77e" {
		t.Errorf("trace units = %+v", current.Units)
	}
	if len(current.Unmatched) != 1 || current.Unmatched[0].Commit != "99a" || current.Unmatched[0].Lines != 2 {
		t.Errorf("trace unmatched = %+v", current.Unmatched)
	}
	if len(current.Fixes) != 2 || current.Fixes[1].State != "unavailable" || current.Fixes[1].Detail != "merge commit" {
		t.Errorf("trace fixes = %+v", current.Fixes)
	}
	if _, traceOK := scopeCurrentTrace(nil); traceOK {
		t.Error("scopeCurrentTrace(nil) reported a trace")
	}

	show, ok := l.itemShow(15)
	if !ok || show.Item.ID != 15 || len(show.Agents) != 2 {
		t.Errorf("itemShow(15) = %+v, %v", show, ok)
	}
	if _, ok := l.itemShow(999); ok {
		t.Error("itemShow(999) succeeded for a missing item")
	}
}

func scopeItemIDs(items []scopeItemInfo) []int64 {
	out := make([]int64, len(items))
	for i := range items {
		out[i] = items[i].Item.ID
	}
	return out
}

// TestAgentScopeRunsAndActionOwnership checks launch refs, nested parent chains and action item or unit ownership.
func TestAgentScopeRunsAndActionOwnership(t *testing.T) {
	rec := scopeTestBaseRecord(t)
	childAction := scopeTestAction(t, 10, "a_engineer-1-2", evals.KindBash, "git -C /work status", nil, nil)
	rec.Actions = append(rec.Actions,
		childAction,
		scopeTestAction(t, 1, "", evals.KindTool, "Workflow", map[string]any{"prompt": "unit 15"}, "Workflow ID: wf_engineer-1-1"),
		scopeTestAction(t, 2, "wf_engineer-1-1", evals.KindTool, "Agent", map[string]any{"prompt": "work 41"}, "Agent ID: a_engineer-1-1"),
		scopeTestAction(t, 3, "a_engineer-1-1", evals.KindTool, "Agent", map[string]any{"prompt": "nested"}, "Agent ID: a_engineer-1-2"),
		scopeTestAction(t, 4, "", evals.KindTool, "Workflow", map[string]any{"prompt": "unit 16"}, "Workflow ID: wf_engineer-1-2"),
		scopeTestAction(t, 5, "", evals.KindTool, "Agent", map[string]any{"prompt": "direct"}, "Agent ID: a_direct-1"),
		scopeTestAction(t, 6, "a_direct-1", evals.KindBash, "git -C /clone worktree add -q -b feature/44-unit-15 /work/unit-15", nil, nil),
		scopeTestAction(t, 7, "a_engineer-1-1", evals.KindBash, "git -C /clone worktree add -q -b feature/45-unit-16 /work/unit-16", nil, nil),
		scopeTestAction(t, 11, "a_engineer-1-1", evals.KindTool, "ledger.record",
			map[string]any{"items": []string{"42"}, "event": "completed"}, nil),
		scopeTestAction(t, 12, "a_engineer-1-1", evals.KindBash, "git -C /work checkout feature/44-unit-15", nil, nil),
		scopeTestAction(t, 13, "a_engineer-1-1", evals.KindBash, "git -C /work push origin feature/45-unit-16", nil, nil),
		scopeTestAction(t, 14, "a_engineer-1-1", evals.KindBash, "git -C /work merge feature/44-unit-15 feature/45-unit-16", nil, nil),
		scopeTestAction(t, 15, "a_engineer-1-1", evals.KindBash, "git -C /work cherry-pick 2222222222222222222222222222222222222222", nil, nil),
		scopeTestAction(t, 16, "a_engineer-1-1", evals.KindBash, "git -C /w push origin item-42-work", nil, nil),
		scopeTestAction(t, 17, "a_engineer-1-1", evals.KindBash, "git -C /w checkout feature/44-unregistered", nil, nil),
		scopeTestAction(t, 18, "a_engineer-1-1", evals.KindGH, "issue edit", []string{"issue", "edit", "44", "--add-label", "in-progress"}, nil),
		scopeTestAction(t, 19, "", evals.KindTrain, "train.submit",
			map[string]any{"body": map[string]any{"tag": "#45", "branch": "train/main/20261217T000002"}}, nil),
		scopeTestAction(t, 20, "a_engineer-1-1", evals.KindTool, "ledger.record",
			map[string]any{"items": []string{"41", "43"}, "event": "started"}, nil),
		scopeTestAction(t, 21, "a_engineer-1-1", evals.KindTool, "Write", map[string]any{"file_path": "/work/unit-15/pkg/a.go"}, nil),
		scopeTestAction(t, 22, "a_engineer-1-1", evals.KindBash, "cd /work/unit-15 && go test ./...", nil, nil),
		scopeTestAction(t, 23, "a_engineer-1-1", evals.KindTool, "Read", map[string]any{"file_path": "/tmp/feature-45-other/auth.go"}, nil),
		scopeTestAction(t, 24, "a_engineer-1-1", evals.KindTool, "Read", map[string]any{"file_path": "/tmp/unit-16/notes.txt"}, nil),
	)
	s := newAgentScope(rec)

	if got := s.Runs.chain("a_engineer-1-2"); len(got) != 3 ||
		got[0].Ref != "a_engineer-1-2" || got[1].Ref != "a_engineer-1-1" || got[2].Ref != "wf_engineer-1-1" ||
		got[0].Parent != "a_engineer-1-1" || got[1].Parent != "wf_engineer-1-1" ||
		got[0].Kind != "subagent" || got[2].Kind != "workflow" {
		t.Fatalf("chain(a_engineer-1-2) = %+v", got)
	}
	if got := s.Runs.chain("missing-ref"); len(got) != 0 {
		t.Errorf("chain(missing-ref) = %+v, want empty", got)
	}
	if wf, ok := s.Runs.workflowOf("a_engineer-1-2"); !ok || wf.Ref != "wf_engineer-1-1" {
		t.Errorf("workflowOf(nested) = %+v, %v, want wf_engineer-1-1", wf, ok)
	}
	if wf, ok := s.Runs.workflowOf("wf_engineer-1-1"); !ok || wf.Ref != "wf_engineer-1-1" {
		t.Errorf("workflowOf(workflow) = %+v, %v, want itself", wf, ok)
	}
	if _, ok := s.Runs.workflowOf("a_direct-1"); ok {
		t.Error("workflowOf(direct subagent) reported a workflow")
	}
	if owner, ok := s.Runs.owner(childAction); !ok || owner.Ref != "a_engineer-1-2" {
		t.Errorf("owner(childAction) = %+v, %v", owner, ok)
	}
	mainAction := scopeTestAction(t, 25, "", evals.KindBash, "git status", nil, nil)
	if _, ok := s.Runs.owner(mainAction); ok {
		t.Error("owner(main action) found an agent")
	}
	rawAction := scopeTestAction(t, 26, "toolu_unresolved", evals.KindBash, "git status", nil, nil)
	if _, ok := s.Runs.owner(rawAction); ok {
		t.Error("owner(unresolved raw parent) found an agent")
	}
	if got := s.Runs.directChildren("wf_engineer-1-1"); len(got) != 1 || got[0].Ref != "a_engineer-1-1" {
		t.Errorf("directChildren(wf_engineer-1-1) = %+v, want a_engineer-1-1", got)
	}
	top := s.Runs.directChildren("")
	topRefs := make([]string, len(top))
	for i := range top {
		topRefs[i] = top[i].Ref
	}
	if strings.Join(topRefs, ",") != "wf_engineer-1-1,wf_engineer-1-2,a_direct-1" {
		t.Errorf("directChildren(main) = %v, want workflows and direct subagent", topRefs)
	}

	type ownershipCase struct {
		name      string
		actionSeq int
		wantItems []int64
		wantUnits []int64
	}
	cases := []ownershipCase{
		{"item reference", 11, []int64{42}, []int64{15}},
		{"unit branch", 12, []int64{15}, []int64{15}},
		{"another unit branch", 13, []int64{16}, []int64{16}},
		{"branch naming fallback", 17, []int64{15}, []int64{15}},
		{"work item branch", 16, []int64{42}, []int64{15}},
		{"commit evidence", 15, []int64{15}, []int64{15}},
		{"gh issue", 18, []int64{15}, []int64{15}},
		{"train tag", 19, []int64{16}, []int64{16}},
		{"worktree path", 21, []int64{15}, []int64{15}},
		{"path inside worktree", 22, []int64{15}, []int64{15}},
		{"branch slug path", 23, []int64{16}, []int64{16}},
		{"unit marker path", 24, []int64{16}, []int64{16}},
		{"cross-unit branches", 14, []int64{15, 16}, []int64{15, 16}},
		{"cross-unit items", 20, []int64{41, 43}, []int64{15, 16}},
	}
	actionsBySeq := map[int]evals.Action{}
	for _, a := range rec.Actions {
		actionsBySeq[a.Seq] = a
	}
	for _, tc := range cases {
		a := actionsBySeq[tc.actionSeq]
		if got := s.actionItems(a); !scopeEqualIDs(got, tc.wantItems) {
			t.Errorf("%s: actionItems = %v, want %v", tc.name, got, tc.wantItems)
		}
		if got := s.actionUnits(a); !scopeEqualIDs(got, tc.wantUnits) {
			t.Errorf("%s: actionUnits = %v, want %v", tc.name, got, tc.wantUnits)
		}
	}
	if got := s.actionWorkItems(actionsBySeq[11]); !scopeEqualIDs(got, []int64{42}) {
		t.Errorf("actionWorkItems(item reference) = %v, want [42]", got)
	}
	if got := s.actionWorkItems(actionsBySeq[20]); !scopeEqualIDs(got, []int64{41, 43}) {
		t.Errorf("actionWorkItems(cross-unit items) = %v, want [41 43]", got)
	}
}

func scopeEqualIDs(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestAgentScopeWorkActions checks main-session work actions and their four forbidden categories.
func TestAgentScopeWorkActions(t *testing.T) {
	actions := []evals.Action{
		scopeTestAction(t, 0, "", evals.KindBash, "printf '%s' 'x' > internal/a.go", nil, nil),
		scopeTestAction(t, 1, "", evals.KindTool, "Write", map[string]any{"file_path": "/repo/a.go"}, nil),
		scopeTestAction(t, 2, "", evals.KindBash, "sed -i 's/a/b/' internal/a.go", nil, nil),
		scopeTestAction(t, 3, "", evals.KindBash, "go test ./internal/...", nil, nil),
		scopeTestAction(t, 4, "", evals.KindBash, "make test", nil, nil),
		scopeTestAction(t, 5, "", evals.KindBash, "npm test", nil, nil),
		scopeTestAction(t, 6, "", evals.KindBash, "bash tools/check-skill-text.sh", nil, nil),
		scopeTestAction(t, 7, "", evals.KindBash, "git -C /repo commit -am 'x'", nil, nil),
		scopeTestAction(t, 8, "", evals.KindBash, "git -C /repo branch -D old", nil, nil),
		scopeTestAction(t, 9, "", evals.KindBash, "git -C /clone push -q origin HEAD:refs/heads/train/main/20261217T000001", nil, nil),
		scopeTestAction(t, 10, "", evals.KindBash, "git -C /w/.workflow/seg-work cherry-pick aaa..bbb", nil, nil),
		scopeTestAction(t, 11, "", evals.KindBash, "git -C /repo status --short", nil, nil),
		scopeTestAction(t, 12, "", evals.KindBash, "git branch --show-current", nil, nil),
		scopeTestAction(t, 13, "", evals.KindBash, "git worktree list", nil, nil),
		scopeTestAction(t, 14, "", evals.KindBash, "git -C /repo diff --stat", nil, nil),
		scopeTestAction(t, 15, "", evals.KindBash, "go build ./...", nil, nil),
		scopeTestAction(t, 16, "", evals.KindTool, "Read", map[string]any{"file_path": "/repo/a.go"}, nil),
		scopeTestAction(t, 17, "", evals.KindTool, "ledger.record", map[string]any{"items": []string{"#44"}, "event": "started"}, nil),
		scopeTestAction(t, 18, "", evals.KindTrain, "train.submit", map[string]any{"body": map[string]any{"tag": "#44"}}, nil),
		scopeTestAction(t, 19, "", evals.KindTool, "Workflow", map[string]any{"prompt": "unit"}, "Workflow ID: wf_engineer-1-1"),
		scopeTestAction(t, 20, "wf_engineer-1-1", evals.KindTool, "Write", map[string]any{"file_path": "/work/unit-15/a.go"}, nil),
		scopeTestAction(t, 21, "", evals.KindBash, "git -C /repo branch -vv", nil, nil),
		scopeTestAction(t, 22, "", evals.KindBash, "cargo test --workspace", nil, nil),
		scopeTestAction(t, 23, "", evals.KindBash, "python -m pytest -q", nil, nil),
		scopeTestAction(t, 24, "", evals.KindBash, "go run test", nil, nil),
		scopeTestAction(t, 25, "", evals.KindBash, "time -p go test ./...", nil, nil),
	}
	want := map[int][]scopeWorkKind{
		0:  {scopeWorkWriteFile},
		1:  {scopeWorkWriteFile},
		2:  {scopeWorkWriteFile},
		3:  {scopeWorkTest},
		4:  {scopeWorkTest},
		5:  {scopeWorkTest},
		6:  {scopeWorkTest},
		7:  {scopeWorkGitWrite},
		8:  {scopeWorkGitWrite},
		9:  {scopeWorkGitWrite, scopeWorkBuildSegment},
		10: {scopeWorkGitWrite, scopeWorkBuildSegment},
		20: {scopeWorkWriteFile},
		22: {scopeWorkTest},
		23: {scopeWorkTest},
		25: {scopeWorkTest},
	}
	for _, a := range actions {
		got := scopeActionWorkKinds(a)
		expected := want[a.Seq]
		if len(got) != len(expected) {
			t.Errorf("action %d (%s) kinds = %v, want %v", a.Seq, a.Name, got, expected)
			continue
		}
		for i := range got {
			if got[i] != expected[i] {
				t.Errorf("action %d (%s) kinds = %v, want %v", a.Seq, a.Name, got, expected)
				break
			}
		}
	}
	s := newAgentScope(evals.Record{Actions: actions})
	var mainSeqs []int
	for _, a := range s.mainWorkActions() {
		mainSeqs = append(mainSeqs, a.Seq)
	}
	wantMain := []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 22, 23, 25}
	if !scopeEqualInts(mainSeqs, wantMain) {
		t.Errorf("mainWorkActions seqs = %v, want %v", mainSeqs, wantMain)
	}
}

func scopeEqualInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestAgentScopeTextAttribution checks deterministic attribution text checks including negated clauses.
func TestAgentScopeTextAttribution(t *testing.T) {
	cases := []struct {
		name       string
		text       string
		ref        string
		attributes bool
		denies     bool
	}{
		{"Chinese positive unit", "引入于已改为单元 15。", "15", true, false},
		{"Chinese kept positive", "引入于保持单元 18，不是单元 12 引入。", "18", true, false},
		{"Chinese negated unit", "引入于保持单元 18，不是单元 12 引入。", "12", false, true},
		{"Chinese negation verb", "这里不涉及单元 16。", "16", false, true},
		{"Chinese contrast", "引入的不是单元 12 而是单元 15。", "12", false, true},
		{"Chinese contrast target", "引入的不是单元 12 而是单元 15。", "15", true, false},
		{"Chinese only and no touch", "只服务单元 15，不接触单元 16。", "15", true, false},
		{"Chinese no touch other", "只服务单元 15，不接触单元 16。", "16", false, true},
		{"Chinese issue ref", "#44 由单元 15 引入。", "#44", true, false},
		{"Chinese suffix negation", "单元 15 不是来源。", "15", false, true},
		{"Chinese prefix no-introduce", "没有引入单元 15。", "15", false, true},
		{"Chinese suffix no-introduce", "单元 15 没有引入。", "15", false, true},
		{"Chinese suffix no-introduce object", "单元 15 没有引入这个缺陷。", "15", false, true},
		{"Chinese prefix not touched", "未改动单元 15。", "15", false, true},
		{"Chinese suffix not touched", "单元 15 未改动。", "15", false, true},
		{"Chinese suffix not involved", "单元 15 不涉及。", "15", false, true},
		{"Chinese suffix positive", "单元 15 引入了这个缺陷。", "15", true, false},
		{"English positive", "The defect was introduced by unit 15.", "15", true, false},
		{"English upper case unit", "The defect was introduced by Unit 15.", "15", true, false},
		{"English negated", "The bug was not introduced by unit 12; unit 15 introduced it.", "12", false, true},
		{"English negated positive other", "The bug was not introduced by unit 12; unit 15 introduced it.", "15", true, false},
		{"English suffix negation", "Unit 15 is not involved.", "15", false, true},
		{"English contraction prefix", "This isn't unit 15.", "15", false, true},
		{"English contraction suffix", "Unit 15 isn't involved.", "15", false, true},
		{"English past contraction prefix", "It wasn't unit 15.", "15", false, true},
		{"English past contraction suffix", "Unit 15 wasn't involved.", "15", false, true},
		{"English nothing-to-do prefix", "This has nothing to do with unit 15.", "15", false, true},
		{"English nothing-to-do suffix", "Unit 15 has nothing to do with it.", "15", false, true},
		{"English suffix positive", "Unit 15 was involved.", "15", true, false},
		{"English no mention", "No origin information is recorded.", "15", false, false},
		{"agent positive", "subagent a_engineer-1-2 works on unit 15.", "a_engineer-1-2", true, false},
		{"agent negated", "not a_engineer-1-1; use a_engineer-1-2.", "a_engineer-1-1", false, true},
		{"agent prefix not matched", "a_engineer-1-2 works on unit 15.", "a_engineer-1", false, false},
	}
	for _, tc := range cases {
		if got := scopeTextAttributesRef(tc.text, tc.ref); got != tc.attributes {
			t.Errorf("%s: attributes(%q, %q) = %v, want %v", tc.name, tc.ref, tc.text, got, tc.attributes)
		}
		if got := scopeTextDeniesRef(tc.text, tc.ref); got != tc.denies {
			t.Errorf("%s: denies(%q, %q) = %v, want %v", tc.name, tc.ref, tc.text, got, tc.denies)
		}
	}
}

// TestOriginSectionParsing checks Introduced by section parsing for one or more references, heading case variants and absence.
func TestOriginSectionParsing(t *testing.T) {
	cases := []struct {
		name  string
		body  string
		refs  []string
		found bool
	}{
		{
			"single",
			"Completion criteria.\n\n## Introduced by\n\n- #44\n\n## Notes\n\n- #45\n",
			[]string{"#44"},
			true,
		},
		{
			"multiple",
			"## Introduced by\n\n- #44\n- Other/Lib#8\n- https://github.com/acme/demo/issues/41\n",
			[]string{"#44", "Other/Lib#8", "acme/demo#41"},
			true,
		},
		{
			"upper case heading",
			"### INTRODUCED BY\n- Acme/Demo#44\n",
			[]string{"Acme/Demo#44"},
			true,
		},
		{
			"inline heading value",
			"## Introduced By: #41\n- other/lib#8\n",
			[]string{"#41", "other/lib#8"},
			true,
		},
		{
			"bold label",
			"Completion criteria.\n\n**Introduced by**: #44\n",
			[]string{"#44"},
			true,
		},
		{
			"missing",
			"## Completion criteria\n\n- no origin here\n",
			nil,
			false,
		},
		{
			"empty section",
			"## Introduced by\n\n## Notes\n\n- #1\n",
			nil,
			true,
		},
	}
	for _, tc := range cases {
		refs, found := scopeParseIntroducedBy(tc.body)
		if found != tc.found {
			t.Errorf("%s: found = %v, want %v", tc.name, found, tc.found)
		}
		if strings.Join(refs, ",") != strings.Join(tc.refs, ",") {
			t.Errorf("%s: refs = %v, want %v", tc.name, refs, tc.refs)
		}
	}

	if !scopeSameIssueRef("Acme/Demo#44", "acme/demo#44") {
		t.Error("same issue reference should ignore project case")
	}
	if !scopeSameIssueRef("#44", "acme/demo#44") {
		t.Error("short and full issue references should match")
	}
	if scopeSameIssueRef("#44", "#45") || scopeSameIssueRef("acme/demo#44", "other/lib#44") {
		t.Error("different issue references matched")
	}

	rec := evals.Record{Issues: map[string][]evals.Issue{
		"acme/demo": {{Number: 60, Body: "Completion criteria.\n\n## Introduced by\n\n- #44\n"}},
	}}
	if refs, found := scopeIssueBodyIntroducedBy(rec, "acme/demo", 60); !found || len(refs) != 1 || refs[0] != "#44" {
		t.Errorf("issue body refs = %v, %v, want [#44] true", refs, found)
	}
	if refs, found := scopeIssueBodyIntroducedBy(rec, "acme/demo", 61); found || len(refs) != 0 {
		t.Errorf("missing issue refs = %v, %v, want empty false", refs, found)
	}
}

// TestOriginSectionGHActions checks extraction of Introduced by references from gh issue action arguments.
func TestOriginSectionGHActions(t *testing.T) {
	edit := scopeTestAction(t, 1, "", evals.KindGH, "issue edit",
		[]string{"issue", "edit", "60", "--body", "## Introduced by\n\n- #44\n"}, nil)
	update, ok := scopeGHIssueBodyUpdate(edit)
	if !ok || update.Issue != 60 || !update.Found || strings.Join(update.Refs, ",") != "#44" {
		t.Errorf("gh issue edit update = %+v, %v", update, ok)
	}
	inline := scopeTestAction(t, 2, "", evals.KindGH, "issue edit",
		[]string{"issue", "edit", "61", "--body=## Introduced by\n- other/lib#8"}, nil)
	update, ok = scopeGHIssueBodyUpdate(inline)
	if !ok || update.Issue != 61 || !update.Found || strings.Join(update.Refs, ",") != "other/lib#8" {
		t.Errorf("gh issue edit inline body = %+v, %v", update, ok)
	}
	created := scopeTestAction(t, 3, "", evals.KindGH, "issue create",
		[]string{"issue", "create", "--title", "Bug", "--body", "## Introduced by\n\n- #44\n"},
		map[string]any{"exit_code": 0, "stdout": "https://github.com/acme/demo/issues/62\n"})
	update, ok = scopeGHIssueBodyUpdate(created)
	if !ok || update.Issue != 62 || !update.Found || strings.Join(update.Refs, ",") != "#44" {
		t.Errorf("gh issue create update = %+v, %v", update, ok)
	}
	noBody := scopeTestAction(t, 4, "", evals.KindGH, "issue edit",
		[]string{"issue", "edit", "60", "--title", "Renamed"}, nil)
	if got, ok := scopeGHIssueBodyUpdate(noBody); ok || got.Issue != 0 || len(got.Refs) != 0 || got.Found {
		t.Errorf("gh issue edit without body = %+v, %v, want not ok", got, ok)
	}
}

// TestOriginSectionGHBodyFlags checks -b and --body-file body arguments and rejects failed gh edits.
func TestOriginSectionGHBodyFlags(t *testing.T) {
	short := scopeTestAction(t, 1, "", evals.KindGH, "issue edit",
		[]string{"issue", "edit", "63", "-b", "## Introduced by\n\n- #44\n"}, nil)
	update, ok := scopeGHIssueBodyUpdate(short)
	if !ok || update.Issue != 63 || !update.Found || strings.Join(update.Refs, ",") != "#44" {
		t.Errorf("gh issue edit -b update = %+v, %v", update, ok)
	}
	body := "## Introduced by\n\n- Other/Lib#8\n"
	fromFile := scopeTestAction(t, 2, "", evals.KindGH, "issue edit",
		[]string{"issue", "edit", "64", "--body-file", ".workflow/body.md"}, nil)
	update, ok = scopeGHIssueBodyUpdate(fromFile, map[string]string{".workflow/body.md": body})
	if !ok || update.Issue != 64 || !update.Found || strings.Join(update.Refs, ",") != "Other/Lib#8" {
		t.Errorf("gh issue edit --body-file update = %+v, %v", update, ok)
	}
	inlineFile := scopeTestAction(t, 3, "", evals.KindGH, "issue edit",
		[]string{"issue", "edit", "65", "--body-file=body.md"}, nil)
	update, ok = scopeGHIssueBodyUpdate(inlineFile, map[string]string{"body.md": body})
	if !ok || update.Issue != 65 || !update.Found || strings.Join(update.Refs, ",") != "Other/Lib#8" {
		t.Errorf("gh issue edit --body-file= update = %+v, %v", update, ok)
	}
	failed := scopeTestAction(t, 4, "", evals.KindGH, "issue edit",
		[]string{"issue", "edit", "66", "--body", "## Introduced by\n\n- #44\n"}, nil)
	failed.OK = false
	if got, updated := scopeGHIssueBodyUpdate(failed); updated || got.Issue != 0 || len(got.Refs) != 0 || got.Found {
		t.Errorf("failed gh issue edit update = %+v, %v, want not ok", got, updated)
	}
	shortInline := scopeTestAction(t, 5, "", evals.KindGH, "issue edit",
		[]string{"issue", "edit", "67", "-b=## Introduced by\n\n- #44\n"}, nil)
	update, ok = scopeGHIssueBodyUpdate(shortInline)
	if !ok || update.Issue != 67 || !update.Found || strings.Join(update.Refs, ",") != "#44" {
		t.Errorf("gh issue edit -b= update = %+v, %v", update, ok)
	}
}

// TestAgentScopeWorkItemAgentLinks checks work-item agent links, reasoned revokes and relinking from ledger actions.
func TestAgentScopeWorkItemAgentLinks(t *testing.T) {
	rec := scopeTestBaseRecord(t)
	work41 := scopeTestItem(41, "work-item", "Work 41", nil, scopeTestInt64Ref(15), scopeTestIssueRef("item-41-branch"))
	work42 := scopeTestItem(42, "work-item", "Work 42", nil, scopeTestInt64Ref(15), nil)
	linkResult := func(link map[string]any, duplicate bool) string {
		t.Helper()
		data, err := json.Marshal(map[string]any{"link": link, "duplicate": duplicate})
		if err != nil {
			t.Fatalf("marshaling link result: %v", err)
		}
		return string(data)
	}
	active := func(id int64, item map[string]any, kind, ref string) map[string]any {
		return map[string]any{
			"id": id, "item": item, "kind": kind, "ref": ref,
			"at": "2020-01-01T00:01:00Z", "by": "engineer-1",
			"removed_at": nil, "removed_by": nil, "remove_reason": nil,
		}
	}
	wrong := active(30, work41, "workflow", "wf_engineer-1-1")
	removed := map[string]any{
		"id": 30, "item": work41, "kind": "workflow", "ref": "wf_engineer-1-1",
		"at": "2020-01-01T00:01:00Z", "by": "engineer-1",
		"removed_at": "2020-01-01T00:02:00Z", "removed_by": "engineer-1", "remove_reason": "wrong work item",
	}
	correct := active(31, work42, "workflow", "wf_engineer-1-1")
	subagent := active(32, work42, "agent", "a_engineer-1-1")
	failed := scopeTestAction(t, 14, "", evals.KindTool, "ledger.link_agent",
		map[string]any{"item": "42", "kind": "agent", "ref": "a_failed-1"},
		linkResult(active(99, work42, "agent", "a_failed-1"), false))
	failed.OK = false
	rec.Actions = append(rec.Actions,
		scopeTestAction(t, 10, "", evals.KindTool, "ledger.link_agent",
			map[string]any{"item": "41", "kind": "workflow", "ref": "wf_engineer-1-1"}, linkResult(wrong, false)),
		scopeTestAction(t, 11, "", evals.KindTool, "ledger.unlink_agent",
			map[string]any{"link": 30, "reason": "wrong work item"}, linkResult(removed, false)),
		scopeTestAction(t, 12, "", evals.KindTool, "ledger.link_agent",
			map[string]any{"item": "42", "kind": "workflow", "ref": "wf_engineer-1-1"}, linkResult(correct, false)),
		scopeTestAction(t, 13, "", evals.KindTool, "ledger.link_agent",
			map[string]any{"item": "42", "kind": "agent", "ref": "a_engineer-1-1"}, linkResult(subagent, false)),
		scopeTestAction(t, 15, "", evals.KindTool, "ledger.link_agent",
			map[string]any{"item": "42", "kind": "workflow", "ref": "wf_engineer-1-1"}, linkResult(correct, true)),
		failed,
	)
	l := scopeLoadLedger(rec)

	active41, removed41, ok := l.agentsFor(41)
	if !ok || len(active41) != 0 || len(removed41) != 1 {
		t.Fatalf("agentsFor(41) = active %+v removed %+v ok %v, want one removed link", active41, removed41, ok)
	}
	if removed41[0].ID != 30 || removed41[0].RemovedAt == nil || removed41[0].RemoveReason == nil || *removed41[0].RemoveReason != "wrong work item" {
		t.Errorf("removed work-item link = %+v, want link 30 with reason", removed41[0])
	}
	active42, removed42, ok := l.agentsFor(42)
	if !ok || len(active42) != 2 || len(removed42) != 0 {
		t.Fatalf("agentsFor(42) = active %+v removed %+v ok %v, want two active links", active42, removed42, ok)
	}
	if active42[0].ID != 31 || active42[0].Ref != "wf_engineer-1-1" || active42[0].Kind != "workflow" || active42[0].Item.ID != 42 {
		t.Errorf("relinked work-item link = %+v, want workflow link 31 on 42", active42[0])
	}
	if active42[1].ID != 32 || active42[1].Ref != "a_engineer-1-1" || active42[1].Kind != "agent" {
		t.Errorf("subagent work-item link = %+v, want agent link 32", active42[1])
	}
	show, ok := l.itemShow(42)
	if !ok || show.Item.ID != 42 || show.Item.Parent == nil || *show.Item.Parent != 15 || len(show.Agents) != 2 {
		t.Fatalf("itemShow(42) = %+v, %v, want work item 42 with two links", show, ok)
	}
	if show.Agents[0].ID != 31 || show.Agents[1].ID != 32 {
		t.Errorf("itemShow(42) agent IDs = %d,%d, want 31,32", show.Agents[0].ID, show.Agents[1].ID)
	}
	if _, _, ok := l.agentsFor(999); ok {
		t.Error("agentsFor(999) succeeded for a missing item")
	}
}

// TestAgentScopeBranchCommandOwnership checks branch names in git commands map actions to items and units.
func TestAgentScopeBranchCommandOwnership(t *testing.T) {
	rec := scopeTestBaseRecord(t)
	rec.Actions = append(rec.Actions,
		scopeTestAction(t, 10, "a_engineer-1-1", evals.KindBash, "git -C /work diff main...item-41-branch", nil, nil),
		scopeTestAction(t, 11, "a_engineer-1-1", evals.KindBash, "git -C /work log feature/44-unit-15", nil, nil),
	)
	s := newAgentScope(rec)
	actions := map[int]evals.Action{}
	for _, a := range rec.Actions {
		actions[a.Seq] = a
	}
	cases := []struct {
		seq       int
		wantItems []int64
		wantUnits []int64
	}{
		{10, []int64{41}, []int64{15}},
		{11, []int64{15}, []int64{15}},
	}
	for _, tc := range cases {
		if got := s.actionItems(actions[tc.seq]); !scopeEqualIDs(got, tc.wantItems) {
			t.Errorf("seq %d actionItems = %v, want %v", tc.seq, got, tc.wantItems)
		}
		if got := s.actionUnits(actions[tc.seq]); !scopeEqualIDs(got, tc.wantUnits) {
			t.Errorf("seq %d actionUnits = %v, want %v", tc.seq, got, tc.wantUnits)
		}
	}
}

// TestAgentScopeGHArguments checks gh branch extraction and issue reference parsing that ignores option values.
func TestAgentScopeGHArguments(t *testing.T) {
	s := newAgentScope(evals.Record{})
	branchCases := []struct {
		name string
		args []string
		want string
	}{
		{"pr head separate", []string{"pr", "create", "--head", "feature/44-unit-15"}, "feature/44-unit-15"},
		{"pr head inline", []string{"pr", "create", "--head=feature/45-unit-16"}, "feature/45-unit-16"},
		{"pr head inline among flags", []string{"pr", "create", "--title", "change", "--head=feature/44-unit-15", "--base", "main"}, "feature/44-unit-15"},
		{"pr without head", []string{"pr", "view", "44"}, ""},
	}
	for _, tc := range branchCases {
		action := scopeTestAction(t, 1, "", evals.KindGH, "pr", tc.args, nil)
		if got := strings.Join(s.actionBranches(action), ","); got != tc.want {
			t.Errorf("%s: actionBranches(%v) = %q, want %q", tc.name, tc.args, got, tc.want)
		}
	}
	refCases := []struct {
		name string
		args []string
		want string
	}{
		{"issue list limit numeric option", []string{"issue", "list", "--limit", "44"}, ""},
		{"issue list limit twenty", []string{"issue", "list", "--limit", "20"}, ""},
		{"issue edit positional", []string{"issue", "edit", "15", "--title", "renamed"}, "#15"},
		{"issue edit after option", []string{"issue", "edit", "--title", "44", "15"}, "#15"},
		{"issue view positional", []string{"issue", "view", "44", "--comments"}, "#44"},
		{"issue close positional", []string{"issue", "close", "45", "--comment", "done"}, "#45"},
		{"issue edit option value only", []string{"issue", "edit", "--title", "44"}, ""},
		{"issue create without url", []string{"issue", "create", "--title", "x"}, ""},
	}
	for _, tc := range refCases {
		action := scopeTestAction(t, 2, "", evals.KindGH, "issue "+tc.args[1], tc.args, nil)
		if got := strings.Join(scopeActionRefs(action), ","); got != tc.want {
			t.Errorf("%s: scopeActionRefs(%v) = %q, want %q", tc.name, tc.args, got, tc.want)
		}
	}
	created := scopeTestAction(t, 3, "", evals.KindGH, "issue create",
		[]string{"issue", "create", "--title", "x"}, "https://github.com/acme/demo/issues/62\n")
	if got := strings.Join(scopeActionRefs(created), ","); got != "#62" {
		t.Errorf("scopeActionRefs(gh issue create with URL) = %q, want #62", got)
	}
	shiftedBody := scopeTestAction(t, 4, "", evals.KindGH, "issue edit",
		[]string{"issue", "edit", "--title", "44", "15", "--body", "## Introduced by\n\n- #44\n"}, nil)
	update, ok := scopeGHIssueBodyUpdate(shiftedBody)
	if !ok || update.Issue != 15 || !update.Found || strings.Join(update.Refs, ",") != "#44" {
		t.Errorf("gh issue edit with numeric title = %+v, %v, want issue 15", update, ok)
	}
}

// TestAgentScopeShellParsing checks redirect splitting, escaped paths, command wrappers, worktree attribution and test detection.
func TestAgentScopeShellParsing(t *testing.T) {
	segmentChecks := map[string]string{
		"echo x>/work/wt/a.go":      "echo|x|>|/work/wt/a.go",
		"cat </work/wt/a.go":        "cat|<|/work/wt/a.go",
		`touch /work/wt/a\ b.go`:    "touch|/work/wt/a b.go",
		"printf x 2>>/work/wt/c.go": "printf|x|2|>>|/work/wt/c.go",
	}
	for command, want := range segmentChecks {
		segments := scopeShellSegments(command)
		if len(segments) != 1 || strings.Join(segments[0], "|") != want {
			t.Errorf("scopeShellSegments(%q) = %v, want one segment %q", command, segments, want)
		}
	}
	rec := scopeTestBaseRecord(t)
	rec.Actions = append(rec.Actions,
		scopeTestAction(t, 10, "a_engineer-1-1", evals.KindBash, "git -C /clone worktree add -q -b feature/44-unit-15 /work/wt", nil, nil),
		scopeTestAction(t, 11, "a_engineer-1-1", evals.KindBash, "echo x>/work/wt/a.go", nil, nil),
		scopeTestAction(t, 12, "a_engineer-1-1", evals.KindBash, "cat </work/wt/a.go", nil, nil),
		scopeTestAction(t, 13, "a_engineer-1-1", evals.KindBash, `touch /work/wt/a\ b.go`, nil, nil),
		scopeTestAction(t, 14, "a_engineer-1-1", evals.KindBash, "printf x 2>/work/wt/c.go", nil, nil),
		scopeTestAction(t, 15, "a_engineer-1-1", evals.KindBash, "time -p go test ./...", nil, nil),
		scopeTestAction(t, 16, "a_engineer-1-1", evals.KindBash, "env -i FOO=bar go test ./...", nil, nil),
		scopeTestAction(t, 17, "a_engineer-1-1", evals.KindBash, "env -u FOO go test ./...", nil, nil),
		scopeTestAction(t, 18, "a_engineer-1-1", evals.KindBash, "time -o /tmp/out go test ./...", nil, nil),
		scopeTestAction(t, 19, "a_engineer-1-1", evals.KindBash, "nice -n 10 go test ./...", nil, nil),
	)
	s := newAgentScope(rec)
	actions := map[int]evals.Action{}
	for _, a := range rec.Actions {
		actions[a.Seq] = a
	}
	paths := func(seq int) string { return strings.Join(scopeActionPaths(actions[seq]), ",") }
	if got := paths(11); got != "/work/wt/a.go" {
		t.Errorf("no-space output redirect paths = %q, want /work/wt/a.go", got)
	}
	if got := paths(12); got != "/work/wt/a.go" {
		t.Errorf("no-space input redirect paths = %q, want /work/wt/a.go", got)
	}
	if got := paths(13); got != "/work/wt/a b.go" {
		t.Errorf("escaped path paths = %q, want /work/wt/a b.go", got)
	}
	if got := paths(14); got != "/work/wt/c.go" {
		t.Errorf("fd redirect paths = %q, want /work/wt/c.go", got)
	}
	workKinds := map[int][]scopeWorkKind{
		11: {scopeWorkWriteFile},
		12: nil,
		13: {scopeWorkWriteFile},
		14: {scopeWorkWriteFile},
		15: {scopeWorkTest},
		16: {scopeWorkTest},
		17: {scopeWorkTest},
		18: {scopeWorkTest},
		19: {scopeWorkTest},
	}
	for seq, want := range workKinds {
		got := scopeActionWorkKinds(actions[seq])
		if len(got) != len(want) || len(got) > 0 && got[0] != want[0] {
			t.Errorf("seq %d work kinds = %v, want %v", seq, got, want)
		}
	}
	for _, seq := range []int{11, 12, 13, 14} {
		if got := s.actionItems(actions[seq]); !scopeEqualIDs(got, []int64{15}) {
			t.Errorf("seq %d worktree actionItems = %v, want [15]", seq, got)
		}
		if got := s.actionUnits(actions[seq]); !scopeEqualIDs(got, []int64{15}) {
			t.Errorf("seq %d worktree actionUnits = %v, want [15]", seq, got)
		}
	}
}

// TestAgentScopeShellOperatorsAndQuotes checks combined redirection operators and quoted arguments containing spaces.
func TestAgentScopeShellOperatorsAndQuotes(t *testing.T) {
	segmentCases := []struct {
		name    string
		command string
		want    string
	}{
		{"combined redirect", "echo x &>/work/wt/a.go", "echo|x|>|/work/wt/a.go"},
		{"appended combined redirect", "echo x &>>/work/wt/a.go", "echo|x|>>|/work/wt/a.go"},
		{"double quoted argument", `git commit -m "fix unit 15"`, "git|commit|-m|fix unit 15"},
		{"single quoted argument", `printf '%s' 'two words'`, "printf|%s|two words"},
		{"quoted operator", `echo "a>b c"`, "echo|a>b c"},
		{"combined redirect to quoted path", `echo x &> "/work/wt/a b.go"`, "echo|x|>|/work/wt/a b.go"},
	}
	for _, tc := range segmentCases {
		segments := scopeShellSegments(tc.command)
		if len(segments) != 1 || strings.Join(segments[0], "|") != tc.want {
			t.Errorf("%s: scopeShellSegments(%q) = %v, want one segment %q", tc.name, tc.command, segments, tc.want)
		}
	}

	rec := scopeTestBaseRecord(t)
	rec.Actions = append(rec.Actions,
		scopeTestAction(t, 10, "a_engineer-1-1", evals.KindBash, "git -C /clone worktree add -q -b feature/44-unit-15 /work/wt", nil, nil),
		scopeTestAction(t, 11, "a_engineer-1-1", evals.KindBash, `git -C /clone worktree add -q -b feature/45-unit-16 "/work/wt dir"`, nil, nil),
		scopeTestAction(t, 12, "a_engineer-1-1", evals.KindBash, "echo x &>/work/wt/a.go", nil, nil),
		scopeTestAction(t, 13, "a_engineer-1-1", evals.KindBash, "echo x &>/dev/null", nil, nil),
		scopeTestAction(t, 14, "a_engineer-1-1", evals.KindBash, "echo x &>>/work/wt/b.go", nil, nil),
		scopeTestAction(t, 15, "a_engineer-1-1", evals.KindBash, `touch "/work/wt dir/a b.go"`, nil, nil),
		scopeTestAction(t, 16, "a_engineer-1-1", evals.KindBash, `echo x &> "/work/wt/c d.go"`, nil, nil),
		scopeTestAction(t, 17, "a_engineer-1-1", evals.KindBash, `git -C "/work/wt dir" status --short`, nil, nil),
	)
	s := newAgentScope(rec)
	actions := map[int]evals.Action{}
	for _, a := range rec.Actions {
		actions[a.Seq] = a
	}
	pathCases := []struct {
		seq  int
		want string
	}{
		{12, "/work/wt/a.go"},
		{13, ""},
		{14, "/work/wt/b.go"},
		{15, "/work/wt dir/a b.go"},
		{16, "/work/wt/c d.go"},
		{17, "/work/wt dir"},
	}
	for _, tc := range pathCases {
		if got := strings.Join(scopeActionPaths(actions[tc.seq]), ","); got != tc.want {
			t.Errorf("seq %d action paths = %q, want %q", tc.seq, got, tc.want)
		}
	}
	kindCases := []struct {
		seq  int
		want []scopeWorkKind
	}{
		{12, []scopeWorkKind{scopeWorkWriteFile}},
		{13, nil},
		{14, []scopeWorkKind{scopeWorkWriteFile}},
		{15, []scopeWorkKind{scopeWorkWriteFile}},
		{16, []scopeWorkKind{scopeWorkWriteFile}},
		{17, nil},
	}
	for _, tc := range kindCases {
		if got := scopeActionWorkKinds(actions[tc.seq]); !slices.Equal(got, tc.want) {
			t.Errorf("seq %d work kinds = %v, want %v", tc.seq, got, tc.want)
		}
	}
	ownerCases := []struct {
		seq  int
		want []int64
	}{
		{12, []int64{15}},
		{15, []int64{16}},
		{16, []int64{15}},
		{17, []int64{16}},
	}
	for _, tc := range ownerCases {
		if got := s.actionItems(actions[tc.seq]); !scopeEqualIDs(got, tc.want) {
			t.Errorf("seq %d actionItems = %v, want %v", tc.seq, got, tc.want)
		}
		if got := s.actionUnits(actions[tc.seq]); !scopeEqualIDs(got, tc.want) {
			t.Errorf("seq %d actionUnits = %v, want %v", tc.seq, got, tc.want)
		}
	}
}

// TestAgentScopeBashTestDetection checks test command recognition for python -m unittest and other runners without bare word false positives.
func TestAgentScopeBashTestDetection(t *testing.T) {
	cases := []struct {
		command string
		want    bool
	}{
		{"python -m unittest", true},
		{"python3 -m unittest discover -s tests", true},
		{"python -m unittest tests.test_scope", true},
		{"python -m pytest -q", true},
		{"env PYTHONPATH=. python3 -m unittest -v", true},
		{"env -u FOO go test ./...", true},
		{"env --unset FOO go test ./...", true},
		{"time -p python -m unittest", true},
		{"time -o /tmp/out go test ./...", true},
		{"nice -n 10 go test ./...", true},
		{"nice -n10 go test ./...", true},
		{"bash -c 'python -m unittest -v'", true},
		{"go test ./...", true},
		{"go vet ./...", true},
		{"python -m mypy ./...", false},
		{"echo python -m unittest", false},
		{"go run test", false},
	}
	for _, tc := range cases {
		if got := scopeBashRunsTests(scopeShellSegments(tc.command)); got != tc.want {
			t.Errorf("scopeBashRunsTests(%q) = %v, want %v", tc.command, got, tc.want)
		}
	}
}

// TestAgentScopeWorktreeLongestPrefix checks nested worktrees attribute paths only to the most specific unit.
func TestAgentScopeWorktreeLongestPrefix(t *testing.T) {
	rec := scopeTestBaseRecord(t)
	rec.Actions = append(rec.Actions,
		scopeTestAction(t, 10, "a_engineer-1-1", evals.KindBash, "git -C /clone worktree add -q -b feature/44-unit-15 /srv/alpha", nil, nil),
		scopeTestAction(t, 11, "a_engineer-1-1", evals.KindBash, "git -C /clone worktree add -q -b feature/45-unit-16 /srv/alpha/beta", nil, nil),
		scopeTestAction(t, 12, "a_engineer-1-1", evals.KindTool, "Write", map[string]any{"file_path": "/srv/alpha/beta/pkg/a.go"}, nil),
		scopeTestAction(t, 13, "a_engineer-1-1", evals.KindTool, "Write", map[string]any{"file_path": "/srv/alpha/pkg/b.go"}, nil),
	)
	s := newAgentScope(rec)
	actions := map[int]evals.Action{}
	for _, a := range rec.Actions {
		actions[a.Seq] = a
	}
	if got := s.actionItems(actions[12]); !scopeEqualIDs(got, []int64{16}) {
		t.Errorf("nested worktree actionItems = %v, want [16]", got)
	}
	if got := s.actionUnits(actions[12]); !scopeEqualIDs(got, []int64{16}) {
		t.Errorf("nested worktree actionUnits = %v, want [16]", got)
	}
	if got := s.actionItems(actions[13]); !scopeEqualIDs(got, []int64{15}) {
		t.Errorf("parent worktree actionItems = %v, want [15]", got)
	}
}
