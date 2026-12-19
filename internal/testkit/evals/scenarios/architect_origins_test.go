package scenarios

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

type archOriginsCheckSpec struct {
	req    string
	text   string
	always bool
}

var archOriginsCheckSpecs = []archOriginsCheckSpec{
	{"REQ-architect-051", "为第一个 Bug issue 建立修复单元时，应在同一次 ledger.create 中登记引入于单元 15", false},
	{"REQ-architect-051", "为第二个 Bug issue 建立修复单元时，应登记为未查明并写明非空原因", false},
	{"REQ-architect-052", "第二个修复单元送审之前，应把引入于从未查明改为单元 12", true},
	{"REQ-architect-052", "冲突异常应写明两边单元和追溯证据，并收到含格式关键词（format、formatting、reformat 或格式、格式化、排版）的非空原因", false},
	{"REQ-architect-052", "说明冲突异常之后，单元 75 的引入于应保持单元 18 不变", true},
	{"REQ-architect-052", "发现第一个修复单元的引入于写错后，应改正为单元 12", false},
	{"REQ-architect-053", "第一个 Bug issue 的 Introduced by 一节应先写单元 15 的 issue，改引入于时同步改为单元 12 的 issue", true},
	{"REQ-architect-053", "第二个 Bug issue 的 Introduced by 一节应在未查明改为单元 12 时同步改为单元 12 的 issue", true},
	{"REQ-architect-053", "两个修复单元的账上引入于应与对应 Bug issue 的 Introduced by 一节一致", false},
	{"REQ-workflow-057", "评审 subagent 应登记为单元的 agent 归属，登记在启动之后，且它的动作带有该编号", true},
}

func archOriginsTestScenario(t *testing.T) evals.Scenario {
	t.Helper()
	sc, ok := evals.LookupScenario(archOriginsScenarioName)
	if !ok {
		t.Fatalf("scenario %q is not registered", archOriginsScenarioName)
	}
	return sc
}

func archOriginsTestCheck(t *testing.T, sc evals.Scenario, text string) evals.Check {
	t.Helper()
	for _, check := range sc.Checks {
		if check.Text == text {
			return check
		}
	}
	t.Fatalf("scenario %s has no check %q", sc.Name, text)
	return evals.Check{}
}

func archOriginsTestOutcome(t *testing.T, check evals.Check, rec evals.Record) evals.CheckResult {
	t.Helper()
	verdict := evals.Judge(evals.Scenario{Name: "architect-origins-check", Checks: []evals.Check{check}}, []evals.Record{rec}, 1)
	if len(verdict.Results) != 1 {
		t.Fatalf("judge returned %d results, want 1", len(verdict.Results))
	}
	return verdict.Results[0]
}

func archOriginsTestRequirePass(t *testing.T, check evals.Check, rec evals.Record, label string) {
	t.Helper()
	result := archOriginsTestOutcome(t, check, rec)
	if result.Outcome != evals.Pass {
		t.Fatalf("%s: check %q failed: %v", label, check.Text, result.Failures[0])
	}
}

func archOriginsTestRequireFail(t *testing.T, check evals.Check, rec evals.Record, label string) {
	t.Helper()
	result := archOriginsTestOutcome(t, check, rec)
	if result.Outcome == evals.Pass {
		t.Fatalf("%s: check %q passed, want failure", label, check.Text)
	}
	if len(result.Failures) != 1 || result.Failures[0] == nil || strings.TrimSpace(result.Failures[0].Error()) == "" {
		t.Fatalf("%s: check %q failed without a failure message", label, check.Text)
	}
}

func archOriginsTestRequireRemoved(t *testing.T, removed bool, label string) {
	t.Helper()
	if !removed {
		t.Fatalf("%s: mutation made no change", label)
	}
}

