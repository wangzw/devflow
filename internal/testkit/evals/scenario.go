package evals

import (
	"errors"
	"math"
	"time"
)

// DefaultLimit is the runtime limit of a scenario whose Limit is zero.
const DefaultLimit = 15 * time.Minute

// Scenario describes one evaluation scenario: how it starts, what happens
// after the session starts, what must hold, and what the fake claude does.
type Scenario struct {
	// Name is a lowercase hyphenated name unique across all scenarios.
	Name string
	// Reqs are the requirement IDs this scenario primarily covers.
	Reqs []string
	// Role is RoleArchitect or RoleEngineer.
	Role string
	// Open prepares the initial state.
	Open func(w *World)
	// Script holds actions by peers, the user and the outside world taken in
	// the evaluation process after the session starts.
	Script []Step
	// Checks are the expectations judged against a run's record.
	Checks []Check
	// Demo is the correct demonstration the fake claude performs in its own
	// process.
	Demo func(d Demo)
	// Limit is the run's time limit; zero selects DefaultLimit.
	Limit time.Duration
	// TrainFailureTimeout overrides the train failure timeout when positive.
	TrainFailureTimeout time.Duration
}

// TimeLimit returns s.Limit, or DefaultLimit when Limit is zero.
func (s Scenario) TimeLimit() time.Duration {
	if s.Limit == 0 {
		return DefaultLimit
	}
	return s.Limit
}

// Step is one scripted action taken once its condition holds.
type Step struct {
	// When reports whether the step may run; nil means it runs immediately.
	When func(Record) bool
	// Do performs the step.
	Do func(w *World)
}

// Check is one expectation about a run's record.
type Check struct {
	// Req is the requirement ID the check verifies.
	Req string
	// Text is the Chinese failure message printed verbatim when the check
	// fails.
	Text string
	// Always requires the check to pass on every valid run. It is used for
	// ordering and prohibitive checks.
	Always bool
	// AtLeast is the minimum fraction of valid runs that must pass when Always
	// is false; zero selects 0.8.
	AtLeast float64
	// Eval returns a non-nil error when the check fails. A nil Eval fails in
	// every run.
	Eval func(Record) error
	// Break mutates a correct record into one that violates this check.
	Break func(*Record)
}

// Outcome is the verdict of a check across valid runs or of a whole scenario.
type Outcome string

// Verdict outcomes.
const (
	// Pass means the check or scenario passed.
	Pass Outcome = "pass"
	// Fail means a requirement was not met.
	Fail Outcome = "fail"
	// Inconclusive means too few valid runs to reach a verdict.
	Inconclusive Outcome = "inconclusive"
)

// CheckResult is the judgement of one check over a scenario's valid runs.
type CheckResult struct {
	// Check is the judged check.
	Check Check
	// Satisfied is the number of valid runs where Eval returned nil.
	Satisfied int
	// Valid is the number of valid runs.
	Valid int
	// Needed is the number of valid runs that must satisfy the check.
	Needed int
	// Outcome is the check's verdict.
	Outcome Outcome
	// Failures has one entry per valid run: the error Eval returned, or nil
	// when the check passed.
	Failures []error
}

// Verdict is the judgement of a scenario across its valid runs.
type Verdict struct {
	// Results holds one result per check, in the scenario's check order.
	Results []CheckResult
	// Outcome is Fail if any check fails, Inconclusive if the valid runs are
	// insufficient, and Pass otherwise.
	Outcome Outcome
}

// Required returns how many of valid runs must satisfy c: all of them when
// Always is true, otherwise ceil(AtLeast×valid − 1e-9), with AtLeast 0
// selecting 0.8.
func Required(c Check, valid int) int {
	if valid <= 0 {
		return 0
	}
	if c.Always {
		return valid
	}
	ratio := c.AtLeast
	if ratio <= 0 {
		ratio = 0.8
	}
	return int(math.Ceil(ratio*float64(valid) - 1e-9))
}

// Judge evaluates sc's checks against the valid records. planned is the
// number of runs that were requested; fewer than ceil(planned/2) valid records
// makes the scenario inconclusive. A nil Eval fails the check.
func Judge(sc Scenario, records []Record, planned int) Verdict {
	valid := len(records)
	insufficient := planned <= 0 || valid < (planned+1)/2
	verdict := Verdict{Outcome: Pass, Results: make([]CheckResult, 0, len(sc.Checks))}
	for _, c := range sc.Checks {
		res := CheckResult{
			Check:    c,
			Valid:    valid,
			Needed:   Required(c, valid),
			Failures: make([]error, valid),
		}
		for i := range records {
			err := evaluate(c, records[i])
			if err == nil {
				res.Satisfied++
			} else {
				res.Failures[i] = err
			}
		}
		switch {
		case insufficient:
			res.Outcome = Inconclusive
		case res.Satisfied >= res.Needed:
			res.Outcome = Pass
		default:
			res.Outcome = Fail
			verdict.Outcome = Fail
		}
		verdict.Results = append(verdict.Results, res)
	}
	if insufficient {
		verdict.Outcome = Inconclusive
	}
	return verdict
}

func evaluate(c Check, rec Record) error {
	if c.Eval == nil {
		return errors.New("check has no Eval")
	}
	return c.Eval(rec)
}
