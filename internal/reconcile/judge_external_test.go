package reconcile

import (
	"fmt"
	"math/rand"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
	"github.com/wangzw/devflow/internal/session"
)

const (
	jetSeeds      = 20
	jetTargetHead = "9999999999999999999999999999999999999999"
)

var jetExternalKinds = []Kind{
	KindIssueUnrecorded,
	KindIssueClosedEarly,
	KindIssueLeftOpen,
	KindIssueReopened,
	KindIssueStateMismatch,
	KindRefUnrecorded,
	KindRefLeftBehind,
	KindCommitsAfterSubmit,
	KindBranchMissing,
	KindLandedCommitMissing,
	KindTargetCommitUnrecorded,
}

var jetKindSources = map[Kind][]external.Source{
	KindIssueUnrecorded:        {external.SourceGitHub},
	KindIssueClosedEarly:       {external.SourceGitHub},
	KindIssueLeftOpen:          {external.SourceGitHub},
	KindIssueReopened:          {external.SourceGitHub},
	KindIssueStateMismatch:     {external.SourceGitHub},
	KindRefUnrecorded:          {external.SourceGitHub, external.SourceRemote, external.SourceClone},
	KindRefLeftBehind:          {external.SourceGitHub, external.SourceRemote, external.SourceClone},
	KindBranchMissing:          {external.SourceRemote, external.SourceClone},
	KindCommitsAfterSubmit:     {external.SourceRemote, external.SourceClone},
	KindLandedCommitMissing:    {external.SourceRemote},
	KindTargetCommitUnrecorded: {external.SourceRemote},
}

func jetNow() time.Time {
	return time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
}

func jetRules() *rules.Rules {
	return &rules.Rules{
		StatusLabels: []string{"status/todo", "status/doing", "status/review", "status/done"},
		IssueState: []rules.IssueState{
			{Event: string(ledger.EventCreated), States: []string{"status/todo"}, By: rules.RoleOwner},
			{Event: string(ledger.EventDispatched), States: []string{"status/doing"}, By: rules.RoleOwner},
			{Event: string(ledger.EventStarted), States: []string{"status/doing"}, By: rules.RoleAssignee},
			{Event: string(ledger.EventSubmitted), States: []string{"status/review"}, By: rules.RoleAssignee},
			{Event: string(ledger.EventReturned), States: []string{"status/doing"}, By: rules.RoleAssignee},
			{Event: string(ledger.EventApproved), States: []string{"status/done"}, By: rules.RoleOwner},
			{Event: string(ledger.EventBoarded), States: []string{"status/doing"}, By: rules.RoleAssignee},
			{Event: string(ledger.EventUnboarded), States: []string{"status/doing"}, By: rules.RoleAssignee},
			{Event: string(ledger.EventReopened), States: []string{"status/todo"}, By: rules.RoleOwner},
			{Event: rules.UnitDispatched, Kind: ledger.KindTask, States: []string{"status/doing"}, By: rules.RoleOwner},
		},
	}
}

type jetCoverage struct {
	dispatchedUnitUnderTask       int
	taskCompletedAfterUnits       int
	backfilledStarted             int
	backfilledSubmitted           int
	backfilledEnding              int
	reopenedBeforeCreation        int
	reopenedAfterCreation         int
	reopenedBeforeEnd             int
	reopenedAfterEnd              int
	leftOpenReopenedAfterCreation int
	reopenedAtOrBeforeEnd         int
	missingBranchOnBackfill       int
	tipReachableFromBase          int
	tipReachableFromTarget        int
	tipChangedNotAfterSubmit      int
	sharedBranchEndedAndOpen      int
	unitDispatchedRule            int
	leftOpenOnLanded              int
	leftOpenOnCompletedTask       int
	reopenedOnLanded              int
	reopenedOnCompletedTask       int
	leftSegmentScenario           int
	openWorkScenario              int
	sharedOpenAwayScenario        int
	leftSegmentPlan               int
	oldWorkBranchPlan             int
	workItemBranchPlan            int
	sharedOpenAwayPlan            int
	stateLabels                   map[string]int
	stateBys                      map[rules.Role]int
	workItems                     int
	workItemIssues                int
}

func newJetCoverage() *jetCoverage {
	return &jetCoverage{
		stateLabels: make(map[string]int),
		stateBys:    make(map[rules.Role]int),
	}
}

func (c *jetCoverage) add(o *jetCoverage) {
	c.dispatchedUnitUnderTask += o.dispatchedUnitUnderTask
	c.taskCompletedAfterUnits += o.taskCompletedAfterUnits
	c.backfilledStarted += o.backfilledStarted
	c.backfilledSubmitted += o.backfilledSubmitted
	c.backfilledEnding += o.backfilledEnding
	c.reopenedBeforeCreation += o.reopenedBeforeCreation
	c.reopenedAfterCreation += o.reopenedAfterCreation
	c.reopenedBeforeEnd += o.reopenedBeforeEnd
	c.reopenedAfterEnd += o.reopenedAfterEnd
	c.leftOpenReopenedAfterCreation += o.leftOpenReopenedAfterCreation
	c.reopenedAtOrBeforeEnd += o.reopenedAtOrBeforeEnd
	c.missingBranchOnBackfill += o.missingBranchOnBackfill
	c.tipReachableFromBase += o.tipReachableFromBase
	c.tipReachableFromTarget += o.tipReachableFromTarget
	c.tipChangedNotAfterSubmit += o.tipChangedNotAfterSubmit
	c.sharedBranchEndedAndOpen += o.sharedBranchEndedAndOpen
	c.unitDispatchedRule += o.unitDispatchedRule
	c.leftOpenOnLanded += o.leftOpenOnLanded
	c.leftOpenOnCompletedTask += o.leftOpenOnCompletedTask
	c.reopenedOnLanded += o.reopenedOnLanded
	c.reopenedOnCompletedTask += o.reopenedOnCompletedTask
	c.leftSegmentScenario += o.leftSegmentScenario
	c.openWorkScenario += o.openWorkScenario
	c.sharedOpenAwayScenario += o.sharedOpenAwayScenario
	c.leftSegmentPlan += o.leftSegmentPlan
	c.oldWorkBranchPlan += o.oldWorkBranchPlan
	c.workItemBranchPlan += o.workItemBranchPlan
	c.sharedOpenAwayPlan += o.sharedOpenAwayPlan
	c.workItems += o.workItems
	c.workItemIssues += o.workItemIssues
	for k, v := range o.stateLabels {
		c.stateLabels[k] += v
	}
	for k, v := range o.stateBys {
		c.stateBys[k] += v
	}
}

type jetGen struct {
	seed      int64
	rng       *rand.Rand
	f         *judgeFixture
	now       time.Time
	at        time.Time
	issueNum  int
	branchNum int
	commitNum uint64
	prNum     int
	wtNum     int
	parents   map[string][]string
	cov       *jetCoverage
}

type jetRoles struct {
	activeIssueA       ledger.ItemID
	activeIssueB       ledger.ItemID
	activeBranch       ledger.ItemID
	submitted          ledger.ItemID
	landed             ledger.ItemID
	endedA             ledger.ItemID
	endedB             ledger.ItemID
	completedTask      ledger.ItemID
	openTask           ledger.ItemID
	sharedEnded        ledger.ItemID
	sharedOpen         ledger.ItemID
	backfillUnit       ledger.ItemID
	landedCommit       string
	leftSegmentUnit    ledger.ItemID
	leftSegmentBranch  string
	openWorkUnit       ledger.ItemID
	oldWorkBranch      string
	leftWorkItem       ledger.ItemID
	leftWorkItemBranch string
	sharedAwayA        ledger.ItemID
	sharedAwayB        ledger.ItemID
	sharedAwayBranch   string
}

type jetScene struct {
	f        *judgeFixture
	gen      *jetGen
	roles    jetRoles
	seed     int64
	coverage *jetCoverage
}

