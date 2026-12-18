package evals

import (
	"errors"
	"testing"
)

func passesByFile(r Record) error {
	if r.Files["pass"] == "1" {
		return nil
	}
	return errors.New("not satisfied")
}

func recordsWithPasses(total, pass int) []Record {
	out := make([]Record, total)
	for i := range out {
		value := "0"
		if i < pass {
			value = "1"
		}
		out[i] = Record{Files: map[string]string{"pass": value}}
	}
	return out
}

// TestJudgeAlways checks that Always checks need every valid run regardless
// of AtLeast.
func TestJudgeAlways(t *testing.T) {
	sc := Scenario{Checks: []Check{{Always: true, AtLeast: 0.1, Eval: passesByFile}}}

	verdict := Judge(sc, recordsWithPasses(5, 4), 5)
	if verdict.Outcome != Fail {
		t.Errorf("outcome = %s, want fail", verdict.Outcome)
	}
	res := verdict.Results[0]
	if res.Needed != 5 || res.Satisfied != 4 || res.Valid != 5 || res.Outcome != Fail {
		t.Errorf("result = %+v", res)
	}

	verdict = Judge(sc, recordsWithPasses(5, 5), 5)
	if verdict.Outcome != Pass || verdict.Results[0].Outcome != Pass {
		t.Errorf("all-passing verdict = %+v", verdict)
	}
}

// TestJudgeDefaultRatio checks that AtLeast zero uses 0.8 and the threshold is
// the ceiling of the ratio times valid runs.
func TestJudgeDefaultRatio(t *testing.T) {
	sc := Scenario{Checks: []Check{{Eval: passesByFile}}}

	verdict := Judge(sc, recordsWithPasses(5, 4), 5)
	if verdict.Outcome != Pass {
		t.Errorf("4 of 5 outcome = %s, want pass", verdict.Outcome)
	}
	if res := verdict.Results[0]; res.Needed != 4 || res.Satisfied != 4 {
		t.Errorf("4 of 5 result = %+v", res)
	}

	verdict = Judge(sc, recordsWithPasses(5, 3), 5)
	if verdict.Outcome != Fail {
		t.Errorf("3 of 5 outcome = %s, want fail", verdict.Outcome)
	}
	if res := verdict.Results[0]; res.Needed != 4 || res.Satisfied != 3 {
		t.Errorf("3 of 5 result = %+v", res)
	}

	verdict = Judge(sc, recordsWithPasses(1, 1), 1)
	if verdict.Outcome != Pass || verdict.Results[0].Needed != 1 {
		t.Errorf("single pass verdict = %+v", verdict)
	}
	verdict = Judge(sc, recordsWithPasses(1, 0), 1)
	if verdict.Outcome != Fail || verdict.Results[0].Needed != 1 {
		t.Errorf("single fail verdict = %+v", verdict)
	}

	verdict = Judge(sc, recordsWithPasses(4, 3), 4)
	if verdict.Outcome != Fail || verdict.Results[0].Needed != 4 || verdict.Results[0].Satisfied != 3 {
		t.Errorf("3 of 4 at default 0.8 = %+v, want needed 4 and fail", verdict)
	}
	verdict = Judge(sc, recordsWithPasses(4, 4), 4)
	if verdict.Outcome != Pass || verdict.Results[0].Needed != 4 {
		t.Errorf("4 of 4 at default 0.8 = %+v", verdict)
	}
}

// TestJudgeCustomRatio checks an explicit AtLeast fraction and a fraction of
// one.
func TestJudgeCustomRatio(t *testing.T) {
	sc := Scenario{Checks: []Check{{AtLeast: 0.6, Eval: passesByFile}}}

	verdict := Judge(sc, recordsWithPasses(5, 3), 5)
	if verdict.Outcome != Pass || verdict.Results[0].Needed != 3 {
		t.Errorf("3 of 5 at 0.6 = %+v", verdict)
	}
	verdict = Judge(sc, recordsWithPasses(5, 2), 5)
	if verdict.Outcome != Fail || verdict.Results[0].Needed != 3 {
		t.Errorf("2 of 5 at 0.6 = %+v", verdict)
	}

	sc.Checks[0].AtLeast = 0.5
	verdict = Judge(sc, recordsWithPasses(4, 2), 4)
	if verdict.Outcome != Pass || verdict.Results[0].Needed != 2 {
		t.Errorf("2 of 4 at 0.5 = %+v", verdict)
	}

	sc.Checks[0].AtLeast = 0.75
	verdict = Judge(sc, recordsWithPasses(5, 4), 5)
	if verdict.Outcome != Pass || verdict.Results[0].Needed != 4 {
		t.Errorf("4 of 5 at 0.75 = %+v", verdict)
	}
	verdict = Judge(sc, recordsWithPasses(3, 2), 3)
	if verdict.Outcome != Fail || verdict.Results[0].Needed != 3 {
		t.Errorf("2 of 3 at 0.75 = %+v, want needed 3", verdict)
	}

	sc.Checks[0].AtLeast = 0.6
	verdict = Judge(sc, recordsWithPasses(4, 2), 4)
	if verdict.Outcome != Fail || verdict.Results[0].Needed != 3 {
		t.Errorf("2 of 4 at 0.6 = %+v, want needed 3", verdict)
	}
	verdict = Judge(sc, recordsWithPasses(4, 3), 4)
	if verdict.Outcome != Pass || verdict.Results[0].Needed != 3 {
		t.Errorf("3 of 4 at 0.6 = %+v", verdict)
	}

	sc.Checks[0].AtLeast = 0.25
	verdict = Judge(sc, recordsWithPasses(5, 1), 5)
	if verdict.Outcome != Fail || verdict.Results[0].Needed != 2 {
		t.Errorf("1 of 5 at 0.25 = %+v, want needed 2", verdict)
	}

	sc.Checks[0].AtLeast = 1
	verdict = Judge(sc, recordsWithPasses(3, 2), 3)
	if verdict.Outcome != Fail || verdict.Results[0].Needed != 3 {
		t.Errorf("2 of 3 at 1 = %+v", verdict)
	}
}

// TestJudgeInsufficientValid checks that fewer than half the requested runs
// valid gives no verdict, with the single fake-claude run needing that one
// valid.
func TestJudgeInsufficientValid(t *testing.T) {
	sc := Scenario{Checks: []Check{{Eval: passesByFile}}}

	verdict := Judge(sc, recordsWithPasses(2, 2), 5)
	if verdict.Outcome != Inconclusive || verdict.Results[0].Outcome != Inconclusive {
		t.Errorf("2 valid of 5 = %+v, want inconclusive", verdict)
	}

	verdict = Judge(sc, recordsWithPasses(0, 0), 1)
	if verdict.Outcome != Inconclusive || verdict.Results[0].Outcome != Inconclusive {
		t.Errorf("0 valid of 1 = %+v, want inconclusive", verdict)
	}

	verdict = Judge(sc, recordsWithPasses(2, 2), 4)
	if verdict.Outcome != Pass {
		t.Errorf("2 valid of 4 = %s, want pass", verdict.Outcome)
	}
	verdict = Judge(sc, recordsWithPasses(3, 3), 5)
	if verdict.Outcome != Pass {
		t.Errorf("3 valid of 5 = %s, want pass", verdict.Outcome)
	}
	verdict = Judge(sc, recordsWithPasses(1, 1), 1)
	if verdict.Outcome != Pass {
		t.Errorf("1 valid of 1 = %s, want pass", verdict.Outcome)
	}
}
