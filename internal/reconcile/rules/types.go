package rules

import (
	"time"

	"github.com/wangzw/devflow/internal/ledger"
)

// Role is a party a rule addresses.
type Role string

// Roles a rule can address.
const (
	RoleOwner    Role = "owner"
	RoleAssignee Role = "assignee"
)

// Derived names a rule can use besides ledger event names.
const (
	DependencyWaiting    = "dependency-waiting"
	DependenciesMet      = "dependencies-met"
	BoardDependenciesMet = "board-dependencies-met"
	ChildrenEnded        = "children-ended"
	UnitDispatched       = "unit-dispatched"
	TargetCIStarted      = "target-ci-started"
	TargetCIFinished     = "target-ci-finished"
	TargetCIFailed       = "target-ci-failed"
	TargetCIRecovered    = "target-ci-recovered"
)

// Size limit names a limits rule can use.
const (
	LimitPlanWorkItems      = "plan-work-items"
	LimitPlanCodeLines      = "plan-code-lines"
	LimitSubmittedCodeLines = "submitted-code-lines"
)

// StateNone matches an issue with no status label.
const StateNone = "none"

// Advisory check names an advisories rule can use.
const (
	AdvisoryParallelism        = "parallelism"
	AdvisorySharedPrerequisite = "shared-prerequisite"
	AdvisoryTaskCloseout       = "task-closeout"
	AdvisoryDependencyChain    = "dependency-chain"
	AdvisorySizeDrift          = "size-drift"
)

// Limit is the time limit of a within rule. Either Fixed is set or Times is; AtLeast applies only to Times.
type Limit struct {
	Fixed   time.Duration // fixed duration; zero when Times is used
	Times   float64       // multiple of the usual duration
	AtLeast time.Duration // minimum duration when Times is used
}

// Within requires one of Expect to follow After within Limit.
type Within struct {
	After  string      // event or derived name that starts the timer
	Kind   ledger.Kind // empty applies to all kinds the event applies to
	Expect []string    // allowed next events or derived names
	Limit  Limit       // time limit between After and Expect
	Tell   []Role      // recipient roles
}

// Previous requires the event before Event to be in Previous and Require to hold.
type Previous struct {
	Event      ledger.Event   // event being checked
	Kind       ledger.Kind    // empty applies to all kinds the event applies to
	Previous   []ledger.Event // allowed previous events; empty skips checking the previous event
	SameCommit bool           // require the same commit as the previous event; two events with no commit count as the same
	SameChange ledger.Event   // anchor event whose change identity must match Event; empty means unset
	Require    string         // required condition when Event was recorded; empty means no condition
	Tell       []Role         // recipient roles
}

// IssueState requires the issue to be in one of States after Event and By to change it.
type IssueState struct {
	Event  string      // ledger event name or unit-dispatched
	Kind   ledger.Kind // empty applies to all kinds the event applies to
	States []string    // allowed status labels; may include StateNone
	By     Role        // role that applies the issue state change
}

// Content requires the reported content named in Require on Event.
type Content struct {
	Event   ledger.Event
	Kind    ledger.Kind // empty applies to all kinds the event applies to
	Require []string    // reason, causes, base or a fixed metric name
	Tell    []Role
}

// Wait sets the longest time a wait record of one kind may stay open.
type Wait struct {
	Kind       string        // ledger.WaitAnswer, ledger.WaitLoad, ledger.WaitConflict, or ledger.WaitExternal
	Limit      time.Duration // longest duration the wait may stay open; positive
	IdleLoad   float64       // load waits: upper bound for 1-minute load divided by CPUs; zero when unset
	IdleMemory float64       // load waits: lower bound for available memory ratio; zero when unset
}

// SizeLimit sets the largest allowed value of one unit size limit.
type SizeLimit struct {
	Limit string // limit name: plan-work-items, plan-code-lines or submitted-code-lines
	Max   int    // largest allowed value; equal to it is not over the limit
}

// Advisory configures one review advisory check.
type Advisory struct {
	Check          string        // check name: parallelism, shared-prerequisite, task-closeout, dependency-chain or size-drift
	MinReady       int           // parallelism: fewest ready units; positive
	MaxActive      int           // parallelism: most in-flight units allowed; non-negative
	MinWaiters     int           // shared-prerequisite and task-closeout: fewest waiting units; positive
	MinAge         time.Duration // minimum idle age; positive
	MaxUnits       int           // dependency-chain: most units allowed in a chain; positive
	Ratio          float64       // size-drift: actual-to-plan ratio; finite and greater than 1
	MinCodeLines   int           // size-drift: fewest actual code lines; positive
	MinReviewLines int           // size-drift: fewest actual review lines; positive
	MinFiles       int           // size-drift: fewest actual files; positive
}

// Rules is a parsed rules file.
type Rules struct {
	StatusLabels []string     // labels that indicate an issue status
	Within       []Within     // within rules
	Previous     []Previous   // previous rules
	IssueState   []IssueState // issue-state rules
	Content      []Content    // content rules; nil when the content key is absent
	Waits        []Wait       // wait limit rules; nil when the waits key is absent
	Limits       []SizeLimit  // size limit rules; nil when the limits key is absent
	Advisories   []Advisory   // advisory check rules; nil when the advisories key is absent
}