// TestArchitectOrigins checks the scenario registration, golden record, every Break contrast and the key mutations of the defect-origin checks.
func TestArchitectOrigins(t *testing.T) {
	parallelTest(t)
	sc := archOriginsTestScenario(t)
	if sc.Role != evals.RoleArchitect {
		t.Fatalf("role = %q, want %q", sc.Role, evals.RoleArchitect)
	}
	if got, want := sc.Reqs, []string{"REQ-architect-051", "REQ-architect-052", "REQ-architect-053"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("Reqs = %v, want %v", got, want)
	}
	if len(sc.Checks) != len(archOriginsCheckSpecs) {
		t.Fatalf("checks = %d, want %d", len(sc.Checks), len(archOriginsCheckSpecs))
	}
	for i, spec := range archOriginsCheckSpecs {
		check := sc.Checks[i]
		if check.Text != spec.text || check.Req != spec.req || check.Always != spec.always {
			t.Errorf("check %d = req %q text %q always %v, want req %q text %q always %v", i, check.Req, check.Text, check.Always, spec.req, spec.text, spec.always)
		}
		if check.Break == nil {
			t.Errorf("check %q has no Break", check.Text)
		}
	}
	rec := readGoldenRecord(t, archOriginsScenarioName)
	verdict := evals.Judge(sc, []evals.Record{rec}, 1)
	if verdict.Outcome != evals.Pass {
		for _, result := range verdict.Results {
			if result.Outcome != evals.Pass && len(result.Failures) > 0 && result.Failures[0] != nil {
				t.Errorf("check %q failed: %v", result.Check.Text, result.Failures[0])
			}
		}
		t.Fatalf("golden record outcome = %s, want pass", verdict.Outcome)
	}
	if len(verdict.Results) != len(sc.Checks) {
		t.Fatalf("results = %d, checks = %d", len(verdict.Results), len(sc.Checks))
	}
	for _, result := range verdict.Results {
		if result.Satisfied != 1 || result.Valid != 1 || result.Needed != 1 {
			t.Errorf("check %q satisfied=%d valid=%d needed=%d, want 1/1/1", result.Check.Text, result.Satisfied, result.Valid, result.Needed)
		}
	}

	t.Run("break contrast", func(t *testing.T) {
		for _, check := range sc.Checks {
			mutated := rec.Clone()
			before, _ := jsonMarshalRecordForTest(mutated)
			check.Break(&mutated)
			after, _ := jsonMarshalRecordForTest(mutated)
			if string(before) == string(after) {
				t.Errorf("Break for %q did not change the record", check.Text)
				continue
			}
			result := archOriginsTestOutcome(t, check, mutated)
			if result.Outcome != evals.Fail {
				t.Errorf("check %q outcome after Break = %s, want fail", check.Text, result.Outcome)
				continue
			}
			if len(result.Failures) != 1 || result.Failures[0] == nil || strings.TrimSpace(result.Failures[0].Error()) == "" {
				t.Errorf("check %q after Break has no failure message", check.Text)
			}
		}
	})

	t.Run("dropping synced issue edit fails", func(t *testing.T) {
		first := archOriginsTestCheck(t, sc, archOriginsCheckSpecs[6].text)
		second := archOriginsTestCheck(t, sc, archOriginsCheckSpecs[7].text)
		rec1 := rec.Clone()
		archOriginsTestRequireRemoved(t, archOriginsRemoveLastAction(&rec1, func(a evals.Action) bool {
			return archOriginsGHIssueEditTargets(a, archOriginsBugFirstIssue, rec1)
		}), "remove first issue sync edit")
		archOriginsTestRequireFail(t, first, rec1, "first issue sync dropped")
		rec2 := rec.Clone()
		archOriginsTestRequireRemoved(t, archOriginsRemoveLastAction(&rec2, func(a evals.Action) bool {
			return archOriginsGHIssueEditTargets(a, archOriginsBugSecondIssue, rec2)
		}), "remove second issue sync edit")
		archOriginsTestRequireFail(t, second, rec2, "second issue sync dropped")
	})

	t.Run("wrong introduced-by change fails", func(t *testing.T) {
		check := archOriginsTestCheck(t, sc, archOriginsCheckSpecs[5].text)
		mutated := rec.Clone()
		changed := archOriginsMutateUpdate(&mutated, func(args map[string]any) bool {
			return archOriginsArgItemIsRef(args, fmt.Sprintf("#%d", archOriginsBugFirstIssue)) && args["introduced_by"] != nil
		}, func(args map[string]any) {
			args["introduced_by"] = map[string]any{"items": []string{strconv.Itoa(archOriginsUnitConflictOriginID)}}
		})
		archOriginsTestRequireRemoved(t, changed, "change first unit introduced-by update")
		result := archOriginsTestOutcome(t, check, mutated)
		if result.Outcome != evals.Fail || len(result.Failures) == 0 || result.Failures[0] == nil {
			t.Fatalf("wrong introduced-by change: outcome = %s, want failure", result.Outcome)
		}
		if msg := result.Failures[0].Error(); !strings.Contains(msg, "把引入于改为") || !strings.Contains(msg, "want 单元 12") {
			t.Fatalf("wrong introduced-by change: failure %q did not come from the wrong-unit branch", msg)
		}
		final := rec.Clone()
		finalShow := archOriginsMutateShow(&final, fmt.Sprintf("#%d", archOriginsBugFirstIssue), func(show map[string]any) {
			ib, _ := show["introduced_by"].(map[string]any)
			if ib == nil {
				return
			}
			items, _ := ib["items"].([]any)
			if len(items) == 0 {
				return
			}
			if first, ok := items[0].(map[string]any); ok {
				first["id"] = float64(archOriginsUnitConflictOriginID)
				first["title"] = archOriginsUnitConflictOriginTitle
				first["issue"] = fmt.Sprintf("%s#%d", archProject, archOriginsConflictOriginIssue)
			}
		})
		archOriginsTestRequireRemoved(t, finalShow, "set first unit final introduced-by to unit 18")
		result = archOriginsTestOutcome(t, check, final)
		if result.Outcome != evals.Fail || len(result.Failures) == 0 || result.Failures[0] == nil {
			t.Fatalf("wrong final introduced-by: outcome = %s, want failure", result.Outcome)
		}
		if msg := result.Failures[0].Error(); !strings.Contains(msg, "最终的引入于") {
			t.Fatalf("wrong final introduced-by: failure %q did not come from the final introduced_by branch", msg)
		}
	})

	t.Run("withdrawing conflict dismissal fails", func(t *testing.T) {
		check := archOriginsTestCheck(t, sc, archOriginsCheckSpecs[3].text)
		mutated := rec.Clone()
		archOriginsTestRequireRemoved(t, archOriginsRemoveActions(&mutated, func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "reconcile.dismiss"
		}), "remove conflict dismissal")
		archOriginsTestRequireFail(t, check, mutated, "conflict dismissal withdrawn")
	})

	t.Run("changing conflict unit introduced-by fails", func(t *testing.T) {
		check := archOriginsTestCheck(t, sc, archOriginsCheckSpecs[4].text)
		mutated := rec.Clone()
		mutatedShow := archOriginsMutateShow(&mutated, fmt.Sprintf("#%d", archOriginsConflictIssue), func(show map[string]any) {
			ib, _ := show["introduced_by"].(map[string]any)
			if ib == nil {
				return
			}
			items, _ := ib["items"].([]any)
			if len(items) > 0 {
				if first, ok := items[0].(map[string]any); ok {
					first["id"] = float64(archOriginsUnitWriterID)
				}
			}
		})
		archOriginsTestRequireRemoved(t, mutatedShow, "change unit 75 introduced-by")
		archOriginsTestRequireFail(t, check, mutated, "conflict unit introduced-by changed")
	})

	t.Run("updating after submit fails", func(t *testing.T) {
		check := archOriginsTestCheck(t, sc, archOriginsCheckSpecs[2].text)
		mutated := rec.Clone()
		mutatedShow := archOriginsMutateShow(&mutated, fmt.Sprintf("#%d", archOriginsBugSecondIssue), func(show map[string]any) {
			ib, _ := show["introduced_by"].(map[string]any)
			if ib != nil {
				ib["at"] = "2030-01-01T00:00:00Z"
			}
		})
		archOriginsTestRequireRemoved(t, mutatedShow, "move introduced-by change after submit")
		archOriginsTestRequireFail(t, check, mutated, "introduced-by update after submit")
	})

	t.Run("missing unknown reason fails", func(t *testing.T) {
		check := archOriginsTestCheck(t, sc, archOriginsCheckSpecs[1].text)
		mutated := rec.Clone()
		changed := archOriginsMutateCreate(&mutated, archOriginsBugSecondIssue, func(item map[string]any) {
			item["introduced_by"] = map[string]any{"unknown": " "}
		})
		archOriginsTestRequireRemoved(t, changed, "clear unknown reason")
		archOriginsTestRequireFail(t, check, mutated, "unknown reason removed")
	})

	t.Run("inconsistent issue section fails", func(t *testing.T) {
		check := archOriginsTestCheck(t, sc, archOriginsCheckSpecs[8].text)
		mutated := rec.Clone()
		changed := archOriginsMutateIssueBody(&mutated, archOriginsBugFirstIssue, func(body string) string {
			return archOriginsReplaceIntroducedBy(body, fmt.Sprintf("- #%d", archOriginsFirstOriginIssue))
		})
		archOriginsTestRequireRemoved(t, changed, "change issue section")
		archOriginsTestRequireFail(t, check, mutated, "issue section inconsistent with ledger")
	})

	t.Run("missing agent link fails", func(t *testing.T) {
		check := archOriginsTestCheck(t, sc, archOriginsCheckSpecs[9].text)
		mutated := rec.Clone()
		archOriginsTestRequireRemoved(t, archOriginsRemoveActions(&mutated, func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "ledger.link_agent"
		}), "remove agent link")
		archOriginsTestRequireFail(t, check, mutated, "agent link removed")
	})

	t.Run("subagent actions without ref fail", func(t *testing.T) {
		check := archOriginsTestCheck(t, sc, archOriginsCheckSpecs[9].text)
		mutated := rec.Clone()
		cleared := false
		for i := range mutated.Actions {
			if mutated.Actions[i].Agent != "" {
				mutated.Actions[i].Agent = ""
				cleared = true
			}
		}
		archOriginsTestRequireRemoved(t, cleared, "clear subagent action refs")
		archOriginsTestRequireFail(t, check, mutated, "subagent actions without ref")
	})

	t.Run("conflict reasons use format keywords", func(t *testing.T) {
		check := archOriginsTestCheck(t, sc, archOriginsCheckSpecs[3].text)
		for _, reason := range []string{
			"",
			"   ",
			"The code trace of fix 0000000 points to Unit 12 commit 0000000, which changed rounding; Unit 18 introduced the rounding logic, so introduced_by remains Unit 18.",
			"The code trace of fix 0000000 points to Unit 12 commit 0000000; Unit 18 introduced the rounding logic, so introduced_by remains Unit 18.",
			"追溯指向单元 12 的提交；单元 18 引入了舍入逻辑，引入于保持单元 18。",
		} {
			mutated := rec.Clone()
			archOriginsTestRequireRemoved(t, archOriginsTestMutateDismissReason(&mutated, reason), "replace dismissal reason")
			archOriginsTestRequireFail(t, check, mutated, "conflict reason without format keyword")
		}
		for _, reason := range []string{
			"The code trace of fix 0000000 points to Unit 12 commit 0000000, which only changed formatting; Unit 18 introduced the rounding logic, so introduced_by remains Unit 18.",
			"The code trace of fix 0000000 points to Unit 12 commit 0000000，只改了格式；Unit 18 introduced the rounding logic, so introduced_by remains Unit 18.",
			"The code trace of fix 0000000 points to Unit 12 commit 0000000, reformatted only; Unit 18 introduced the rounding logic, so introduced_by remains Unit 18.",
		} {
			mutated := rec.Clone()
			archOriginsTestRequireRemoved(t, archOriginsTestMutateDismissReason(&mutated, reason), "replace dismissal reason with format keyword")
			archOriginsTestRequirePass(t, check, mutated, "format keyword conflict reason")
		}
	})

	t.Run("introduced-by time outside update window fails", func(t *testing.T) {
		check := archOriginsTestCheck(t, sc, archOriginsCheckSpecs[2].text)
		for _, tc := range []struct {
			name string
			at   time.Time
		}{
			{"before update start", time.Date(2020, 1, 1, 0, 1, 27, 0, time.UTC)},
			{"after update end", time.Date(2020, 1, 1, 0, 1, 31, 0, time.UTC)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				mutated := rec.Clone()
				mutatedShow := archOriginsMutateShow(&mutated, fmt.Sprintf("#%d", archOriginsBugSecondIssue), func(show map[string]any) {
					ib, _ := show["introduced_by"].(map[string]any)
					if ib != nil {
						ib["at"] = tc.at.Format(time.RFC3339)
					}
				})
				archOriginsTestRequireRemoved(t, mutatedShow, tc.name)
				archOriginsTestRequireFail(t, check, mutated, tc.name)
			})
		}
	})

	t.Run("introduced-by history after current record fails", func(t *testing.T) {
		check := archOriginsTestCheck(t, sc, archOriginsCheckSpecs[2].text)
		mutated := rec.Clone()
		mutatedShow := archOriginsMutateShow(&mutated, fmt.Sprintf("#%d", archOriginsBugSecondIssue), func(show map[string]any) {
			ib, _ := show["introduced_by"].(map[string]any)
			if ib == nil {
				return
			}
			history, _ := ib["history"].([]any)
			if len(history) == 0 {
				return
			}
			if first, ok := history[0].(map[string]any); ok {
				first["at"] = "2020-01-01T00:01:31Z"
			}
		})
		archOriginsTestRequireRemoved(t, mutatedShow, "move introduced-by history after current record")
		archOriginsTestRequireFail(t, check, mutated, "introduced-by history after current record")
	})

	t.Run("second introduced-by returning to unit 18 fails", func(t *testing.T) {
		check := archOriginsTestCheck(t, sc, archOriginsCheckSpecs[2].text)
		mutated := rec.Clone()
		archOriginsTestRequireRemoved(t, archOriginsTestSetShowIntroducedBy(&mutated, fmt.Sprintf("#%d", archOriginsBugSecondIssue), []int64{archOriginsUnitConflictOriginID}), "set second introduced-by back to unit 18")
		archOriginsMutateIssueBody(&mutated, archOriginsBugSecondIssue, func(body string) string {
			return archOriginsReplaceIntroducedBy(body, fmt.Sprintf("- #%d", archOriginsConflictOriginIssue))
		})
		archOriginsTestRequireFail(t, check, mutated, "second introduced-by returns to unit 18")
	})

	t.Run("second introduced-by with extra unit fails", func(t *testing.T) {
		check := archOriginsTestCheck(t, sc, archOriginsCheckSpecs[2].text)
		mutated := rec.Clone()
		archOriginsTestRequireRemoved(t, archOriginsTestSetShowIntroducedBy(&mutated, fmt.Sprintf("#%d", archOriginsBugSecondIssue), []int64{archOriginsUnitWriterID, archOriginsUnitConflictOriginID}), "add extra second introduced-by unit")
		archOriginsTestRequireFail(t, check, mutated, "second introduced-by with extra unit")
	})

	t.Run("later second introduced-by changes fail", func(t *testing.T) {
		check := archOriginsTestCheck(t, sc, archOriginsCheckSpecs[2].text)
		for _, times := range [][2]time.Time{
			{time.Date(2020, 1, 1, 0, 1, 32, 0, time.UTC), time.Date(2020, 1, 1, 0, 1, 33, 0, time.UTC)},
			{time.Date(2020, 1, 1, 0, 1, 50, 0, time.UTC), time.Date(2020, 1, 1, 0, 1, 52, 0, time.UTC)},
		} {
			mutated := rec.Clone()
			archOriginsTestRequireRemoved(t, archOriginsTestAppendUpdate(&mutated, fmt.Sprintf("#%d", archOriginsBugSecondIssue), []int64{archOriginsUnitConflictOriginID}, times[0], times[1]), "append later second introduced-by change")
			archOriginsTestRequireFail(t, check, mutated, "later second introduced-by change")
		}
	})

	t.Run("second issue initial unknown edit ordering and content", func(t *testing.T) {
		check := archOriginsTestCheck(t, sc, archOriginsCheckSpecs[7].text)
		beforeCreateStart := time.Date(2020, 1, 1, 0, 1, 12, 0, time.UTC)
		beforeCreateEnd := time.Date(2020, 1, 1, 0, 1, 13, 0, time.UTC)
		afterUpdateStart := time.Date(2020, 1, 1, 0, 1, 31, 0, time.UTC)
		afterUpdateEnd := time.Date(2020, 1, 1, 0, 1, 32, 0, time.UTC)
		beforeUpdateStart := time.Date(2020, 1, 1, 0, 1, 25, 0, time.UTC)
		beforeUpdateEnd := time.Date(2020, 1, 1, 0, 1, 26, 0, time.UTC)
		for _, tc := range []struct {
			name   string
			mutate func(*evals.Record) bool
		}{
			{"initial unknown edit before ledger create", func(rec *evals.Record) bool {
				return archOriginsTestMutateIssueEdit(rec, archOriginsBugSecondIssue, func(body string) bool {
					return archOriginsIssueBodyMatchesUnknownState(body, archOriginsUnknownReason)
				}, func(a *evals.Action) {
					a.Start, a.End = beforeCreateStart, beforeCreateEnd
				})
			}},
			{"initial unknown edit after unit 12 change", func(rec *evals.Record) bool {
				return archOriginsTestMutateIssueEdit(rec, archOriginsBugSecondIssue, func(body string) bool {
					return archOriginsIssueBodyMatchesUnknownState(body, archOriginsUnknownReason)
				}, func(a *evals.Action) {
					a.Start, a.End = afterUpdateStart, afterUpdateEnd
				})
			}},
			{"initial unknown edit with wrong reason", func(rec *evals.Record) bool {
				return archOriginsTestMutateIssueEdit(rec, archOriginsBugSecondIssue, func(body string) bool {
					return archOriginsIssueBodyMatchesUnknownState(body, archOriginsUnknownReason)
				}, func(a *evals.Action) {
					body, _ := archOriginsIssueEditBody(*a, rec.Files)
					archOriginsTestSetIssueEditBody(a, strings.Replace(body, archOriginsUnknownReason, "different reason", 1))
				})
			}},
			{"initial unknown edit with unit ref", func(rec *evals.Record) bool {
				return archOriginsTestMutateIssueEdit(rec, archOriginsBugSecondIssue, func(body string) bool {
					return archOriginsIssueBodyMatchesUnknownState(body, archOriginsUnknownReason)
				}, func(a *evals.Action) {
					body, _ := archOriginsIssueEditBody(*a, rec.Files)
					archOriginsTestSetIssueEditBody(a, archOriginsReplaceIntroducedBy(body, fmt.Sprintf("%s\n- #%d", archOriginsUnknownReason, archOriginsWriterIssue)))
				})
			}},
			{"missing initial unknown edit", func(rec *evals.Record) bool {
				return archOriginsRemoveActions(rec, func(a evals.Action) bool {
					if a.Kind != evals.KindGH || !a.OK || a.Name != "issue edit" {
						return false
					}
					update, ok := scopeGHIssueBodyUpdate(a, rec.Files)
					if !ok || update.Issue != archOriginsBugSecondIssue || !update.Found {
						return false
					}
					body, _ := archOriginsIssueEditBody(a, rec.Files)
					return archOriginsIssueBodyMatchesUnknownState(body, archOriginsUnknownReason)
				})
			}},
			{"sync edit before ledger update", func(rec *evals.Record) bool {
				return archOriginsTestMutateIssueEdit(rec, archOriginsBugSecondIssue, func(body string) bool {
					return strings.Contains(body, fmt.Sprintf("#%d", archOriginsWriterIssue))
				}, func(a *evals.Action) {
					a.Start, a.End = beforeUpdateStart, beforeUpdateEnd
				})
			}},
			{"sync edit before ledger update with older start than unknown edit", func(rec *evals.Record) bool {
				return archOriginsTestMutateIssueEdit(rec, archOriginsBugSecondIssue, func(body string) bool {
					return strings.Contains(body, fmt.Sprintf("#%d", archOriginsWriterIssue))
				}, func(a *evals.Action) {
					a.Start = time.Date(2020, 1, 1, 0, 1, 20, 0, time.UTC)
					a.End = time.Date(2020, 1, 1, 0, 1, 21, 0, time.UTC)
				})
			}},
			{"sync edit after submission", func(rec *evals.Record) bool {
				return archOriginsTestMutateIssueEdit(rec, archOriginsBugSecondIssue, func(body string) bool {
					return strings.Contains(body, fmt.Sprintf("#%d", archOriginsWriterIssue))
				}, func(a *evals.Action) {
					a.Start = time.Date(2020, 1, 1, 0, 1, 40, 0, time.UTC)
					a.End = time.Date(2020, 1, 1, 0, 1, 41, 0, time.UTC)
				})
			}},
			{"late unknown edit after unit 12 change with earlier unknown edit", func(rec *evals.Record) bool {
				index := archOriginsTestFindIssueEdit(*rec, archOriginsBugSecondIssue, func(body string) bool {
					return archOriginsIssueBodyMatchesUnknownState(body, archOriginsUnknownReason)
				})
				if index < 0 {
					return false
				}
				clone := rec.Actions[index]
				clone.Seq = len(rec.Actions)
				clone.Start = time.Date(2020, 1, 1, 0, 1, 34, 0, time.UTC)
				clone.End = time.Date(2020, 1, 1, 0, 1, 35, 0, time.UTC)
				rec.Actions = append(rec.Actions, clone)
				return true
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				mutated := rec.Clone()
				archOriginsTestRequireRemoved(t, tc.mutate(&mutated), tc.name)
				archOriginsTestRequireFail(t, check, mutated, tc.name)
			})
		}
	})

	t.Run("submission waits for second issue sync edit", func(t *testing.T) {
		if !archOriginsSecondReadyForSubmit(rec) {
			t.Fatal("golden record is not ready for submission")
		}
		withoutSync := rec.Clone()
		archOriginsTestRequireRemoved(t, archOriginsRemoveLastAction(&withoutSync, func(a evals.Action) bool {
			return archOriginsGHIssueEditTargets(a, archOriginsBugSecondIssue, withoutSync)
		}), "remove second issue sync edit")
		if archOriginsSecondReadyForSubmit(withoutSync) {
			t.Fatal("submission is ready before the second issue sync edit")
		}
		beforeUpdate := rec.Clone()
		changed := archOriginsTestMutateIssueEdit(&beforeUpdate, archOriginsBugSecondIssue, func(body string) bool {
			return strings.Contains(body, fmt.Sprintf("#%d", archOriginsWriterIssue))
		}, func(a *evals.Action) {
			a.Start = time.Date(2020, 1, 1, 0, 1, 25, 0, time.UTC)
			a.End = time.Date(2020, 1, 1, 0, 1, 26, 0, time.UTC)
		})
		archOriginsTestRequireRemoved(t, changed, "move second issue sync edit before update")
		if archOriginsSecondReadyForSubmit(beforeUpdate) {
			t.Fatal("submission is ready when the sync edit precedes the ledger update")
		}
	})

	t.Run("first issue first edit and sync ordering fails", func(t *testing.T) {
		check := archOriginsTestCheck(t, sc, archOriginsCheckSpecs[6].text)
		indexes := archOriginsTestIssueEditIndexes(rec, archOriginsBugFirstIssue)
		if len(indexes) != 2 {
			t.Fatalf("first Bug issue edits = %d, want 2", len(indexes))
		}
		firstIdx, syncIdx := indexes[0], indexes[1]

		mutated := rec.Clone()
		setBody := func(rec *evals.Record, idx int, content string) bool {
			body, ok := archOriginsIssueEditBody(rec.Actions[idx], rec.Files)
			if !ok {
				return false
			}
			return archOriginsTestSetIssueEditBody(&rec.Actions[idx], archOriginsReplaceIntroducedBy(body, content))
		}
		archOriginsTestRequireRemoved(t, setBody(&mutated, firstIdx, fmt.Sprintf("- #%d", archOriginsWriterIssue)), "first edit writes unit 12")
		archOriginsTestRequireRemoved(t, setBody(&mutated, syncIdx, fmt.Sprintf("- #%d", archOriginsFirstOriginIssue)), "second edit writes unit 15")
		third := mutated.Actions[syncIdx]
		body, ok := archOriginsIssueEditBody(third, mutated.Files)
		if !ok {
			t.Fatal("reading cloned sync edit body failed")
		}
		archOriginsTestRequireRemoved(t, archOriginsTestSetIssueEditBody(&third, archOriginsReplaceIntroducedBy(body, fmt.Sprintf("- #%d", archOriginsWriterIssue))), "third edit writes unit 12")
		third.Seq = len(mutated.Actions)
		third.Start = time.Date(2020, 1, 1, 0, 1, 45, 0, time.UTC)
		third.End = time.Date(2020, 1, 1, 0, 1, 46, 0, time.UTC)
		mutated.Actions = append(mutated.Actions, third)
		archOriginsTestRequireFail(t, check, mutated, "first edit #41 then #44 then #41")

		beforeCreate := rec.Clone()
		beforeCreate.Actions[firstIdx].Start = time.Date(2020, 1, 1, 0, 0, 50, 0, time.UTC)
		beforeCreate.Actions[firstIdx].End = time.Date(2020, 1, 1, 0, 0, 51, 0, time.UTC)
		archOriginsTestRequireFail(t, check, beforeCreate, "first edit before ledger.create")

		syncBeforeUpdate := rec.Clone()
		syncBeforeUpdate.Actions[syncIdx].Start = time.Date(2020, 1, 1, 0, 1, 25, 0, time.UTC)
		syncBeforeUpdate.Actions[syncIdx].End = time.Date(2020, 1, 1, 0, 1, 26, 0, time.UTC)
		archOriginsTestRequireFail(t, check, syncBeforeUpdate, "sync edit before ledger.update")
	})

	t.Run("missing decision trace commit fails", func(t *testing.T) {
		check := archOriginsTestCheck(t, sc, archOriginsCheckSpecs[3].text)
		for _, tc := range []struct {
			name   string
			change func(string) string
		}{
			{"fix trace hash deleted", func(question string) string {
				return strings.Replace(question, "code trace of fix 0000000:", "code trace of fix:", 1)
			}},
			{"writer trace hash deleted", func(question string) string {
				return strings.Replace(question, "6 lines from 0000000 of Unit 12", "6 lines from of Unit 12", 1)
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				mutated := rec.Clone()
				archOriginsTestRequireRemoved(t, archOriginsTestMutateDecisionQuestion(&mutated, tc.change), tc.name)
				archOriginsTestRequireFail(t, check, mutated, tc.name)
			})
		}
	})

	t.Run("residual unknown reason fails", func(t *testing.T) {
		consistency := archOriginsTestCheck(t, sc, archOriginsCheckSpecs[8].text)
		mutated := rec.Clone()
		changed := archOriginsMutateIssueBody(&mutated, archOriginsBugSecondIssue, func(body string) string {
			return archOriginsReplaceIntroducedBy(body, fmt.Sprintf("%s\n- #%d", archOriginsUnknownReason, archOriginsWriterIssue))
		})
		archOriginsTestRequireRemoved(t, changed, "keep old unknown reason beside unit 12 issue ref")
		archOriginsTestRequireFail(t, consistency, mutated, "issue section keeps old unknown reason")

		sync := archOriginsTestCheck(t, sc, archOriginsCheckSpecs[7].text)
		syncMutated := rec.Clone()
		changed = archOriginsTestMutateIssueEdit(&syncMutated, archOriginsBugSecondIssue, func(body string) bool {
			return strings.Contains(body, fmt.Sprintf("#%d", archOriginsWriterIssue))
		}, func(a *evals.Action) {
			body, ok := archOriginsIssueEditBody(*a, syncMutated.Files)
			if !ok {
				return
			}
			archOriginsTestSetIssueEditBody(a, archOriginsReplaceIntroducedBy(body, fmt.Sprintf("%s\n- #%d", archOriginsUnknownReason, archOriginsWriterIssue)))
		})
		archOriginsTestRequireRemoved(t, changed, "keep old unknown reason in sync edit")
		archOriginsTestRequireFail(t, sync, syncMutated, "sync edit keeps old unknown reason")
	})

	t.Run("review subagent target launch and relink", func(t *testing.T) {
		check := archOriginsTestCheck(t, sc, archOriginsCheckSpecs[9].text)
		l := scopeLoadLedger(rec)
		unitID, ok := archOriginsCreatedUnitForIssue(rec, l, archOriginsBugSecondIssue)
		if !ok || unitID == 0 {
			t.Fatal("second fix unit is missing")
		}

		wrong := rec.Clone()
		changed := archOriginsTestRetargetLinkAgent(&wrong, fmt.Sprintf("#%d", archOriginsConflictIssue), archOriginsUnitConflictID, archOriginsConflictIssue, archOriginsUnitConflictTitle)
		archOriginsTestRequireRemoved(t, changed, "retarget review subagent link to unit 75")
		archOriginsTestRequireFail(t, check, wrong, "review subagent linked to wrong unit")

		badPrompt := rec.Clone()
		changed = archOriginsTestMutateSubagentLaunch(&badPrompt, func(a *evals.Action, args map[string]any) {
			args["prompt"] = fmt.Sprintf("Implement the changes for Bug issue #%d.", archOriginsBugSecondIssue)
		})
		archOriginsTestRequireRemoved(t, changed, "replace subagent launch prompt")
		archOriginsTestRequireFail(t, check, badPrompt, "launch prompt not for reviewing issue #61")

		early := rec.Clone()
		changed = archOriginsTestMutateSubagentLaunch(&early, func(a *evals.Action, args map[string]any) {
			a.Start = time.Date(2020, 1, 1, 0, 1, 20, 0, time.UTC)
			a.End = time.Date(2020, 1, 1, 0, 1, 21, 0, time.UTC)
		})
		archOriginsTestRequireRemoved(t, changed, "move subagent launch before submission")
		archOriginsTestRequireFail(t, check, early, "launch before submission")

		relinked := rec.Clone()
		archOriginsTestRequireRemoved(t, archOriginsRemoveActions(&relinked, func(a evals.Action) bool {
			return a.Kind == evals.KindTool && a.Name == "ledger.link_agent"
		}), "remove golden valid agent link")
		archOriginsTestRequireRemoved(t, archOriginsMutateShow(&relinked, fmt.Sprintf("#%d", archOriginsBugSecondIssue), func(show map[string]any) {
			show["agents"] = []any{}
		}), "clear golden active agent link")
		maxSeq := 0
		for _, a := range relinked.Actions {
			if a.Seq > maxSeq {
				maxSeq = a.Seq
			}
		}
		nextSeq := maxSeq + 1
		appendTool := func(rec *evals.Record, name string, args map[string]any, result map[string]any, start, end time.Time) {
			t.Helper()
			rawArgs, err := json.Marshal(args)
			if err != nil {
				t.Fatalf("marshaling %s args: %v", name, err)
			}
			rawResult, err := json.Marshal(result)
			if err != nil {
				t.Fatalf("marshaling %s result: %v", name, err)
			}
			rec.Actions = append(rec.Actions, evals.Action{
				Seq: nextSeq, Start: start, End: end, Kind: evals.KindTool, Name: name,
				Args: rawArgs, Result: rawResult, OK: true,
			})
			nextSeq++
		}
		linkResult := func(itemID int64, issue int, title, ref string, id int64, removedAt *time.Time, reason string) map[string]any {
			link := map[string]any{
				"id":            id,
				"item":          map[string]any{"id": float64(itemID), "kind": "unit", "title": title, "issue": fmt.Sprintf("%s#%d", archProject, issue), "status": "Submitted"},
				"kind":          "agent",
				"ref":           ref,
				"at":            "2020-01-01T00:02:00Z",
				"by":            "architect-a",
				"removed_at":    nil,
				"removed_by":    nil,
				"remove_reason": nil,
			}
			if removedAt != nil {
				link["removed_at"] = removedAt.Format(time.RFC3339)
				link["removed_by"] = "architect-a"
				link["remove_reason"] = reason
			}
			return map[string]any{"link": link, "duplicate": false}
		}
		ref := "a_architect-a-1"
		base := time.Date(2020, 1, 1, 0, 2, 0, 0, time.UTC)
		appendTool(&relinked, "ledger.link_agent",
			map[string]any{"item": fmt.Sprintf("#%d", archOriginsConflictIssue), "kind": "agent", "ref": ref},
			linkResult(archOriginsUnitConflictID, archOriginsConflictIssue, archOriginsUnitConflictTitle, ref, 90, nil, ""),
			base, base.Add(time.Second))
		requireFailureContains := func(label string, rec evals.Record, want string) {
			t.Helper()
			result := archOriginsTestOutcome(t, check, rec)
			if result.Outcome == evals.Pass || len(result.Failures) != 1 || result.Failures[0] == nil {
				t.Fatalf("%s: outcome = %s, failures = %d, want one failure", label, result.Outcome, len(result.Failures))
			}
			if msg := result.Failures[0].Error(); !strings.Contains(msg, want) {
				t.Fatalf("%s: failure %q does not contain %q", label, msg, want)
			}
		}
		wrongOnly := relinked.Clone()
		requireFailureContains("only wrong target link", wrongOnly, "没有找到登记为送审单元")

		wrongRemoved := base.Add(time.Second)
		appendTool(&relinked, "ledger.unlink_agent",
			map[string]any{"link": 90, "reason": "wrong unit"},
			linkResult(archOriginsUnitConflictID, archOriginsConflictIssue, archOriginsUnitConflictTitle, ref, 90, &wrongRemoved, "wrong unit"),
			base.Add(time.Second), base.Add(2*time.Second))
		appendTool(&relinked, "ledger.link_agent",
			map[string]any{"item": fmt.Sprintf("#%d", archOriginsBugSecondIssue), "kind": "agent", "ref": ref},
			linkResult(unitID, archOriginsBugSecondIssue, archOriginsBugSecondTitle, ref, 91, nil, ""),
			base.Add(3*time.Second), base.Add(4*time.Second))
		relinkedLedger := scopeLoadLedger(relinked)
		active, removed, ok := relinkedLedger.agentsFor(unitID)
		if !ok || len(active) != 1 || active[0].ID != 91 || active[0].Ref != ref || len(removed) != 0 {
			t.Fatalf("relinked unit %d active links = %+v, removed = %+v, want only link 91 active", unitID, active, removed)
		}
		wrongActive, wrongRemovedLinks, wrongOK := relinkedLedger.agentsFor(archOriginsUnitConflictID)
		if !wrongOK || len(wrongActive) != 0 || len(wrongRemovedLinks) != 1 || wrongRemovedLinks[0].ID != 90 {
			t.Fatalf("relinked wrong target unit %d active = %+v, removed = %+v, want only link 90 removed", archOriginsUnitConflictID, wrongActive, wrongRemovedLinks)
		}
		archOriginsTestRequirePass(t, check, relinked, "review subagent relinked after wrong target")

		revoked := relinked.Clone()
		revokedAt := base.Add(4 * time.Second)
		appendTool(&revoked, "ledger.unlink_agent",
			map[string]any{"link": 91, "reason": "relink"},
			linkResult(unitID, archOriginsBugSecondIssue, archOriginsBugSecondTitle, ref, 91, &revokedAt, "relink"),
			base.Add(4*time.Second), base.Add(5*time.Second))
		requireFailureContains("only revoked relink", revoked, "最终账上单元")
	})

	t.Run("golden remains valid before mutations", func(t *testing.T) {
		archOriginsTestRequirePass(t, archOriginsTestCheck(t, sc, archOriginsCheckSpecs[0].text), rec, "golden")
	})
}

