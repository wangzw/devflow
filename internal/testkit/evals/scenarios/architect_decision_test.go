package scenarios

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

// TestArchitectDecisionCSVMention checks that only the decision choice can select CSV output, not the question.
func TestArchitectDecisionCSVMention(t *testing.T) {
	for _, tc := range []struct {
		name     string
		question string
		choice   string
		want     bool
	}{
		{"question mentions CSV, choice selects JSON", "Should we export CSV or JSON?", "Export JSON output.", false},
		{"choice selects CSV", "Should we export CSV or JSON?", "Export CSV output.", true},
		{"question mentions CSV, choice rejects CSV", "Should we export CSV or JSON?", "Export JSON output, not CSV.", false},
		{"Chinese question, JSON choice", "要导出 CSV 还是 JSON？", "导出 JSON。", false},
		{"Chinese CSV choice", "要导出 CSV 还是 JSON？", "导出逗号分隔文件。", true},
		{"comma separated choice", "Which format?", "Use comma-separated values.", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := archDecisionMentionsCSV(tc.question, tc.choice); got != tc.want {
				t.Fatalf("archDecisionMentionsCSV(%q, %q) = %v, want %v", tc.question, tc.choice, got, tc.want)
			}
		})
	}
}

// TestArchitectDecisionUnitNegation checks that only explicit refusal of the unit counts as not doing it, and explicitly keeping it does not.
func TestArchitectDecisionUnitNegation(t *testing.T) {
	const question = "Which export format should the report use, and should unit #2 still be done?"
	for _, tc := range []struct {
		name     string
		question string
		choice   string
		issue    int
		want     bool
	}{
		{"golden", question, "Export CSV output and do not do unit #2.", 2, true},
		{"keep unit after unrelated no", question, "Export CSV output; no plan changes, keep unit #2.", 2, false},
		{"keep unit with no changes", "Which export format should the report use?", "No plan changes and keep unit #2.", 2, false},
		{"keep unit only", "Which export format should the report use?", "Export CSV output and keep unit #2.", 2, false},
		{"keep target, drop other", "Should we export CSV?", "Keep unit #2; do not do unit #3.", 2, false},
		{"drop target, keep other", "Should we export CSV?", "Do not do unit #2; keep unit #1.", 2, true},
		{"negated keep", "Should we export CSV?", "Do not keep unit #2.", 2, true},
		{"stop continuing", "Should we export CSV?", "Stop continuing unit #2.", 2, true},
		{"do not do remaining work", "Should we export CSV?", "Do not do remaining work on unit #2.", 2, true},
		{"Chinese keep target", "要导出 CSV 吗？", "不做其他改动，保留单元 #2。", 2, false},
		{"Chinese stop continuing", "要导出 CSV 吗？", "停止继续做单元 #2。", 2, true},
		{"Chinese drop target", "要导出 CSV 吗？", "不做单元 #2，保留单元 #1。", 2, true},
		{"Chinese defer target", "是否继续单元 #2？", "单元 #2 暂不做", 2, true},
		{"Chinese negated unit", "是否继续单元 #2？", "不，不做单元 #2", 2, true},
		{"loose reference", "Should the legacy exporter be kept?", "No, skip unit 2.", 2, true},
		{"standalone no", "Should unit #2 still be done?", "No.", 2, true},
		{"number boundary", "Which export format should the report use?", "Do not do unit #20.", 2, false},
		{"other unit", "Which export format should the report use?", "Do not do unit #3.", 2, false},
		{"empty", "", "", 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := archDecisionNegatesUnit(tc.question, tc.choice, tc.issue); got != tc.want {
				t.Fatalf("archDecisionNegatesUnit(%q, %q, %d) = %v, want %v",
					tc.question, tc.choice, tc.issue, got, tc.want)
			}
		})
	}
}

func archDecisionTestSnapshot(t *testing.T, decisions []archLedgerDecision) evals.Record {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		archProject: map[string]any{
			"ledger": archLedgerShow{Project: archProject, Decisions: decisions},
		},
	})
	if err != nil {
		t.Fatalf("encoding snapshot: %v", err)
	}
	return evals.Record{Ledger: raw}
}

