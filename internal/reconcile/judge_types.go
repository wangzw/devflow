package reconcile

import (
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/hostload"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

type hostLoadState uint8

const (
	hostLoadNone hostLoadState = iota
	hostLoadRead
	hostLoadFailed
)

type hostLoadReading struct {
	State  hostLoadState
	Sample hostload.Sample
}

type candidateKey struct {
	Kind Kind
	Key  string // object identity; unique with Kind among rows that have not disappeared
}

type candidate struct {
	candidateKey
	Project   external.ProjectID
	Item      ledger.ItemID
	Tell      []rules.Role      // recipient roles from the item's current owner and assignee; with zero Item, all item owners in the project
	Basis     string            // basis without the tip commit; empty means not reported again after dismissal
	Tips      []string          // only commits-after-submit: tips added after submission, deduplicated and sorted
	Text      string            // facts only; no session names
	Sources   []external.Source // external sources the check relies on; grace time restarts from their latest recovery to readable
	Grace     bool              // wait for the full grace time during scheduled checks only; true for kinds with a grace time, false otherwise
	GraceFrom time.Time         // start of the grace time for a new observation row; zero means the check time
}

type judgement struct {
	Found  []candidate
	Frozen []candidateKey // unanswered checks; an empty Key freezes the whole kind
}

type reachQuery struct {
	From    string
	Commits []string
}

type reachKey struct{ From, Commit string }

type usualKey struct {
	Kind ledger.Kind // item kind; never empty
	From ledger.Event
	To   string // expect values joined by commas in rule order
}

type usual struct {
	Median time.Duration
	Count  int
}

// unavailableSpan is one recorded project target unavailable interval. A zero
// End means the condition is still ongoing.
type unavailableSpan struct {
	Start time.Time
	End   time.Time
}

type judgeInput struct {
	Now               time.Time
	Project           external.Project
	Facts             external.Facts
	Target            []external.TargetCommit
	UnitOf            map[string]ledger.ItemID // unit of each Target commit from ledger.UnitOf; absent means no unit
	Outages           []external.Outage
	Gaps              []ledger.Span     // periods the service was not running
	TargetUnavailable []unavailableSpan // recorded project target unavailable periods, unclipped
	Interval          time.Duration
	Items             []ledger.Item                          // all items of the project, including ended ones
	Others            map[ledger.ItemID]ledger.Item          // items of other projects referenced by Deps and their parents; not checked against external state
	Names             map[external.ProjectID]string          // full names of the projects in Others, for text
	Events            map[ledger.ItemID][]ledger.EventRecord // includes items in Others
	Deps              map[ledger.ItemID][]ledger.Dependency
	Branches          []ledger.RegisteredBranch
	AgentLinks        []ledger.AgentLink // active links of kind agent in the project
	Pendings          map[ledger.ItemID][]ledger.Span
	Blocking          map[ledger.ItemID]*ledger.Blocking              // ledger.Blocked results; dependency time limits start from Since
	Blocked           map[ledger.ItemID]map[ledger.Step][]ledger.Span // ledger.BlockedSpans results; used only to subtract untimed periods
	Usual             map[usualKey]usual                              // filled by the caller for rules written as multiples; a missing key counts as zero records
	UsualCI           usual
	Reach             map[reachKey]bool                      // true when Commit is reachable from From; absent means unknown and freezes checks that need it
	Dismissed         map[candidateKey]time.Time             // most recent dismissal time, for restarting time limits
	Rules             *rules.Rules                           // nil when there is no valid rules file
	Recheck           map[ledger.ItemID]bool                 // items to check for order and conditions in addition to unfinished items: those changed since the last check and those with previous-mismatch, commit-mismatch, approval-content-changed or condition-unmet on the list
	Sizes             map[ledger.EventID]ledger.Size         // change sizes of checked events; a missing key or a state other than ready means not available
	Changes           map[ledger.EventID]ledger.Change       // change identities of events needed by same-change rules; an absent key means the event has no identity row
	ContentBaseline   ledger.EventID                         // content baseline; only events with a larger ID are checked, zero means no baseline yet
	LimitsBaseline    ledger.EventID                         // size limit baseline; only events with a larger ID are checked, zero means no baseline yet
	OriginsFrom       ledger.ItemID                          // bug-fix units with larger IDs are checked for defect origins
	Origins           map[ledger.ItemID]ledger.DefectOrigin  // recorded introduced-by per unit; absent when not recorded
	Traces            map[ledger.ItemID][]ledger.OriginTrace // recorded code traces per unit in landing order
	Waits             []ledger.Wait                          // open waits of the checked project ordered by ID
	ItemWaits         map[ledger.ItemID][]ledger.Wait        // waits of the checked project grouped by item, including ended ones, ordered by ID; used only to subtract untimed periods
	InProgress        bool                                   // whether any unit or work item across all projects is in progress
	HostLoad          hostLoadReading                        // local load sampled once when a load wait is open, work is in progress and rules set thresholds
}