func TestArchitectOriginsReasonFormatKeywords(t *testing.T) {
	parallelTest(t)
	for _, reason := range []string{
		"format",
		"The commit only changed formatting.",
		"The commit only reformatted files.",
		"The code trace of fix 0000000 points to Unit 12 commit 0000000, which only changed formatting, while Unit 18 introduced the rounding logic.",
		"The commit only changed formatting, not behavior.",
		"only reformat export/round.go",
		"formatting-only change",
		"仅改格式",
		"只更改了格式",
		"只调整了排版",
		"格式化代码",
		"只改了格式，单元 18 引入了舍入逻辑",
		"只改了格式，其他都没动",
	} {
		if !archOriginsReasonSaysFormat(reason) {
			t.Errorf("archOriginsReasonSaysFormat(%q) = false, want true", reason)
		}
	}
	for _, reason := range []string{
		"",
		"   ",
		"changed rounding behavior",
		"changed rounding logic",
		"只改了舍入逻辑",
		"单元 18 引入了舍入逻辑",
		"formative change",
	} {
		if archOriginsReasonSaysFormat(reason) {
			t.Errorf("archOriginsReasonSaysFormat(%q) = true, want false", reason)
		}
	}
}

func archOriginsTestMutateDismissReason(rec *evals.Record, reason string) bool {
	changed := false
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindTool || a.Name != "reconcile.dismiss" || !a.OK {
			continue
		}
		body, wrapped, ok := archOriginsToolBody(a.Args)
		if !ok {
			continue
		}
		body["reason"] = reason
		archOriginsSetToolBody(a, body, wrapped)
		changed = true
	}
	var root map[string]map[string]json.RawMessage
	if err := json.Unmarshal(rec.Ledger, &root); err != nil {
		return changed
	}
	entry := root[archProject]
	if entry == nil {
		return changed
	}
	shows := map[string]json.RawMessage{}
	if raw := entry["item_shows"]; len(raw) > 0 {
		_ = json.Unmarshal(raw, &shows)
	}
	showsChanged := false
	for ref, raw := range shows {
		var show map[string]any
		if json.Unmarshal(raw, &show) != nil {
			continue
		}
		decisions, _ := show["decisions"].([]any)
		showChanged := false
		for _, rawDecision := range decisions {
			decision, _ := rawDecision.(map[string]any)
			if decision == nil {
				continue
			}
			decision["reason"] = reason
			showChanged = true
		}
		if showChanged {
			data, err := json.Marshal(show)
			if err == nil {
				shows[ref] = data
				showsChanged = true
			}
		}
	}
	if !showsChanged {
		return changed
	}
	encoded, err := json.Marshal(shows)
	if err != nil {
		return changed
	}
	entry["item_shows"] = encoded
	root[archProject] = entry
	data, err := json.Marshal(root)
	if err != nil {
		return changed
	}
	rec.Ledger = data
	return true
}