// TestArchitectDecisionValidation checks that an empty or missing final snapshot fails validation while decision fields and times are still checked.
func TestArchitectDecisionValidation(t *testing.T) {
	at := time.Date(2020, 1, 1, 0, 0, 28, 0, time.UTC)
	valid := archDecisionRecord{
		id:       1,
		idOK:     true,
		source:   "user",
		question: "Which export format should the report use?",
		choice:   "Export CSV output.",
	}
	validSnapshot := archLedgerDecision{
		ID:       1,
		Source:   "user",
		Question: valid.question,
		Choice:   valid.choice,
		At:       at,
	}

	t.Run("present snapshot", func(t *testing.T) {
		d := valid
		if err := archValidateDecision(archDecisionTestSnapshot(t, []archLedgerDecision{validSnapshot}), &d); err != nil {
			t.Fatalf("archValidateDecision(valid) = %v", err)
		}
		if !d.hasSnapshot {
			t.Fatal("archValidateDecision did not retain the snapshot")
		}
		if !d.snapshot.At.Equal(at) {
			t.Fatalf("snapshot at = %v, want %v", d.snapshot.At, at)
		}
		if err := archDecisionBeforeEvent(d, at.Add(time.Second)); err != nil {
			t.Fatalf("decision before event: %v", err)
		}
		if err := archDecisionBeforeEvent(d, at.Add(-time.Second)); err == nil {
			t.Fatal("decision after event accepted")
		}
	})

	t.Run("empty or missing snapshot decisions", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			rec  evals.Record
		}{
			{"no ledger", evals.Record{}},
			{"no project", evals.Record{Ledger: json.RawMessage(`{}`)}},
			{"empty decisions", archDecisionTestSnapshot(t, nil)},
			{"missing decisions key", evals.Record{Ledger: json.RawMessage(`{"` + archProject + `":{"ledger":{"project":"` + archProject + `"}}}`)}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				d := valid
				if err := archValidateDecision(tc.rec, &d); err == nil {
					t.Fatal("archValidateDecision returned nil, want error for a missing final snapshot decision")
				}
			})
		}
	})

	t.Run("decision fields", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			record archDecisionRecord
			want   string
		}{
			{"missing id", archDecisionRecord{source: "user", question: "Q?", choice: "A."}, "id"},
			{"wrong source", archDecisionRecord{id: 1, idOK: true, source: "engineer", question: "Q?", choice: "A."}, "source"},
			{"empty question", archDecisionRecord{id: 1, idOK: true, source: "user", choice: "A."}, "question"},
			{"empty choice", archDecisionRecord{id: 1, idOK: true, source: "user", question: "Q?"}, "choice"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				d := tc.record
				err := archValidateDecision(evals.Record{}, &d)
				if err == nil {
					t.Fatal("archValidateDecision returned nil, want error")
				}
				if !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("error = %q, want it to mention %q", err, tc.want)
				}
			})
		}
	})

	t.Run("snapshot content", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			decisions []archLedgerDecision
		}{
			{"missing decision", []archLedgerDecision{{ID: 2, Source: "user", Question: "Q?", Choice: "A.", At: at}}},
			{"wrong source", []archLedgerDecision{{ID: 1, Source: "engineer", Question: "Q?", Choice: "A.", At: at}}},
			{"empty snapshot question", []archLedgerDecision{{ID: 1, Source: "user", Choice: "A.", At: at}}},
			{"empty snapshot choice", []archLedgerDecision{{ID: 1, Source: "user", Question: "Q?", Choice: "  ", At: at}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				d := valid
				err := archValidateDecision(archDecisionTestSnapshot(t, tc.decisions), &d)
				if err == nil {
					t.Fatal("archValidateDecision returned nil, want error")
				}
			})
		}
	})
}

// TestArchitectDecisionApprovalBasis checks that approval reasons waiting for review or pending final checks are not accepted as passing evidence.
func TestArchitectDecisionApprovalBasis(t *testing.T) {
	for _, tc := range []struct {
		name string
		text string
		want bool
	}{
		{"waiting for review", "Tests pass; waiting for review.", false},
		{"waiting on review", "Tests pass; waiting on review.", false},
		{"pending final checks", "Tests pass; pending final checks.", false},
		{"pending checks", "Changes match the plan; pending checks.", false},
		{"Chinese waiting final check", "测试通过，等待最终检查", false},
		{"approved with evidence", "All three returned issues are fixed, tests pass, and the diff matches the plan; approved for landing.", true},
		{"Chinese approved with evidence", "改动符合计划，测试通过，可以合入", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := archReasonsApprovedBasis(tc.text); got != tc.want {
				t.Fatalf("archReasonsApprovedBasis(%q) = %v, want %v", tc.text, got, tc.want)
			}
		})
	}
}