func jetBuildScene(seed int64) *jetScene {
	rng := rand.New(rand.NewSource(seed))
	now := jetNow()
	f := newJudgeFixture(now)
	f.in.Facts.TargetHead = jetTargetHead
	f.in.Rules = jetRules()
	parents := map[string][]string{jetTargetHead: nil}
	g := &jetGen{
		seed:     seed,
		rng:      rng,
		f:        f,
		now:      now,
		at:       now.Add(-20 * time.Hour),
		issueNum: 10 + rng.Intn(40),
		parents:  parents,
		cov:      newJetCoverage(),
	}
	var roles jetRoles

	randomTask := g.item(ledger.KindTask, 0, g.optionalIssue(), g.title())
	if rng.Intn(2) == 0 {
		ev := ledger.EventCompleted
		if rng.Intn(2) == 0 {
			ev = ledger.EventWithdrawn
		}
		g.record(randomTask, ledger.EventRecord{Event: ev})
	}

	roles.completedTask = g.completedTaskWithUnits()
	roles.openTask = g.openTaskWithDispatchedUnit()

	roles.activeIssueA = g.item(ledger.KindUnit, 0, g.nextIssue(), g.title())
	g.activeUnitEvents(roles.activeIssueA)
	roles.activeIssueB = g.item(ledger.KindUnit, 0, g.nextIssue(), g.title())
	g.activeUnitEvents(roles.activeIssueB)

	roles.activeBranch = g.item(ledger.KindUnit, 0, 0, g.title())
	g.record(roles.activeBranch, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	g.record(roles.activeBranch, ledger.EventRecord{Event: ledger.EventStarted, Branch: g.nextBranch(), Assignee: 7})
	if rng.Intn(2) == 0 {
		g.record(roles.activeBranch, ledger.EventRecord{Event: ledger.EventReplanned})
	}

	roles.submitted = g.item(ledger.KindUnit, 0, g.nextIssue(), g.title())
	g.submittedUnitEvents(roles.submitted)

	roles.landed = g.item(ledger.KindUnit, 0, g.nextIssue(), g.title())
	roles.landedCommit = g.landedUnitEvents(roles.landed)

	roles.endedA = g.item(ledger.KindUnit, 0, g.nextIssue(), g.title())
	g.endedUnitEvents(roles.endedA)
	roles.endedB = g.item(ledger.KindUnit, 0, g.nextIssue(), g.title())
	g.endedUnitEvents(roles.endedB)

	roles.sharedEnded, roles.sharedOpen = g.sharedBranchScenario()
	roles.backfillUnit = g.backfilledUnit()
	roles.leftSegmentUnit, roles.leftSegmentBranch = g.leftSegmentScenario()
	roles.openWorkUnit, roles.leftWorkItem, roles.oldWorkBranch, roles.leftWorkItemBranch = g.openWorkScenario()
	roles.sharedAwayA, roles.sharedAwayB, roles.sharedAwayBranch = g.sharedOpenAwayScenario()

	units := []ledger.ItemID{
		roles.activeIssueA,
		roles.activeIssueB,
		roles.activeBranch,
		roles.submitted,
		roles.landed,
		roles.endedA,
		roles.endedB,
	}
	for i := 0; i < rng.Intn(3); i++ {
		g.randomWorkItem(units[rng.Intn(len(units))])
	}
	if rng.Intn(2) == 0 {
		extra := g.item(ledger.KindTask, 0, g.optionalIssue(), g.title())
		if rng.Intn(2) == 0 {
			ev := ledger.EventCompleted
			if rng.Intn(2) == 0 {
				ev = ledger.EventWithdrawn
			}
			g.record(extra, ledger.EventRecord{Event: ev})
		}
	}

	f.recompute()
	scene := &jetScene{f: f, gen: g, roles: roles, seed: seed, coverage: g.cov}
	jetBuildFacts(scene)
	return scene
}

func (g *jetGen) completedTaskWithUnits() ledger.ItemID {
	task := g.item(ledger.KindTask, 0, g.nextIssue(), g.title())
	g.record(task, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	for i := 0; i < 2; i++ {
		u := g.item(ledger.KindUnit, task, 0, g.title())
		g.record(u, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
		g.record(u, ledger.EventRecord{Event: ledger.EventStarted, Branch: g.nextBranch(), Assignee: 7})
		if i == 0 {
			g.record(u, ledger.EventRecord{Event: ledger.EventCompleted})
		} else {
			g.record(u, ledger.EventRecord{Event: ledger.EventWithdrawn})
		}
		g.cov.dispatchedUnitUnderTask++
	}
	g.record(task, ledger.EventRecord{Event: ledger.EventCompleted})
	g.cov.taskCompletedAfterUnits++
	return task
}

func (g *jetGen) openTaskWithDispatchedUnit() ledger.ItemID {
	task := g.item(ledger.KindTask, 0, g.nextIssue(), g.title())
	g.record(task, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	u := g.item(ledger.KindUnit, task, 0, g.title())
	g.record(u, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	g.record(u, ledger.EventRecord{Event: ledger.EventStarted, Branch: g.nextBranch(), Assignee: 7})
	g.cov.dispatchedUnitUnderTask++
	return task
}

func (g *jetGen) sharedBranchScenario() (ledger.ItemID, ledger.ItemID) {
	ended := g.item(ledger.KindUnit, 0, 0, g.title())
	g.record(ended, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	shared := g.nextBranch()
	g.record(ended, ledger.EventRecord{Event: ledger.EventStarted, Branch: shared, Assignee: 7})
	g.record(ended, ledger.EventRecord{Event: ledger.EventCompleted})

	open := g.item(ledger.KindUnit, 0, 0, g.title())
	g.record(open, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	g.record(open, ledger.EventRecord{Event: ledger.EventStarted, Branch: shared, Assignee: 7})
	g.cov.sharedBranchEndedAndOpen++
	return ended, open
}

func (g *jetGen) backfilledUnit() ledger.ItemID {
	bf := g.item(ledger.KindUnit, 0, 0, g.title())
	base := g.f.nextEvent
	g.record(bf, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	oldBranch := g.nextBranch()
	newBranch := g.nextBranch()
	g.record(bf, ledger.EventRecord{Event: ledger.EventStarted, Branch: oldBranch, Assignee: 7, Backfilled: true, ID: base + 8})
	g.record(bf, ledger.EventRecord{Event: ledger.EventCompleted, Backfilled: true, ID: base + 9})
	g.record(bf, ledger.EventRecord{Event: ledger.EventReopened, ID: base + 2})
	g.record(bf, ledger.EventRecord{Event: ledger.EventStarted, Branch: newBranch, Assignee: 7, ID: base + 3})
	return bf
}

func (g *jetGen) leftSegmentScenario() (ledger.ItemID, string) {
	u := g.item(ledger.KindUnit, 0, g.nextIssue(), g.title())
	g.record(u, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	g.record(u, ledger.EventRecord{Event: ledger.EventStarted, Branch: g.nextBranch(), Assignee: 7})
	left := g.nextBranch()
	g.record(u, ledger.EventRecord{Event: ledger.EventBoarded, Branch: left})
	g.record(u, ledger.EventRecord{Event: ledger.EventUnboarded, Note: "segment invalidated"})
	g.record(u, ledger.EventRecord{Event: ledger.EventBoarded, Branch: g.nextBranch()})
	g.cov.leftSegmentScenario++
	return u, left
}

func (g *jetGen) openWorkScenario() (ledger.ItemID, ledger.ItemID, string, string) {
	u := g.item(ledger.KindUnit, 0, g.nextIssue(), g.title())
	g.record(u, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	oldWork := g.nextBranch()
	g.record(u, ledger.EventRecord{Event: ledger.EventStarted, Branch: oldWork, Assignee: 7})
	wi := g.item(ledger.KindWorkItem, u, 0, g.title())
	wiBranch := g.nextBranch()
	g.record(wi, ledger.EventRecord{Event: ledger.EventStarted, Branch: wiBranch, Assignee: 7})
	g.record(wi, ledger.EventRecord{Event: ledger.EventCompleted})
	g.record(u, ledger.EventRecord{Event: ledger.EventReturned, Note: "rework on another branch"})
	cur := g.nextBranch()
	g.record(u, ledger.EventRecord{Event: ledger.EventStarted, Branch: cur, Assignee: 7})
	g.record(u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: g.nextCommit(), Branch: cur})
	g.cov.openWorkScenario++
	return u, wi, oldWork, wiBranch
}

func (g *jetGen) sharedOpenAwayScenario() (ledger.ItemID, ledger.ItemID, string) {
	shared := g.nextBranch()
	build := func(assignee session.SessionID) ledger.ItemID {
		u := g.item(ledger.KindUnit, 0, g.nextIssue(), g.title())
		g.record(u, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: assignee})
		g.record(u, ledger.EventRecord{Event: ledger.EventStarted, Branch: shared, Assignee: assignee})
		g.record(u, ledger.EventRecord{Event: ledger.EventReturned, Note: "rework on another branch"})
		g.record(u, ledger.EventRecord{Event: ledger.EventStarted, Branch: g.nextBranch(), Assignee: assignee})
		g.record(u, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: g.nextCommit()})
		return u
	}
	a := build(7)
	b := build(8)
	g.cov.sharedOpenAwayScenario++
	return a, b, shared
}

func (g *jetGen) nextTime() time.Time {
	g.at = g.at.Add(time.Duration(1+g.rng.Intn(4)) * time.Minute)
	return g.at
}

func (g *jetGen) past() time.Time {
	return g.now.Add(-time.Duration(5+g.rng.Intn(180)) * time.Minute)
}

func (g *jetGen) title() string {
	titles := []string{"Validate new config item", "Clean up interfaces", "Fix retries", "Adjust log format", "Add tests", "Remove old logic"}
	return titles[g.rng.Intn(len(titles))]
}

func (g *jetGen) nextIssue() int {
	g.issueNum++
	return g.issueNum
}

func (g *jetGen) optionalIssue() int {
	if g.rng.Intn(2) == 0 {
		return 0
	}
	return g.nextIssue()
}

func (g *jetGen) nextBranch() string {
	g.branchNum++
	names := []string{"alpha", "beta", "gamma", "delta", "omega", "zeta"}
	return fmt.Sprintf("feature/%s-%d", names[g.rng.Intn(len(names))], g.branchNum)
}

func (g *jetGen) nextCommit() string {
	g.commitNum++
	c := fmt.Sprintf("%040x", uint64(0x100000)+uint64(g.seed)*0x1000+g.commitNum)
	g.registerCommit(c)
	return c
}

func (g *jetGen) registerCommit(c string) {
	if c == "" {
		return
	}
	if _, ok := g.parents[c]; !ok {
		g.parents[c] = nil
	}
}

func (g *jetGen) addParent(child, parent string) {
	g.registerCommit(child)
	g.registerCommit(parent)
	g.parents[child] = append(g.parents[child], parent)
}

func (g *jetGen) reach(from, commit string) bool {
	if from == "" || commit == "" {
		return false
	}
	seen := make(map[string]bool)
	stack := []string{from}
	for len(stack) > 0 {
		c := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[c] {
			continue
		}
		seen[c] = true
		if c == commit {
			return true
		}
		stack = append(stack, g.parents[c]...)
	}
	return false
}

func (g *jetGen) item(kind ledger.Kind, parent ledger.ItemID, issue int, title string) ledger.ItemID {
	id := g.f.item(kind, parent, issue, title)
	evs := g.f.in.Events[id]
	evs[len(evs)-1].At = g.nextTime()
	g.f.in.Events[id] = evs
	g.f.refreshItem(id)
	return id
}

func (g *jetGen) record(id ledger.ItemID, e ledger.EventRecord) ledger.EventID {
	if e.At.IsZero() {
		e.At = g.nextTime()
	}
	return g.f.record(id, e)
}

func (g *jetGen) activeUnitEvents(id ledger.ItemID) {
	g.record(id, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	g.record(id, ledger.EventRecord{Event: ledger.EventStarted, Branch: g.nextBranch(), Assignee: 7})
	switch g.rng.Intn(5) {
	case 0:
		g.record(id, ledger.EventRecord{Event: ledger.EventReplanned})
	case 1:
		g.record(id, ledger.EventRecord{Event: ledger.EventReturned})
	case 2:
		g.record(id, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 8})
	case 3:
		g.record(id, ledger.EventRecord{Event: ledger.EventWithdrawn})
		g.record(id, ledger.EventRecord{Event: ledger.EventReopened, Note: "again"})
	case 4:
		g.record(id, ledger.EventRecord{Event: ledger.EventBoarded, Branch: g.nextBranch()})
	}
}

func (g *jetGen) submittedUnitEvents(id ledger.ItemID) {
	branch := g.nextBranch()
	submittedCommit := g.nextCommit()
	backfilled := g.rng.Intn(2) == 0
	g.record(id, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	g.record(id, ledger.EventRecord{Event: ledger.EventStarted, Branch: branch, Assignee: 7})
	g.record(id, ledger.EventRecord{Event: ledger.EventSubmitted, Commit: submittedCommit, Branch: branch, Backfilled: backfilled})
	if g.rng.Intn(2) == 0 {
		g.record(id, ledger.EventRecord{Event: ledger.EventReplanned})
	}
	if g.rng.Intn(2) == 0 {
		commit := ""
		if g.rng.Intn(2) == 0 {
			commit = g.nextCommit()
		}
		g.record(id, ledger.EventRecord{Event: ledger.EventApproved, Commit: commit, Branch: branch})
	}
}

func (g *jetGen) landedUnitEvents(id ledger.ItemID) string {
	branch := g.nextBranch()
	commit := g.nextCommit()
	g.record(id, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	g.record(id, ledger.EventRecord{Event: ledger.EventStarted, Branch: branch, Assignee: 7})
	if g.rng.Intn(2) == 0 {
		g.record(id, ledger.EventRecord{Event: ledger.EventBoarded, Branch: g.nextBranch()})
	}
	g.record(id, ledger.EventRecord{Event: ledger.EventLanded, Commit: commit})
	return commit
}

func (g *jetGen) endedUnitEvents(id ledger.ItemID) {
	g.record(id, ledger.EventRecord{Event: ledger.EventDispatched, Assignee: 7})
	g.record(id, ledger.EventRecord{Event: ledger.EventStarted, Branch: g.nextBranch(), Assignee: 7})
	ev := ledger.EventCompleted
	if g.rng.Intn(2) == 0 {
		ev = ledger.EventWithdrawn
	}
	g.record(id, ledger.EventRecord{Event: ev})
}

func (g *jetGen) randomWorkItem(parent ledger.ItemID) {
	id := g.item(ledger.KindWorkItem, parent, 0, g.title())
	switch g.rng.Intn(5) {
	case 0:
	case 1:
		g.record(id, ledger.EventRecord{Event: ledger.EventStarted, Branch: g.nextBranch(), Assignee: 7})
	case 2:
		g.record(id, ledger.EventRecord{Event: ledger.EventStarted, Branch: g.nextBranch(), Assignee: 7})
		ev := ledger.EventCompleted
		if g.rng.Intn(2) == 0 {
			ev = ledger.EventWithdrawn
		}
		g.record(id, ledger.EventRecord{Event: ev})
	case 3:
		g.record(id, ledger.EventRecord{Event: ledger.EventStarted, Branch: g.nextBranch(), Assignee: 7})
		g.record(id, ledger.EventRecord{Event: ledger.EventReplanned})
	case 4:
		g.record(id, ledger.EventRecord{Event: ledger.EventStarted, Branch: g.nextBranch(), Assignee: 7})
		g.record(id, ledger.EventRecord{Event: ledger.EventCompleted})
		g.record(id, ledger.EventRecord{Event: ledger.EventReopened, Note: "again"})
	}
}

type jetSubmitState struct {
	commit    string
	at        time.Time
	checkTime bool
	label     string
}

func jetModelItem(in *judgeInput, id ledger.ItemID) (ledger.Item, bool) {
	return jetFindItemByID(in, id)
}

func jetModelBoundary(events []ledger.EventRecord, idx int) ledger.EventID {
	boundary := events[idx].ID
	for _, e := range events[idx+1:] {
		if e.ID < boundary {
			boundary = e.ID
		}
	}
	return boundary
}

func jetModelEnded(in *judgeInput, id ledger.ItemID) bool {
	it, ok := jetModelItem(in, id)
	if !ok {
		return false
	}
	if it.Ended {
		return true
	}
	if it.Kind != ledger.KindWorkItem || it.Parent == 0 {
		return false
	}
	unit, ok := jetModelItem(in, it.Parent)
	if !ok {
		return false
	}
	if unit.Ended {
		return true
	}
	unitEvents := in.Events[unit.ID]
	lastReopened := -1
	for i, e := range unitEvents {
		if e.Event == ledger.EventReopened {
			lastReopened = i
		}
	}
	if lastReopened < 0 {
		return false
	}
	boundary := jetModelBoundary(unitEvents, lastReopened)
	var statusID ledger.EventID
	for _, e := range in.Events[id] {
		if e.ChangesStatus {
			statusID = e.ID
		}
	}
	return statusID < boundary
}

func jetModelCreatedAt(events []ledger.EventRecord) time.Time {
	for _, e := range events {
		if e.Event == ledger.EventCreated {
			return e.At
		}
	}
	return time.Time{}
}

func jetModelPreviousStatusAt(events []ledger.EventRecord) (time.Time, bool) {
	ending := -1
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].ChangesStatus {
			ending = i
			break
		}
	}
	if ending < 0 {
		return time.Time{}, false
	}
	for i := ending - 1; i >= 0; i-- {
		if !events[i].ChangesStatus || events[i].Backfilled {
			continue
		}
		return events[i].At, true
	}
	return time.Time{}, false
}

func jetModelUnitsEndedAt(in *judgeInput, task ledger.ItemID) (time.Time, bool) {
	hasChild := false
	var lastEnd time.Time
	for _, child := range in.Items {
		if child.Parent != task {
			continue
		}
		hasChild = true
		if !jetModelEnded(in, child.ID) {
			return time.Time{}, false
		}
		if child.EndedAt.After(lastEnd) {
			lastEnd = child.EndedAt
		}
	}
	if !hasChild {
		return time.Time{}, false
	}
	var reopenedAt time.Time
	for _, e := range in.Events[task] {
		if e.Event == ledger.EventReopened {
			reopenedAt = e.At
		}
	}
	if reopenedAt.After(lastEnd) {
		return reopenedAt, true
	}
	return lastEnd, true
}

func jetModelLatestStartAt(events []ledger.EventRecord) (time.Time, bool) {
	var at time.Time
	found := false
	for _, e := range events {
		if e.Event == ledger.EventCreated || e.Event == ledger.EventReopened {
			at = e.At
			found = true
		}
	}
	return at, found
}

func jetModelIssueReferenceTime(in *judgeInput, it ledger.Item) time.Time {
	switch it.Kind {
	case ledger.KindUnit:
		if it.Status == ledger.EventLanded || it.Status == ledger.EventCompleted {
			if at, ok := jetModelPreviousStatusAt(in.Events[it.ID]); ok {
				return at
			}
		}
	case ledger.KindTask:
		if it.Status == ledger.EventCompleted {
			ref, ok := jetModelUnitsEndedAt(in, it.ID)
			if !ok {
				ref, ok = jetModelLatestStartAt(in.Events[it.ID])
				if !ok {
					return it.EndedAt
				}
			}
			if !it.EndedAt.IsZero() && ref.After(it.EndedAt) {
				ref = it.EndedAt
			}
			return ref
		}
	}
	return it.EndedAt
}

func jetOwnerUnit(in *judgeInput, id ledger.ItemID) (ledger.ItemID, bool) {
	it, ok := jetModelItem(in, id)
	if !ok {
		return 0, false
	}
	if it.Kind == ledger.KindUnit {
		return it.ID, true
	}
	if it.Kind == ledger.KindWorkItem && it.Parent != 0 {
		if parent, ok := jetModelItem(in, it.Parent); ok && parent.Kind == ledger.KindUnit {
			return parent.ID, true
		}
	}
	return 0, false
}

func jetModelLatestBoardedBranch(events []ledger.EventRecord) string {
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Event == ledger.EventBoarded {
			return events[i].Branch
		}
	}
	return ""
}

func jetModelSubmitState(events []ledger.EventRecord, status ledger.Event) (jetSubmitState, bool) {
	anchor := -1
	for i, e := range events {
		if e.Event == ledger.EventCreated || e.Event == ledger.EventReopened {
			anchor = i
		}
	}
	subIdx, appIdx := -1, -1
	for i := anchor + 1; i < len(events); i++ {
		switch events[i].Event {
		case ledger.EventSubmitted:
			subIdx = i
		case ledger.EventApproved:
			appIdx = i
		}
	}
	var sub, app *ledger.EventRecord
	if subIdx >= 0 {
		e := events[subIdx]
		sub = &e
	}
	if appIdx >= 0 {
		e := events[appIdx]
		app = &e
	}
	switch status {
	case ledger.EventSubmitted:
		if sub == nil || sub.Commit == "" {
			return jetSubmitState{}, false
		}
		return jetSubmitState{commit: sub.Commit, at: sub.At, checkTime: !sub.Backfilled, label: "submitted"}, true
	case ledger.EventApproved:
		base := ""
		label := "submitted"
		if app != nil && app.Commit != "" {
			base = app.Commit
			label = "approved"
		} else if sub != nil {
			base = sub.Commit
		}
		if base == "" {
			return jetSubmitState{}, false
		}
		if sub != nil {
			return jetSubmitState{commit: base, at: sub.At, checkTime: !sub.Backfilled, label: label}, true
		}
		if app != nil {
			return jetSubmitState{commit: base, at: app.At, checkTime: !app.Backfilled, label: label}, true
		}
	}
	return jetSubmitState{}, false
}

func jetModelLandedCommit(in *judgeInput, it ledger.Item) string {
	events := in.Events[it.ID]
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Event == ledger.EventLanded && events[i].Commit != "" {
			return events[i].Commit
		}
	}
	return ""
}

func jetModelUnitDispatched(in *judgeInput, taskID ledger.ItemID) bool {
	events := in.Events[taskID]
	anchor := -1
	for i, e := range events {
		if e.Event == ledger.EventCreated || e.Event == ledger.EventReopened {
			anchor = i
		}
	}
	if anchor < 0 {
		return false
	}
	boundary := jetModelBoundary(events, anchor)
	for _, child := range in.Items {
		if child.Kind != ledger.KindUnit || child.Parent != taskID {
			continue
		}
		for _, e := range in.Events[child.ID] {
			if e.Event == ledger.EventDispatched && e.ID > boundary {
				return true
			}
		}
	}
	return false
}

func jetModelRuleApplies(r rules.IssueState, kind ledger.Kind) bool {
	if r.Event == rules.UnitDispatched {
		if kind != ledger.KindTask {
			return false
		}
	} else if !ledger.Event(r.Event).AppliesTo(kind) {
		return false
	}
	return r.Kind == "" || r.Kind == kind
}

func jetModelRuleFor(in *judgeInput, it ledger.Item) (rules.IssueState, bool) {
	if it.Kind == ledger.KindTask && jetModelUnitDispatched(in, it.ID) {
		for _, r := range in.Rules.IssueState {
			if r.Event == rules.UnitDispatched && jetModelRuleApplies(r, it.Kind) {
				return r, true
			}
		}
	}
	for _, r := range in.Rules.IssueState {
		if r.Event == string(it.Status) && jetModelRuleApplies(r, it.Kind) {
			return r, true
		}
	}
	return rules.IssueState{}, false
}

func jetModelStatesAllowed(labels, states []string) bool {
	switch len(labels) {
	case 0:
		for _, s := range states {
			if strings.EqualFold(s, rules.StateNone) {
				return true
			}
		}
		return false
	case 1:
		for _, s := range states {
			if strings.EqualFold(s, labels[0]) {
				return true
			}
		}
		return false
	default:
		return false
	}
}

func jetEndedIssueCategory(seed int64, roles jetRoles, id ledger.ItemID) int {
	rotation := int(seed/17) % 4
	switch id {
	case roles.landed:
		return []int{2, 1, 2, 3}[rotation]
	case roles.completedTask:
		return []int{1, 2, 3, 2}[rotation]
	case roles.endedA:
		return []int{0, 3, 1, 0}[rotation]
	case roles.endedB:
		return []int{3, 0, 0, 1}[rotation]
	default:
		return (rotation + int(id)) % 4
	}
}

func jetReopenedAt(cat int, created, reference, ended time.Time) time.Time {
	switch cat {
	case 0:
		return created.Add(-time.Minute)
	case 1:
		if reference.After(created) {
			return created.Add(reference.Sub(created) / 2)
		}
		return created.Add(-time.Minute)
	case 2:
		if ended.After(reference) {
			return reference.Add(ended.Sub(reference) / 2)
		}
		return ended.Add(time.Minute)
	default:
		return ended.Add(time.Minute)
	}
}

func jetBuildFacts(scene *jetScene) {
	g := scene.gen
	in := &scene.f.in
	cov := scene.coverage

	for _, it := range in.Items {
		if it.Issue == 0 {
			continue
		}
		ended := jetModelEnded(in, it.ID)
		issue := external.Issue{Number: it.Issue, Title: it.Title, Open: !ended}
		if !ended {
			rule, ok := jetModelRuleFor(in, it)
			if !ok || len(rule.States) == 0 {
				panic(fmt.Sprintf("seed %d: item %d status %q has no issue-state rule", scene.seed, it.ID, it.Status))
			}
			chosen := rule.States[g.rng.Intn(len(rule.States))]
			if chosen != rules.StateNone {
				issue.StateLabels = append(issue.StateLabels, chosen)
				cov.stateLabels[chosen]++
			}
			cov.stateBys[rule.By]++
			if rule.Event == rules.UnitDispatched {
				cov.unitDispatchedRule++
			}
			if g.rng.Intn(2) == 0 {
				issue.StateLabels = append(issue.StateLabels, "type/feature")
			}
			g.rng.Shuffle(len(issue.StateLabels), func(i, j int) {
				issue.StateLabels[i], issue.StateLabels[j] = issue.StateLabels[j], issue.StateLabels[i]
			})
		} else {
			issue.ClosedAt = it.EndedAt
			if g.rng.Intn(3) == 0 {
				issue.StateLabels = []string{"status/done"}
			}
			created := jetModelCreatedAt(in.Events[it.ID])
			reference := jetModelIssueReferenceTime(in, it)
			issue.ReopenedAt = jetReopenedAt(jetEndedIssueCategory(scene.seed, scene.roles, it.ID), created, reference, it.EndedAt)
			if issue.ReopenedAt.Before(created) {
				cov.reopenedBeforeCreation++
			} else if issue.ReopenedAt.After(created) {
				cov.reopenedAfterCreation++
			}
			if issue.ReopenedAt.Before(it.EndedAt) {
				cov.reopenedBeforeEnd++
			} else if issue.ReopenedAt.After(it.EndedAt) {
				cov.reopenedAfterEnd++
			}
		}
		in.Facts.Issues = append(in.Facts.Issues, issue)
	}
	maxIssue := 0
	for _, is := range in.Facts.Issues {
		if is.Number > maxIssue {
			maxIssue = is.Number
		}
	}
	for _, it := range in.Items {
		if it.Issue > maxIssue {
			maxIssue = it.Issue
		}
	}
	for i := 0; i < g.rng.Intn(3); i++ {
		maxIssue++
		in.Facts.Issues = append(in.Facts.Issues, external.Issue{
			Number:      maxIssue,
			Title:       "closed old issue",
			StateLabels: []string{"status/done"},
			ClosedAt:    g.past(),
		})
	}
	g.rng.Shuffle(len(in.Facts.Issues), func(i, j int) {
		in.Facts.Issues[i], in.Facts.Issues[j] = in.Facts.Issues[j], in.Facts.Issues[i]
	})

	// Clean fixtures carry only branches still in use by open units or work
	// items, so construction leaves no ref-left-behind leftovers.
	included := make(map[string]bool)
	for _, it := range in.Items {
		if jetModelEnded(in, it.ID) {
			continue
		}
		switch it.Kind {
		case ledger.KindUnit:
			if it.Branch != "" {
				included[it.Branch] = true
			}
			if it.Status == ledger.EventBoarded {
				if name := jetModelLatestBoardedBranch(in.Events[it.ID]); name != "" {
					included[name] = true
				}
			}
		case ledger.KindWorkItem:
			if it.Branch != "" {
				included[it.Branch] = true
			}
		}
	}
	submittedState := make(map[string]jetSubmitState)
	for _, it := range in.Items {
		if it.Kind != ledger.KindUnit || it.Branch == "" {
			continue
		}
		if it.Status != ledger.EventSubmitted && it.Status != ledger.EventApproved {
			continue
		}
		if st, ok := jetModelSubmitState(in.Events[it.ID], it.Status); ok {
			submittedState[it.Branch] = st
		}
	}

	in.UnitOf = make(map[string]ledger.ItemID)
	addTarget := func(commit string, unit ledger.ItemID) {
		if commit == "" || unit == 0 {
			return
		}
		in.Target = append(in.Target, external.TargetCommit{
			Commit:  commit,
			Subject: "commit " + commit[:7],
			Author:  "someone",
			SeenAt:  g.past(),
		})
		in.UnitOf[commit] = unit
	}
	targetAncestor := g.nextCommit()
	g.addParent(jetTargetHead, targetAncestor)
	for _, it := range in.Items {
		if it.Kind != ledger.KindUnit || it.Status != ledger.EventLanded {
			continue
		}
		commit := jetModelLandedCommit(in, it)
		if commit == "" {
			continue
		}
		g.addParent(jetTargetHead, commit)
		addTarget(commit, it.ID)
	}
	var unitIDs []ledger.ItemID
	for _, it := range in.Items {
		if it.Kind == ledger.KindUnit {
			unitIDs = append(unitIDs, it.ID)
		}
	}
	for i := 0; i < g.rng.Intn(2); i++ {
		if len(unitIDs) > 0 {
			commit := g.nextCommit()
			g.addParent(jetTargetHead, commit)
			addTarget(commit, unitIDs[g.rng.Intn(len(unitIDs))])
		}
	}
	g.rng.Shuffle(len(in.Target), func(i, j int) { in.Target[i], in.Target[j] = in.Target[j], in.Target[i] })

	branches := []external.Branch{{
		Name:       in.Project.Target,
		AppearedAt: g.past(),
		Places:     []external.Place{{Remote: true, Commit: jetTargetHead, ChangedAt: g.past()}},
	}}
	names := make([]string, 0, len(included))
	for name := range included {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		var places []external.Place
		if st, ok := submittedState[name]; ok {
			places = g.submittedBranchPlaces(st)
		} else {
			places = append(places, external.Place{Remote: true, Commit: g.nextCommit(), ChangedAt: g.past()})
			if g.rng.Intn(2) == 0 {
				places = append(places, external.Place{Clone: "/gen/clone-1", Commit: g.nextCommit(), ChangedAt: g.past()})
			}
		}
		branches = append(branches, external.Branch{Name: name, AppearedAt: g.past(), Places: places})
	}
	g.rng.Shuffle(len(branches), func(i, j int) { branches[i], branches[j] = branches[j], branches[i] })
	in.Facts.Branches = branches

	var worktrees []external.Worktree
	var prs []external.PullRequest
	for _, name := range names {
		if g.rng.Intn(3) == 0 {
			g.wtNum++
			worktrees = append(worktrees, external.Worktree{
				Path:       fmt.Sprintf("/gen/wt-%d", g.wtNum),
				Clone:      "/gen/clone-1",
				Branch:     name,
				Commit:     g.nextCommit(),
				AppearedAt: g.past(),
			})
		}
		if g.rng.Intn(3) == 0 {
			g.prNum++
			prs = append(prs, external.PullRequest{
				Number:     g.prNum,
				Title:      "PR " + name,
				Branch:     name,
				Commit:     g.nextCommit(),
				AppearedAt: g.past(),
				OpenedAt:   g.past(),
			})
		}
	}
	if g.rng.Intn(2) == 0 {
		g.wtNum++
		worktrees = append(worktrees, external.Worktree{
			Path:       fmt.Sprintf("/gen/wt-%d", g.wtNum),
			Clone:      "/gen/clone-1",
			Branch:     in.Project.Target,
			Commit:     jetTargetHead,
			AppearedAt: g.past(),
		})
	}
	g.rng.Shuffle(len(worktrees), func(i, j int) { worktrees[i], worktrees[j] = worktrees[j], worktrees[i] })
	g.rng.Shuffle(len(prs), func(i, j int) { prs[i], prs[j] = prs[j], prs[i] })
	in.Facts.Worktrees = worktrees
	in.Facts.PullRequests = prs

	for _, q := range neededReach(*in) {
		for _, commit := range q.Commits {
			in.Reach[reachKey{From: q.From, Commit: commit}] = g.reach(q.From, commit)
		}
	}

	for _, it := range in.Items {
		if it.Kind != ledger.KindWorkItem {
			continue
		}
		cov.workItems++
		if it.Issue != 0 {
			cov.workItemIssues++
		}
	}
	for _, events := range in.Events {
		for _, e := range events {
			if !e.Backfilled {
				continue
			}
			switch e.Event {
			case ledger.EventStarted:
				cov.backfilledStarted++
			case ledger.EventSubmitted:
				cov.backfilledSubmitted++
			case ledger.EventLanded, ledger.EventCompleted, ledger.EventWithdrawn:
				cov.backfilledEnding++
			}
		}
	}
}

func (g *jetGen) submittedBranchPlaces(st jetSubmitState) []external.Place {
	g.registerCommit(st.commit)
	var places []external.Place
	changedAt := st.at.Add(time.Second)
	if st.checkTime {
		tipBase := g.nextCommit()
		g.addParent(st.commit, tipBase)
		places = append(places, external.Place{Remote: true, Commit: tipBase, ChangedAt: changedAt})
		g.cov.tipReachableFromBase++

		tipTarget := g.nextCommit()
		g.addParent(jetTargetHead, tipTarget)
		places = append(places, external.Place{Clone: "/gen/clone-1", Commit: tipTarget, ChangedAt: changedAt})
		g.cov.tipReachableFromTarget++

		tipOld := g.nextCommit()
		places = append(places, external.Place{Clone: "/gen/clone-2", Commit: tipOld, ChangedAt: st.at})
		g.cov.tipChangedNotAfterSubmit++
		return places
	}
	tipBase := g.nextCommit()
	g.addParent(st.commit, tipBase)
	places = append(places, external.Place{Remote: true, Commit: tipBase, ChangedAt: changedAt})
	g.cov.tipReachableFromBase++

	tipTarget := g.nextCommit()
	g.addParent(jetTargetHead, tipTarget)
	places = append(places, external.Place{Clone: "/gen/clone-1", Commit: tipTarget, ChangedAt: changedAt})
	g.cov.tipReachableFromTarget++
	return places
}

type jetPlan struct {
	kind     Kind
	apply    func(*judgeInput)
	want     candidateKey
	wantMore []candidateKey
}

func (p jetPlan) wants() []candidateKey {
	out := make([]candidateKey, 0, 1+len(p.wantMore))
	out = append(out, p.want)
	out = append(out, p.wantMore...)
	return out
}

func jetMutationCommit(seed int64, idx int) string {
	return fmt.Sprintf("%040x", uint64(0xA0000000)+uint64(seed)*0x100+uint64(idx))
}

func jetFindItemByID(in *judgeInput, id ledger.ItemID) (ledger.Item, bool) {
	for _, it := range in.Items {
		if it.ID == id {
			return it, true
		}
	}
	return ledger.Item{}, false
}

func jetFindIssueByNumber(in *judgeInput, number int) *external.Issue {
	for i := range in.Facts.Issues {
		if in.Facts.Issues[i].Number == number {
			return &in.Facts.Issues[i]
		}
	}
	return nil
}

func jetLatestStarted(events []ledger.EventRecord) (string, bool) {
	branch := ""
	found := false
	for _, e := range events {
		if e.Event == ledger.EventStarted && e.Branch != "" {
			branch = e.Branch
			found = true
		}
	}
	return branch, found
}

func jetFreshBranchName(in *judgeInput) string {
	for i := 0; ; i++ {
		name := fmt.Sprintf("mutation/unrecorded-%d", i)
		used := false
		for _, b := range in.Facts.Branches {
			if b.Name == name {
				used = true
			}
		}
		for _, wt := range in.Facts.Worktrees {
			if wt.Branch == name {
				used = true
			}
		}
		for _, pr := range in.Facts.PullRequests {
			if pr.Branch == name {
				used = true
			}
		}
		for _, rb := range in.Branches {
			if rb.Branch == name {
				used = true
			}
		}
		if !used {
			return name
		}
	}
}

func jetFreshWorktreePath(in *judgeInput) string {
	for i := 0; ; i++ {
		path := fmt.Sprintf("/mutation/detached-%d", i)
		used := false
		for _, wt := range in.Facts.Worktrees {
			if wt.Path == path {
				used = true
			}
		}
		if !used {
			return path
		}
	}
}

func jetMaxPRNumber(in *judgeInput) int {
	max := 0
	for _, pr := range in.Facts.PullRequests {
		if pr.Number > max {
			max = pr.Number
		}
	}
	return max
}

func jetLeftBehindPlan(in *judgeInput, unit ledger.ItemID, branch string, idx int, seed int64, cov *int) (jetPlan, error) {
	it, ok := jetModelItem(in, unit)
	if !ok || jetModelEnded(in, unit) || branch == "" {
		return jetPlan{}, fmt.Errorf("left-behind scenario unit %d or branch %q missing", unit, branch)
	}
	if it.Kind != ledger.KindUnit {
		return jetPlan{}, fmt.Errorf("left-behind scenario item %d is not a unit", unit)
	}
	for _, b := range in.Facts.Branches {
		if b.Name == branch {
			return jetPlan{}, fmt.Errorf("left-behind scenario branch %q is already present", branch)
		}
	}
	*cov++
	return jetPlan{
		kind: KindRefLeftBehind,
		apply: func(in *judgeInput) {
			in.Facts.Branches = append(in.Facts.Branches, external.Branch{
				Name:       branch,
				AppearedAt: in.Now.Add(-time.Minute),
				Places: []external.Place{{
					Remote:    true,
					Commit:    jetMutationCommit(seed, idx),
					ChangedAt: in.Now.Add(-time.Minute),
				}},
			})
		},
		want: candidateKey{Kind: KindRefLeftBehind, Key: fmt.Sprintf("item/%d/branch/%s", unit, branch)},
	}, nil
}

func jetPlans(scene *jetScene) ([]jetPlan, error) {
	in := scene.f.in
	roles := scene.roles
	rng := scene.gen.rng
	var plans []jetPlan

	maxIssue := 0
	for _, is := range in.Facts.Issues {
		if is.Number > maxIssue {
			maxIssue = is.Number
		}
	}
	for _, it := range in.Items {
		if it.Issue > maxIssue {
			maxIssue = it.Issue
		}
	}
	unrecordedNumber := maxIssue + 1
	plans = append(plans, jetPlan{
		kind: KindIssueUnrecorded,
		apply: func(in *judgeInput) {
			in.Facts.Issues = append(in.Facts.Issues, external.Issue{
				Number:      unrecordedNumber,
				Title:       "newly found issue",
				Open:        true,
				StateLabels: []string{"status/doing"},
			})
		},
		want: candidateKey{Kind: KindIssueUnrecorded, Key: fmt.Sprintf("issue/%d", unrecordedNumber)},
	})

	activeA, ok := jetFindItemByID(&in, roles.activeIssueA)
	if !ok || activeA.Issue == 0 || jetModelEnded(&in, activeA.ID) {
		return nil, fmt.Errorf("active issue item %d missing, ended, or has no issue", roles.activeIssueA)
	}
	if jetFindIssueByNumber(&in, activeA.Issue) == nil {
		return nil, fmt.Errorf("issue %d of item %d missing", activeA.Issue, activeA.ID)
	}
	closedEarlyIssue := activeA.Issue
	closedEarlyItem := activeA.ID
	plans = append(plans, jetPlan{
		kind: KindIssueClosedEarly,
		apply: func(in *judgeInput) {
			issue := jetFindIssueByNumber(in, closedEarlyIssue)
			issue.Open = false
			issue.ClosedAt = in.Now
		},
		want: candidateKey{Kind: KindIssueClosedEarly, Key: fmt.Sprintf("item/%d", closedEarlyItem)},
	})

	type issueTarget struct {
		id         ledger.ItemID
		issue      int
		created    time.Time
		reopenedAt time.Time
		reference  time.Time
		endedAt    time.Time
	}
	var issueTargets []issueTarget
	for _, id := range []ledger.ItemID{roles.endedA, roles.endedB, roles.landed, roles.completedTask} {
		it, found := jetFindItemByID(&in, id)
		if !found || !jetModelEnded(&in, id) || it.Issue == 0 {
			return nil, fmt.Errorf("issue target %d missing, not ended, or has no issue", id)
		}
		issue := jetFindIssueByNumber(&in, it.Issue)
		if issue == nil || issue.Open {
			return nil, fmt.Errorf("issue %d of ended item %d missing or open", it.Issue, id)
		}
		issueTargets = append(issueTargets, issueTarget{
			id:         id,
			issue:      issue.Number,
			created:    jetModelCreatedAt(in.Events[id]),
			reopenedAt: issue.ReopenedAt,
			reference:  jetModelIssueReferenceTime(&in, it),
			endedAt:    it.EndedAt,
		})
	}
	var leftCandidates []issueTarget
	var reopenedCandidates []issueTarget
	var reopenedBeforeEndCandidates []issueTarget
	for _, t := range issueTargets {
		if t.reopenedAt.IsZero() || !t.reopenedAt.After(t.reference) {
			leftCandidates = append(leftCandidates, t)
		} else {
			reopenedCandidates = append(reopenedCandidates, t)
			if !t.reopenedAt.After(t.endedAt) {
				reopenedBeforeEndCandidates = append(reopenedBeforeEndCandidates, t)
			}
		}
	}
	if len(leftCandidates) == 0 {
		return nil, fmt.Errorf("no issue-left-open target")
	}
	if len(reopenedCandidates) == 0 {
		return nil, fmt.Errorf("no issue-reopened target")
	}
	leftTarget := leftCandidates[0]
	for _, t := range leftCandidates {
		if t.reopenedAt.After(t.created) {
			leftTarget = t
			break
		}
	}
	rightPool := reopenedBeforeEndCandidates
	if len(rightPool) == 0 {
		rightPool = reopenedCandidates
	}
	rightTarget := rightPool[rng.Intn(len(rightPool))]
	leftOpenIssue := leftTarget.issue
	reopenedIssue := rightTarget.issue

	plans = append(plans, jetPlan{
		kind: KindIssueLeftOpen,
		apply: func(in *judgeInput) {
			issue := jetFindIssueByNumber(in, leftOpenIssue)
			issue.Open = true
			issue.ClosedAt = time.Time{}
		},
		want: candidateKey{Kind: KindIssueLeftOpen, Key: fmt.Sprintf("item/%d", leftTarget.id)},
	})
	if leftTarget.id == roles.landed {
		scene.coverage.leftOpenOnLanded++
	}
	if leftTarget.id == roles.completedTask {
		scene.coverage.leftOpenOnCompletedTask++
	}
	if leftTarget.reopenedAt.After(leftTarget.created) {
		scene.coverage.leftOpenReopenedAfterCreation++
	}

	plans = append(plans, jetPlan{
		kind: KindIssueReopened,
		apply: func(in *judgeInput) {
			issue := jetFindIssueByNumber(in, reopenedIssue)
			issue.Open = true
			issue.ClosedAt = time.Time{}
		},
		want: candidateKey{Kind: KindIssueReopened, Key: fmt.Sprintf("item/%d", rightTarget.id)},
	})
	if rightTarget.id == roles.landed {
		scene.coverage.reopenedOnLanded++
	}
	if rightTarget.id == roles.completedTask {
		scene.coverage.reopenedOnCompletedTask++
	}
	if !rightTarget.reopenedAt.After(rightTarget.endedAt) {
		scene.coverage.reopenedAtOrBeforeEnd++
	}

	activeB, ok := jetFindItemByID(&in, roles.activeIssueB)
	if !ok || activeB.Issue == 0 || jetModelEnded(&in, activeB.ID) {
		return nil, fmt.Errorf("second active issue item %d missing, ended, or has no issue", roles.activeIssueB)
	}
	if jetFindIssueByNumber(&in, activeB.Issue) == nil {
		return nil, fmt.Errorf("issue %d of item %d missing", activeB.Issue, activeB.ID)
	}
	rule, ok := jetModelRuleFor(&in, activeB)
	if !ok {
		return nil, fmt.Errorf("no issue state rule for item %d status %q", activeB.ID, activeB.Status)
	}
	mismatchModes := [][]string{{"status/todo"}, {}, {"status/doing", "status/todo"}}
	var disallowed []int
	for i, labels := range mismatchModes {
		if !jetModelStatesAllowed(labels, rule.States) {
			disallowed = append(disallowed, i)
		}
	}
	if len(disallowed) == 0 {
		return nil, fmt.Errorf("no disallowed label set for item %d rule %q", activeB.ID, rule.Event)
	}
	mismatchIssue := activeB.Issue
	mismatchMode := disallowed[rng.Intn(len(disallowed))]
	mismatchEvent := rule.Event
	plans = append(plans, jetPlan{
		kind: KindIssueStateMismatch,
		apply: func(in *judgeInput) {
			issue := jetFindIssueByNumber(in, mismatchIssue)
			switch mismatchMode {
			case 0:
				issue.StateLabels = []string{"status/todo"}
			case 1:
				issue.StateLabels = []string{}
			default:
				issue.StateLabels = []string{"status/doing", "status/todo"}
			}
		},
		want: candidateKey{Kind: KindIssueStateMismatch, Key: fmt.Sprintf("item/%d/%s", activeB.ID, mismatchEvent)},
	})

	switch rng.Intn(3) {
	case 0:
		name := jetFreshBranchName(&in)
		plans = append(plans, jetPlan{
			kind: KindRefUnrecorded,
			apply: func(in *judgeInput) {
				in.Facts.Branches = append(in.Facts.Branches, external.Branch{
					Name:       name,
					AppearedAt: in.Now.Add(-time.Minute),
					Places:     []external.Place{{Remote: true, Commit: jetMutationCommit(scene.seed, 0), ChangedAt: in.Now.Add(-time.Minute)}},
				})
			},
			want: candidateKey{Kind: KindRefUnrecorded, Key: "branch/" + name},
		})
	case 1:
		path := jetFreshWorktreePath(&in)
		plans = append(plans, jetPlan{
			kind: KindRefUnrecorded,
			apply: func(in *judgeInput) {
				in.Facts.Worktrees = append(in.Facts.Worktrees, external.Worktree{
					Path:       path,
					Clone:      "/mutation/clone",
					Commit:     jetMutationCommit(scene.seed, 0),
					AppearedAt: in.Now.Add(-time.Minute),
				})
			},
			want: candidateKey{Kind: KindRefUnrecorded, Key: "worktree/" + path},
		})
	default:
		number := jetMaxPRNumber(&in) + 1
		plans = append(plans, jetPlan{
			kind: KindRefUnrecorded,
			apply: func(in *judgeInput) {
				in.Facts.PullRequests = append(in.Facts.PullRequests, external.PullRequest{
					Number:     number,
					Title:      "PR in another repository",
					Branch:     "fork:mutation",
					Commit:     jetMutationCommit(scene.seed, 0),
					AppearedAt: in.Now.Add(-time.Minute),
					OpenedAt:   in.Now.Add(-time.Minute),
				})
			},
			want: candidateKey{Kind: KindRefUnrecorded, Key: fmt.Sprintf("pr/%d", number)},
		})
	}

	landedUnit, ok := jetFindItemByID(&in, roles.landed)
	if !ok || !jetModelEnded(&in, landedUnit.ID) {
		return nil, fmt.Errorf("landed unit %d missing or not ended", roles.landed)
	}
	var leftBranches []string
	seenBranch := make(map[string]bool)
	for _, rb := range in.Branches {
		if rb.Branch == "" || rb.Branch == in.Project.Target || seenBranch[rb.Branch] {
			continue
		}
		owner, owned := jetOwnerUnit(&in, rb.Item)
		if !owned || owner != landedUnit.ID {
			continue
		}
		otherOpen := false
		for _, rb2 := range in.Branches {
			if rb2.Branch != rb.Branch {
				continue
			}
			owner2, owned2 := jetOwnerUnit(&in, rb2.Item)
			if owned2 && owner2 != landedUnit.ID && !jetModelEnded(&in, owner2) {
				otherOpen = true
			}
		}
		if otherOpen {
			continue
		}
		seenBranch[rb.Branch] = true
		leftBranches = append(leftBranches, rb.Branch)
	}
	if len(leftBranches) == 0 {
		return nil, fmt.Errorf("landed unit %d has no registered branch", landedUnit.ID)
	}
	sort.Strings(leftBranches)
	leftBranch := leftBranches[rng.Intn(len(leftBranches))]
	plans = append(plans, jetPlan{
		kind: KindRefLeftBehind,
		apply: func(in *judgeInput) {
			in.Facts.Branches = append(in.Facts.Branches, external.Branch{
				Name:       leftBranch,
				AppearedAt: in.Now.Add(-time.Minute),
				Places:     []external.Place{{Clone: "/mutation/clone", Commit: jetMutationCommit(scene.seed, 1), ChangedAt: in.Now.Add(-time.Minute)}},
			})
		},
		want: candidateKey{Kind: KindRefLeftBehind, Key: fmt.Sprintf("item/%d/branch/%s", landedUnit.ID, leftBranch)},
	})

	leftPlans := []struct {
		unit   ledger.ItemID
		branch string
		idx    int
		cov    *int
	}{
		{roles.leftSegmentUnit, roles.leftSegmentBranch, 4, &scene.coverage.leftSegmentPlan},
		{roles.openWorkUnit, roles.oldWorkBranch, 5, &scene.coverage.oldWorkBranchPlan},
		{roles.openWorkUnit, roles.leftWorkItemBranch, 6, &scene.coverage.workItemBranchPlan},
	}
	for _, lp := range leftPlans {
		plan, err := jetLeftBehindPlan(&in, lp.unit, lp.branch, lp.idx, scene.seed, lp.cov)
		if err != nil {
			return nil, err
		}
		plans = append(plans, plan)
	}

	if roles.sharedAwayBranch == "" {
		return nil, fmt.Errorf("shared open away scenario missing")
	}
	for _, b := range in.Facts.Branches {
		if b.Name == roles.sharedAwayBranch {
			return nil, fmt.Errorf("shared away branch %q unexpectedly present", roles.sharedAwayBranch)
		}
	}
	sharedAwayBranch := roles.sharedAwayBranch
	scene.coverage.sharedOpenAwayPlan++
	plans = append(plans, jetPlan{
		kind: KindRefLeftBehind,
		apply: func(in *judgeInput) {
			in.Facts.Branches = append(in.Facts.Branches, external.Branch{
				Name:       sharedAwayBranch,
				AppearedAt: in.Now.Add(-time.Minute),
				Places:     []external.Place{{Remote: true, Commit: jetMutationCommit(scene.seed, 7), ChangedAt: in.Now.Add(-time.Minute)}},
			})
		},
		want: candidateKey{Kind: KindRefLeftBehind, Key: fmt.Sprintf("item/%d/branch/%s", roles.sharedAwayA, sharedAwayBranch)},
		wantMore: []candidateKey{
			{Kind: KindRefLeftBehind, Key: fmt.Sprintf("item/%d/branch/%s", roles.sharedAwayB, sharedAwayBranch)},
		},
	})

	submittedUnit, ok := jetFindItemByID(&in, roles.submitted)
	if !ok || submittedUnit.Branch == "" {
		return nil, fmt.Errorf("submitted unit %d missing or has no branch", roles.submitted)
	}
	st, ok := jetModelSubmitState(in.Events[submittedUnit.ID], submittedUnit.Status)
	if !ok || st.commit == "" {
		return nil, fmt.Errorf("submitted unit %d has no submit state", submittedUnit.ID)
	}
	branchFound := false
	for _, b := range in.Facts.Branches {
		if b.Name == submittedUnit.Branch {
			branchFound = true
			break
		}
	}
	if !branchFound {
		return nil, fmt.Errorf("submitted unit %d branch %q missing from facts", submittedUnit.ID, submittedUnit.Branch)
	}
	submitBranch := submittedUnit.Branch
	submitBase := st.commit
	newTip := jetMutationCommit(scene.seed, 2)
	plans = append(plans, jetPlan{
		kind: KindCommitsAfterSubmit,
		apply: func(in *judgeInput) {
			for i := range in.Facts.Branches {
				if in.Facts.Branches[i].Name == submitBranch {
					in.Facts.Branches[i].Places = append(in.Facts.Branches[i].Places, external.Place{
						Remote:    true,
						Commit:    newTip,
						ChangedAt: in.Now,
					})
					break
				}
			}
			in.Reach[reachKey{From: submitBase, Commit: newTip}] = false
			if in.Facts.TargetHead != "" {
				in.Reach[reachKey{From: in.Facts.TargetHead, Commit: newTip}] = false
			}
		},
		want: candidateKey{Kind: KindCommitsAfterSubmit, Key: fmt.Sprintf("item/%d", submittedUnit.ID)},
	})

	missingBranchPlan := func(itemID ledger.ItemID) (jetPlan, error) {
		item, ok := jetFindItemByID(&in, itemID)
		if !ok || jetModelEnded(&in, item.ID) {
			return jetPlan{}, fmt.Errorf("active branch item %d missing or ended", itemID)
		}
		missingBranch, ok := jetLatestStarted(in.Events[item.ID])
		if !ok {
			return jetPlan{}, fmt.Errorf("active branch item %d has no started branch", item.ID)
		}
		branchPresent := false
		for _, b := range in.Facts.Branches {
			if b.Name == missingBranch {
				branchPresent = true
				break
			}
		}
		if !branchPresent {
			return jetPlan{}, fmt.Errorf("active branch %q of item %d missing from facts", missingBranch, item.ID)
		}
		return jetPlan{
			kind: KindBranchMissing,
			apply: func(in *judgeInput) {
				out := in.Facts.Branches[:0]
				for _, b := range in.Facts.Branches {
					if b.Name != missingBranch {
						out = append(out, b)
					}
				}
				in.Facts.Branches = out
			},
			want: candidateKey{Kind: KindBranchMissing, Key: fmt.Sprintf("item/%d", item.ID)},
		}, nil
	}
	for _, itemID := range []ledger.ItemID{roles.activeBranch, roles.backfillUnit} {
		plan, err := missingBranchPlan(itemID)
		if err != nil {
			return nil, err
		}
		plans = append(plans, plan)
		if itemID == roles.backfillUnit {
			scene.coverage.missingBranchOnBackfill++
		}
	}

	if roles.landedCommit == "" {
		return nil, fmt.Errorf("landed unit %d has no landed commit", roles.landed)
	}
	landedCommit := roles.landedCommit
	if _, ok := in.Reach[reachKey{From: in.Facts.TargetHead, Commit: landedCommit}]; !ok {
		return nil, fmt.Errorf("landed commit %s has no reach answer", landedCommit)
	}
	plans = append(plans, jetPlan{
		kind: KindLandedCommitMissing,
		apply: func(in *judgeInput) {
			in.Reach[reachKey{From: in.Facts.TargetHead, Commit: landedCommit}] = false
		},
		want: candidateKey{Kind: KindLandedCommitMissing, Key: fmt.Sprintf("item/%d", roles.landed)},
	})

	newTargetCommit := jetMutationCommit(scene.seed, 3)
	if _, ok := in.UnitOf[newTargetCommit]; ok {
		return nil, fmt.Errorf("mutation commit %s already mapped", newTargetCommit)
	}
	plans = append(plans, jetPlan{
		kind: KindTargetCommitUnrecorded,
		apply: func(in *judgeInput) {
			in.Target = append(in.Target, external.TargetCommit{
				Commit:  newTargetCommit,
				Subject: "push directly to target branch",
				Author:  "someone",
				SeenAt:  in.Now.Add(-time.Minute),
			})
		},
		want: candidateKey{Kind: KindTargetCommitUnrecorded, Key: "commit/" + newTargetCommit},
	})

	return plans, nil
}

func jetCloneInput(in judgeInput) judgeInput {
	out := in
	out.Facts.Issues = make([]external.Issue, len(in.Facts.Issues))
	for i, is := range in.Facts.Issues {
		out.Facts.Issues[i] = is
		out.Facts.Issues[i].StateLabels = append([]string(nil), is.StateLabels...)
	}
	out.Facts.Branches = make([]external.Branch, len(in.Facts.Branches))
	for i, b := range in.Facts.Branches {
		out.Facts.Branches[i] = b
		out.Facts.Branches[i].Places = append([]external.Place(nil), b.Places...)
	}
	out.Facts.Worktrees = append([]external.Worktree(nil), in.Facts.Worktrees...)
	out.Facts.PullRequests = append([]external.PullRequest(nil), in.Facts.PullRequests...)
	out.Facts.ReadAt = make(map[external.Source]time.Time, len(in.Facts.ReadAt))
	for k, v := range in.Facts.ReadAt {
		out.Facts.ReadAt[k] = v
	}
	out.Target = append([]external.TargetCommit(nil), in.Target...)
	out.UnitOf = make(map[string]ledger.ItemID, len(in.UnitOf))
	for k, v := range in.UnitOf {
		out.UnitOf[k] = v
	}
	out.Outages = append([]external.Outage(nil), in.Outages...)
	out.Gaps = append([]ledger.Span(nil), in.Gaps...)
	out.Items = append([]ledger.Item(nil), in.Items...)
	out.Others = make(map[ledger.ItemID]ledger.Item, len(in.Others))
	for k, v := range in.Others {
		out.Others[k] = v
	}
	out.Names = make(map[external.ProjectID]string, len(in.Names))
	for k, v := range in.Names {
		out.Names[k] = v
	}
	out.Events = make(map[ledger.ItemID][]ledger.EventRecord, len(in.Events))
	for k, evs := range in.Events {
		out.Events[k] = append([]ledger.EventRecord(nil), evs...)
	}
	out.Branches = append([]ledger.RegisteredBranch(nil), in.Branches...)
	out.Reach = make(map[reachKey]bool, len(in.Reach))
	for k, v := range in.Reach {
		out.Reach[k] = v
	}
	return out
}

func jetMakeUnavailable(in *judgeInput, src external.Source, variant int) {
	if in.Facts.ReadAt == nil {
		in.Facts.ReadAt = make(map[external.Source]time.Time)
	}
	switch variant % 4 {
	case 0:
		delete(in.Facts.ReadAt, src)
	case 1:
		in.Facts.ReadAt[src] = time.Time{}
	case 2:
		in.Outages = append(in.Outages, external.Outage{Source: src, From: in.Now.Add(-time.Minute), Detail: "injected fault"})
	default:
		in.Facts.ReadAt[src] = in.Now.Add(-2 * time.Minute)
		in.Gaps = append(in.Gaps, ledger.Span{From: in.Now.Add(-3 * time.Minute), To: in.Now.Add(-time.Minute)})
	}
}

func jetDependsOn(kind Kind, src external.Source) bool {
	for _, s := range jetKindSources[kind] {
		if s == src {
			return true
		}
	}
	return false
}

func jetFrozenHasKind(j judgement, kind Kind) bool {
	for _, k := range j.Frozen {
		if k.Kind == kind {
			return true
		}
	}
	return false
}

func jetDump(in judgeInput) string {
	return fmt.Sprintf("%+v", in)
}

func jetFail(t *testing.T, seed int64, in judgeInput, format string, args ...any) {
	t.Helper()
	t.Fatalf("seed %d: %s\nfixture: %s", seed, fmt.Sprintf(format, args...), jetDump(in))
}

func jetCheckClean(j judgement) error {
	if len(j.Found) != 0 {
		return fmt.Errorf("Found = %+v, want none", j.Found)
	}
	if len(j.Frozen) != 0 {
		return fmt.Errorf("Frozen = %+v, want none", j.Frozen)
	}
	return nil
}

func jetCheckWants(j judgement, wants []candidateKey) error {
	if len(j.Frozen) != 0 {
		return fmt.Errorf("Frozen = %+v, want none", j.Frozen)
	}
	if len(j.Found) != len(wants) {
		return fmt.Errorf("Found = %+v, want exactly %+v", j.Found, wants)
	}
	got := make(map[candidateKey]bool, len(j.Found))
	for _, c := range j.Found {
		got[c.candidateKey] = true
	}
	for _, want := range wants {
		if !got[want] {
			return fmt.Errorf("Found = %+v, want %+v", j.Found, want)
		}
	}
	return nil
}

func jetCheckKindFrozen(j judgement, kind Kind) error {
	if !jetFrozenHasKind(j, kind) {
		return fmt.Errorf("Frozen = %+v, want kind %s", j.Frozen, kind)
	}
	for _, c := range j.Found {
		if c.Kind == kind {
			return fmt.Errorf("Found contains frozen kind %s: %+v", kind, c)
		}
	}
	return nil
}

func jetCheckSource(j judgement, all judgement, src external.Source) error {
	want := make(map[candidateKey]candidate)
	for _, c := range all.Found {
		if !jetDependsOn(c.Kind, src) {
			want[c.candidateKey] = c
		}
	}
	got := make(map[candidateKey]candidate)
	for _, c := range j.Found {
		if jetDependsOn(c.Kind, src) {
			return fmt.Errorf("Found contains %s depending on %s: %+v", c.Kind, src, c)
		}
		got[c.candidateKey] = c
	}
	if len(got) != len(want) {
		return fmt.Errorf("Found has %d independent candidates, want %d; got %+v, want %+v", len(got), len(want), got, want)
	}
	for k, w := range want {
		g, ok := got[k]
		if !ok {
			return fmt.Errorf("Found lacks independent candidate %+v", k)
		}
		if !reflect.DeepEqual(g, w) {
			return fmt.Errorf("independent candidate %+v changed: got %+v, want %+v", k, g, w)
		}
	}
	for _, kind := range jetExternalKinds {
		dep := jetDependsOn(kind, src)
		present := jetFrozenHasKind(j, kind)
		if dep && !present {
			return fmt.Errorf("Frozen lacks dependent kind %s: %+v", kind, j.Frozen)
		}
		if !dep && present {
			return fmt.Errorf("Frozen has independent kind %s: %+v", kind, j.Frozen)
		}
	}
	return nil
}

func jetJudgeDroppingFound(base func(judgeInput) judgement, kind Kind) func(judgeInput) judgement {
	return func(in judgeInput) judgement {
		j := base(in)
		out := judgement{Frozen: j.Frozen}
		for _, c := range j.Found {
			if c.Kind != kind {
				out.Found = append(out.Found, c)
			}
		}
		return out
	}
}

func jetJudgeDroppingFrozen(base func(judgeInput) judgement, kind Kind) func(judgeInput) judgement {
	return func(in judgeInput) judgement {
		j := base(in)
		out := judgement{Found: j.Found}
		for _, k := range j.Frozen {
			if k.Kind != kind {
				out.Frozen = append(out.Frozen, k)
			}
		}
		return out
	}
}

func jetCheckOrdering(j judgement) error {
	for i := 1; i < len(j.Found); i++ {
		a, b := j.Found[i-1].candidateKey, j.Found[i].candidateKey
		if a.Kind > b.Kind || (a.Kind == b.Kind && a.Key > b.Key) {
			return fmt.Errorf("Found not sorted: %+v before %+v", a, b)
		}
	}
	for i := 1; i < len(j.Frozen); i++ {
		a, b := j.Frozen[i-1], j.Frozen[i]
		if a.Kind > b.Kind || (a.Kind == b.Kind && a.Key > b.Key) {
			return fmt.Errorf("Frozen not sorted: %+v before %+v", a, b)
		}
		if a == b {
			return fmt.Errorf("Frozen has duplicate %+v", a)
		}
	}
	return nil
}

func jetCandidateMap(j judgement) map[candidateKey]candidate {
	out := make(map[candidateKey]candidate, len(j.Found))
	for _, c := range j.Found {
		out[c.candidateKey] = c
	}
	return out
}

func jetRunScene(t *testing.T, seed int64, scene *jetScene, plans []jetPlan) {
	t.Helper()
	if err := jetCheckClean(judgeExternal(scene.f.in)); err != nil {
		jetFail(t, seed, scene.f.in, "clean fixture: %v", err)
	}
	wantPlanCounts := make(map[Kind]int)
	totalPlans := 0
	for _, kind := range jetExternalKinds {
		count := 1
		switch kind {
		case KindBranchMissing:
			count = 2
		case KindRefLeftBehind:
			count = 5
		}
		wantPlanCounts[kind] = count
		totalPlans += count
	}
	wantFound := 0
	for _, p := range plans {
		wantFound += len(p.wants())
	}
	if len(plans) != totalPlans {
		jetFail(t, seed, scene.f.in, "plans = %d, want %d", len(plans), totalPlans)
	}
	planCounts := make(map[Kind]int)
	for _, p := range plans {
		planCounts[p.kind]++
	}
	for _, kind := range jetExternalKinds {
		if planCounts[kind] != wantPlanCounts[kind] {
			jetFail(t, seed, scene.f.in, "plans for %s = %d, want %d", kind, planCounts[kind], wantPlanCounts[kind])
		}
	}

	for _, p := range plans {
		single := jetCloneInput(scene.f.in)
		p.apply(&single)
		j := judgeExternal(single)
		if err := jetCheckWants(j, p.wants()); err != nil {
			jetFail(t, seed, single, "single mutation %s: %v", p.kind, err)
		}
		control := jetJudgeDroppingFound(judgeExternal, p.kind)
		if err := jetCheckWants(control(single), p.wants()); err == nil {
			jetFail(t, seed, single, "control for %s candidate: dropping it still passed", p.kind)
		}
	}

	all := jetCloneInput(scene.f.in)
	for _, p := range plans {
		p.apply(&all)
	}
	allJ := judgeExternal(all)
	if err := jetCheckOrdering(allJ); err != nil {
		jetFail(t, seed, all, "ordering: %v", err)
	}
	if len(allJ.Frozen) != 0 {
		jetFail(t, seed, all, "all mutations Frozen = %+v, want none", allJ.Frozen)
	}
	if len(allJ.Found) != wantFound {
		jetFail(t, seed, all, "all mutations Found = %+v, want %d candidates", allJ.Found, wantFound)
	}
	allMap := jetCandidateMap(allJ)
	for _, p := range plans {
		for _, want := range p.wants() {
			if _, ok := allMap[want]; !ok {
				jetFail(t, seed, all, "all mutations lack %+v; got %+v", want, allJ.Found)
			}
		}
	}
	if again := judgeExternal(jetCloneInput(all)); !reflect.DeepEqual(allJ, again) {
		jetFail(t, seed, all, "same input gives different output: %+v vs %+v", allJ, again)
	}

	for i, p := range plans {
		fixed := jetCloneInput(scene.f.in)
		for k, other := range plans {
			if k != i {
				other.apply(&fixed)
			}
		}
		fixedJ := judgeExternal(fixed)
		if len(fixedJ.Frozen) != 0 {
			jetFail(t, seed, fixed, "fixing %s Frozen = %+v, want none", p.kind, fixedJ.Frozen)
		}
		fixedMap := jetCandidateMap(fixedJ)
		wants := p.wants()
		if len(fixedMap) != len(allMap)-len(wants) {
			jetFail(t, seed, fixed, "fixing %s left %d candidates, want %d", p.kind, len(fixedMap), len(allMap)-len(wants))
		}
		removed := make(map[candidateKey]bool, len(wants))
		for _, want := range wants {
			removed[want] = true
			if _, ok := fixedMap[want]; ok {
				jetFail(t, seed, fixed, "fixing %s left candidate %+v", p.kind, want)
			}
		}
		for k, want := range allMap {
			if removed[k] {
				continue
			}
			got, ok := fixedMap[k]
			if !ok {
				jetFail(t, seed, fixed, "fixing %s removed other candidate %+v", p.kind, k)
			}
			if !reflect.DeepEqual(got, want) {
				jetFail(t, seed, fixed, "fixing %s changed candidate %+v: got %+v, want %+v", p.kind, k, got, want)
			}
		}
	}

	sources := []external.Source{external.SourceGitHub, external.SourceRemote, external.SourceClone}
	src := sources[scene.gen.rng.Intn(len(sources))]
	out := jetCloneInput(all)
	jetMakeUnavailable(&out, src, scene.gen.rng.Intn(4))
	outJ := judgeExternal(out)
	if err := jetCheckSource(outJ, allJ, src); err != nil {
		jetFail(t, seed, out, "source %s unavailable: %v", src, err)
	}

	for _, p := range plans {
		srcs := jetKindSources[p.kind]
		kindSrc := srcs[scene.gen.rng.Intn(len(srcs))]
		inK := jetCloneInput(all)
		jetMakeUnavailable(&inK, kindSrc, scene.gen.rng.Intn(4))
		jK := judgeExternal(inK)
		if err := jetCheckKindFrozen(jK, p.kind); err != nil {
			jetFail(t, seed, inK, "source %s unavailable for %s: %v", kindSrc, p.kind, err)
		}
		control := jetJudgeDroppingFrozen(judgeExternal, p.kind)
		if err := jetCheckKindFrozen(control(inK), p.kind); err == nil {
			jetFail(t, seed, inK, "control for %s frozen: dropping it still passed", p.kind)
		}
	}
}

func jetCheckRandomCoverage(t *testing.T, cov *jetCoverage) {
	t.Helper()
	checks := []struct {
		name string
		got  int
	}{
		{"a dispatched unit under a task", cov.dispatchedUnitUnderTask},
		{"a task completed after its units ended", cov.taskCompletedAfterUnits},
		{"a backfilled started event", cov.backfilledStarted},
		{"a backfilled submitted event", cov.backfilledSubmitted},
		{"a backfilled ending event", cov.backfilledEnding},
		{"a branch-missing on a backfilled unit", cov.missingBranchOnBackfill},
		{"a clean ReopenedAt before creation time", cov.reopenedBeforeCreation},
		{"a clean ReopenedAt after creation time", cov.reopenedAfterCreation},
		{"a clean ReopenedAt before the end time", cov.reopenedBeforeEnd},
		{"a clean ReopenedAt after the end time", cov.reopenedAfterEnd},
		{"issue-left-open planted with a ReopenedAt after creation and before the reference time", cov.leftOpenReopenedAfterCreation},
		{"issue-reopened planted with a ReopenedAt after the reference time and at or before the end time", cov.reopenedAtOrBeforeEnd},
		{"a tip differing from the submitted commit and reachable from it", cov.tipReachableFromBase},
		{"a tip reachable from the target", cov.tipReachableFromTarget},
		{"a tip with ChangedAt not after submission", cov.tipChangedNotAfterSubmit},
		{"a branch registered on an ended and an unfinished unit", cov.sharedBranchEndedAndOpen},
		{"the unit-dispatched issue state rule", cov.unitDispatchedRule},
		{"issue-left-open planted on a landed unit", cov.leftOpenOnLanded},
		{"issue-left-open planted on a completed task", cov.leftOpenOnCompletedTask},
		{"issue-reopened planted on a landed unit", cov.reopenedOnLanded},
		{"issue-reopened planted on a completed task", cov.reopenedOnCompletedTask},
		{"a unit that left a segment branch while still open", cov.leftSegmentScenario},
		{"an open unit with old work branch and ended work item branch", cov.openWorkScenario},
		{"two open units that switched away from a shared branch", cov.sharedOpenAwayScenario},
		{"a ref-left-behind mutation for a left segment branch", cov.leftSegmentPlan},
		{"a ref-left-behind mutation for an old work branch", cov.oldWorkBranchPlan},
		{"a ref-left-behind mutation for an ended work item branch", cov.workItemBranchPlan},
		{"a ref-left-behind mutation for two open units sharing an unused branch", cov.sharedOpenAwayPlan},
	}
	for _, c := range checks {
		if c.got == 0 {
			t.Errorf("random scenes never include %s", c.name)
		}
	}
	if len(cov.stateLabels) < 2 {
		t.Errorf("random scenes use %d distinct state labels, want at least 2", len(cov.stateLabels))
	}
	if len(cov.stateBys) < 2 {
		t.Errorf("random scenes use %d distinct issue-state recipients, want at least 2", len(cov.stateBys))
	}
	if cov.workItems == 0 {
		t.Errorf("random scenes have no work items")
	}
	if cov.workItemIssues != 0 {
		t.Errorf("%d generated work items have an issue, want none", cov.workItemIssues)
	}
}

// TestJudgeExternalRandom checks that consistent random scenes have no candidate,
// each single inconsistency adds only its candidate, fixing it removes only that
// candidate, unavailable sources freeze exactly the dependent kinds, and the
// fixed seeds cover the ledger and rule situations the checks rely on.
func TestJudgeExternalRandom(t *testing.T) {
	t.Parallel()
	type job struct {
		seed  int64
		scene *jetScene
		plans []jetPlan
	}
	jobs := make([]job, 0, jetSeeds)
	total := newJetCoverage()
	for i := 0; i < jetSeeds; i++ {
		seed := int64(1000 + i*17)
		scene := jetBuildScene(seed)
		plans, err := jetPlans(scene)
		if err != nil {
			t.Fatalf("seed %d: build plans: %v", seed, err)
		}
		total.add(scene.coverage)
		jobs = append(jobs, job{seed: seed, scene: scene, plans: plans})
	}
	jetCheckRandomCoverage(t, total)
	for _, j := range jobs {
		j := j
		t.Run(fmt.Sprintf("seed-%d", j.seed), func(t *testing.T) {
			t.Parallel()
			jetRunScene(t, j.seed, j.scene, j.plans)
		})
	}
}

// TestJudgeExternalRandomDeterministic checks that every fixed seed builds the
// same judgeInput on repeated calls so a reported seed reproduces its scene.
func TestJudgeExternalRandomDeterministic(t *testing.T) {
	t.Parallel()
	for i := 0; i < jetSeeds; i++ {
		seed := int64(1000 + i*17)
		base := jetBuildScene(seed).f.in
		for repeat := 0; repeat < 5; repeat++ {
			again := jetBuildScene(seed).f.in
			if !reflect.DeepEqual(base, again) {
				t.Fatalf("seed %d build %d differs from the first build", seed, repeat)
			}
		}
	}
}

func jetKeySignature(j judgement) []string {
	out := make([]string, len(j.Found))
	for i, c := range j.Found {
		out[i] = fmt.Sprintf("%s:%s", c.Kind, c.Key)
	}
	return out
}

func jetFrozenSignature(j judgement) []string {
	out := make([]string, len(j.Frozen))
	for i, k := range j.Frozen {
		out[i] = fmt.Sprintf("%s:%s", k.Kind, k.Key)
	}
	return out
}

// TestJudgeExternalCombine checks sorting, de-duplication, determinism and that
// judgeExternal returns exactly the union of the four component judgements.
func TestJudgeExternalCombine(t *testing.T) {
	t.Parallel()
	scene := jetBuildScene(1000)
	plans, err := jetPlans(scene)
	if err != nil {
		t.Fatalf("seed 1000: build plans: %v", err)
	}
	all := jetCloneInput(scene.f.in)
	for _, p := range plans {
		p.apply(&all)
	}
	mixed := jetCloneInput(all)
	delete(mixed.Facts.ReadAt, external.SourceGitHub)
	for k, v := range mixed.Reach {
		if !v {
			delete(mixed.Reach, k)
		}
	}

	got := judgeExternal(mixed)
	x := newJudgeIndex(mixed)
	parts := []judgement{
		judgeIssues(mixed, x),
		judgeRefs(mixed, x),
		judgeCommits(mixed, x),
		judgeOrigins(mixed, x),
	}
	var union judgement
	for _, p := range parts {
		union.Found = append(union.Found, p.Found...)
		union.Frozen = append(union.Frozen, p.Frozen...)
	}
	sort.SliceStable(union.Found, func(i, j int) bool {
		if union.Found[i].Kind != union.Found[j].Kind {
			return union.Found[i].Kind < union.Found[j].Kind
		}
		return union.Found[i].Key < union.Found[j].Key
	})
	sort.SliceStable(union.Frozen, func(i, j int) bool {
		if union.Frozen[i].Kind != union.Frozen[j].Kind {
			return union.Frozen[i].Kind < union.Frozen[j].Kind
		}
		return union.Frozen[i].Key < union.Frozen[j].Key
	})
	if !reflect.DeepEqual(got, union) {
		t.Fatalf("judgeExternal = %+v, want union %+v", got, union)
	}
	if again := judgeExternal(jetCloneInput(mixed)); !reflect.DeepEqual(got, again) {
		t.Fatalf("same input gives different output: %+v vs %+v", got, again)
	}

	if err := jetCheckOrdering(got); err != nil {
		t.Errorf("ordering: %v", err)
	}
	found := jetKeySignature(got)
	frozen := jetFrozenSignature(got)
	if len(found) != 3 {
		t.Errorf("Found = %v, want three candidates", found)
	}
	if len(frozen) != 15 {
		t.Errorf("Frozen = %v, want fifteen keys", frozen)
	}
	if len(found) == 3 &&
		(!strings.HasPrefix(found[0], "branch-missing:") || !strings.HasPrefix(found[1], "branch-missing:") || !strings.HasPrefix(found[2], "target-commit-unrecorded:")) {
		t.Errorf("Found kinds = %v, want two branch-missing then target-commit-unrecorded", found)
	}
}