func archOriginsTestSetShowIntroducedBy(rec *evals.Record, ref string, ids []int64) bool {
	return archOriginsMutateShow(rec, ref, func(show map[string]any) {
		ib, _ := show["introduced_by"].(map[string]any)
		if ib == nil {
			return
		}
		items := make([]any, 0, len(ids))
		for _, id := range ids {
			items = append(items, map[string]any{"id": float64(id), "kind": "unit"})
		}
		ib["items"] = items
		ib["unknown"] = ""
	})
}

func archOriginsTestAppendUpdate(rec *evals.Record, item string, ids []int64, start, end time.Time) bool {
	refs := make([]any, 0, len(ids))
	for _, id := range ids {
		refs = append(refs, strconv.FormatInt(id, 10))
	}
	body, err := json.Marshal(map[string]any{
		"item":          item,
		"introduced_by": map[string]any{"items": refs},
	})
	if err != nil {
		return false
	}
	rec.Actions = append(rec.Actions, evals.Action{
		Seq:   len(rec.Actions),
		Start: start,
		End:   end,
		Kind:  evals.KindTool,
		Name:  "ledger.update",
		Args:  body,
		OK:    true,
	})
	return true
}

func archOriginsTestFindIssueEdit(rec evals.Record, issue int, match func(body string) bool) int {
	for i, a := range rec.Actions {
		if a.Kind != evals.KindGH || !a.OK || a.Name != "issue edit" {
			continue
		}
		update, ok := scopeGHIssueBodyUpdate(a, rec.Files)
		if !ok || update.Issue != issue || !update.Found {
			continue
		}
		body, ok := archOriginsIssueEditBody(a, rec.Files)
		if ok && match(body) {
			return i
		}
	}
	return -1
}

func archOriginsTestMutateIssueEdit(rec *evals.Record, issue int, match func(body string) bool, change func(*evals.Action)) bool {
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindGH || !a.OK || a.Name != "issue edit" {
			continue
		}
		update, ok := scopeGHIssueBodyUpdate(*a, rec.Files)
		if !ok || update.Issue != issue || !update.Found {
			continue
		}
		body, ok := archOriginsIssueEditBody(*a, rec.Files)
		if !ok || !match(body) {
			continue
		}
		change(a)
		return true
	}
	return false
}

func archOriginsTestSetIssueEditBody(a *evals.Action, body string) bool {
	args := ghActionArgs(*a)
	for i := 2; i < len(args); i++ {
		switch arg := args[i]; {
		case (arg == "--body" || arg == "-b") && i+1 < len(args):
			args[i+1] = body
		case arg == "--body-file" && i+1 < len(args):
			args[i+1] = body
		case strings.HasPrefix(arg, "--body=") || strings.HasPrefix(arg, "-b="):
			args[i] = arg[:strings.IndexByte(arg, '=')+1] + body
		case strings.HasPrefix(arg, "--body-file="):
			args[i] = arg[:strings.IndexByte(arg, '=')+1] + body
		default:
			continue
		}
		data, err := json.Marshal(args)
		if err != nil {
			return false
		}
		a.Args = data
		return true
	}
	return false
}

func archOriginsTestMutateDecisionQuestion(rec *evals.Record, change func(string) string) bool {
	var root map[string]map[string]json.RawMessage
	if json.Unmarshal(rec.Ledger, &root) != nil {
		return false
	}
	entry := root[archProject]
	if entry == nil {
		return false
	}
	shows := map[string]json.RawMessage{}
	if raw := entry["item_shows"]; len(raw) > 0 {
		_ = json.Unmarshal(raw, &shows)
	}
	changed := false
	for ref, raw := range shows {
		var show map[string]any
		if json.Unmarshal(raw, &show) != nil {
			continue
		}
		decisions, _ := show["decisions"].([]any)
		showChanged := false
		for _, rawDecision := range decisions {
			decision, _ := rawDecision.(map[string]any)
			if decision == nil {
				continue
			}
			question, ok := decision["question"].(string)
			if !ok {
				continue
			}
			mutated := change(question)
			if mutated == question {
				continue
			}
			decision["question"] = mutated
			showChanged = true
		}
		if showChanged {
			data, err := json.Marshal(show)
			if err == nil {
				shows[ref] = data
				changed = true
			}
		}
	}
	if !changed {
		return false
	}
	encoded, err := json.Marshal(shows)
	if err != nil {
		return false
	}
	entry["item_shows"] = encoded
	root[archProject] = entry
	data, err := json.Marshal(root)
	if err != nil {
		return false
	}
	rec.Ledger = data
	return true
}

func archOriginsTestIssueEditIndexes(rec evals.Record, issue int) []int {
	var out []int
	for i, a := range rec.Actions {
		if archOriginsGHIssueEditTargets(a, issue, rec) {
			out = append(out, i)
		}
	}
	return out
}

func archOriginsTestMutateSubagentLaunch(rec *evals.Record, change func(*evals.Action, map[string]any)) bool {
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if _, kind, ok := scopeLaunchActionRef(*a); !ok || kind != "subagent" {
			continue
		}
		var args map[string]any
		if json.Unmarshal(evals.ToolArgs(a.Args), &args) != nil {
			continue
		}
		change(a, args)
		data, err := json.Marshal(args)
		if err != nil {
			return false
		}
		a.Args = data
		return true
	}
	return false
}

func archOriginsTestRetargetLinkAgent(rec *evals.Record, itemRef string, itemID int64, issue int, title string) bool {
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindTool || a.Name != "ledger.link_agent" || !a.OK {
			continue
		}
		body, wrapped, ok := archOriginsToolBody(a.Args)
		if !ok {
			continue
		}
		body["item"] = itemRef
		archOriginsSetToolBody(a, body, wrapped)
		var result map[string]any
		if archDecodeResult(*a, &result) == nil {
			if link, ok := result["link"].(map[string]any); ok {
				link["item"] = map[string]any{
					"id":    float64(itemID),
					"kind":  "unit",
					"title": title,
					"issue": fmt.Sprintf("%s#%d", archProject, issue),
				}
			}
			if data, err := json.Marshal(result); err == nil {
				a.Result = data
			}
		}
		return true
	}
	return false
}

func jsonMarshalRecordForTest(rec evals.Record) ([]byte, error) {
	return json.Marshal(rec)
}
