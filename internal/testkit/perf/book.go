// Package perf builds large ledgers for performance tests and measures queries.
package perf

import (
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"net/http"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core/coretest"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/testkit"
)

// Size describes the requested ledger dimensions.
type Size struct {
	Projects int
	Items    int
	Events   int
}

// Full is the ledger size used for performance measurements.
var Full = Size{Projects: 4, Items: 10_000, Events: 100_000}

// Book is a built ledger with its running service and the distinctive items
// used by performance tests.
type Book struct {
	// H is a Harness with every module assembled and Settle already called.
	H *testkit.Harness
	// Projects holds project full names; the first project is the largest.
	Projects []string
	// Sessions holds sessions all registered in the first project; each one
	// also owns items in the other projects.
	Sessions []*testkit.FakeSession
	// Unit is the item reference of an open unit with the most events.
	Unit string
	// Task is the item reference of an open task with the most units.
	Task string
}

const (
	buildSeed        = 57
	requestBodyLimit = 1 << 20
	// Leave room in the body budget for the MCP envelope around the tool body.
	batchBodyLimit = requestBodyLimit - 1024
	// Keep each tool call well inside the default client call timeout, ten
	// seconds widened by coretest.Scale.
	maxBatchItems = 512
	// The first reconcile check over a performance ledger can exceed ten seconds.
	buildTimeout = 60 * time.Second
)

func buildHarnessTimeout() time.Duration {
	return coretest.Scale(buildTimeout)
}

const (
	normalUnitEvents  = 15
	fullMinimalEvents = 6
	compactMinimal    = 2
	fullOpenEvents    = 15
	compactOpenEvents = 8
)

// Build registers a deterministic ledger of at least the requested size using
// the service tools. The item count is exact, the event count is between
// s.Events and 101% of s.Events including deleted events, and the returned
// Harness has every module assembled and settled with a sixty-second base
// timeout scaled by coretest.Scale.
func Build(t testing.TB, s Size) *Book {
	t.Helper()
	start := time.Now()
	rng := rand.New(rand.NewSource(buildSeed)) //nolint:gosec // Deterministic fixture generation uses a fixed seed.
	plan, err := newBookPlan(s, rng)
	if err != nil {
		t.Fatalf("perf: invalid Size %+v: %v", s, err)
	}

	h := testkit.NewHarness(t,
		testkit.UpTo(notify.ModuleName),
		testkit.WithTimeout(buildHarnessTimeout()),
		testkit.WithConfig(func(c *host.Config) {
			// Clock advances over sixty days would otherwise run external
			// observation and reconcile rounds after almost every batch.
			c.External.PollInterval = 365 * 24 * time.Hour
			c.Reconcile.Interval = 365 * 24 * time.Hour
		}),
	)
	h.Start()

	projectNames := make([]string, len(plan.projects))
	for i, p := range plan.projects {
		projectNames[i] = p.name
		h.Register(p.name)
	}

	sessionNames := make([]string, plan.sessionCount)
	sessions := make([]*testkit.FakeSession, plan.sessionCount)
	for i := range sessions {
		if i == 0 {
			sessionNames[i] = "architect"
		} else {
			sessionNames[i] = fmt.Sprintf("engineer-%d", i)
		}
		sessions[i] = h.Session(projectNames[0], sessionNames[i])
	}
	h.Settle()

	t.Logf("perf: registering ledger with modules up to %s", notify.ModuleName)
	b := &ledgerBuilder{
		t:           t,
		h:           h,
		plan:        plan,
		sessions:    sessions,
		sessionName: sessionNames,
		ids:         make(map[string]int64, len(plan.allItems)),
		deleteIDs:   make(map[string]int64),
		pendingIDs:  make([]int64, plan.pendCount),
	}
	b.run()

	t.Logf("perf: built %d projects, %d items and %d events in %s",
		s.Projects, s.Items, s.Events+plan.deleteCount, time.Since(start))
	ids := b.ids
	book := &Book{
		H:        h,
		Projects: projectNames,
		Sessions: sessions,
		Unit:     strconv.FormatInt(ids[plan.bookUnit.key], 10),
		Task:     strconv.FormatInt(ids[plan.bookTask.key], 10),
	}
	return book
}

type itemKind string

const (
	kindTask     itemKind = "task"
	kindUnit     itemKind = "unit"
	kindWorkItem itemKind = "work-item"
)

type stepPlan struct {
	event      string
	note       string
	assignee   int // session index, or -1
	tail       bool
	index      int // 1-based position after creation
	token      bool
	tokenValue float64
}

type itemPlan struct {
	key          string
	project      int
	kind         itemKind
	localIndex   int
	globalIndex  int
	owner        int
	assignee     int
	parent       *itemPlan
	open         bool
	hub          bool
	bookUnit     bool
	bookTask     bool
	steps        []stepPlan
	cycleCount   int
	targetEvents int
	minimal      bool
	dep          bool
	depTarget    *itemPlan
	depUntil     string
	depReason    string
	deleteTarget bool
	token        bool
	tokenValue   float64
}

type projectPlan struct {
	name        string
	tasks       []*itemPlan
	units       []*itemPlan
	workitems   []*itemPlan
	openTasks   []*itemPlan
	openUnits   []*itemPlan
	openWork    []*itemPlan
	allItems    []*itemPlan
	maxPerTask  int
	minimalUnit *itemPlan
}

type bookPlan struct {
	size         Size
	sessionCount int
	projects     []*projectPlan
	allTasks     []*itemPlan
	allUnits     []*itemPlan
	allWork      []*itemPlan
	allItems     []*itemPlan
	normalEnded  []*itemPlan
	openUnits    []*itemPlan
	hub          *itemPlan
	bookUnit     *itemPlan
	bookTask     *itemPlan
	depUnits     []*itemPlan
	endedTasks   []*itemPlan
	toggleCount  int
	tokenCount   int
	deleteCount  int
	pendCount    int
	decCount     int
	unresolved   int
	nonItemPend  int
	nonItemDec   int
	rng          *rand.Rand
}

func validateBuildSize(s Size) error {
	rng := rand.New(rand.NewSource(buildSeed)) //nolint:gosec // Deterministic fixture validation uses a fixed seed.
	_, err := newBookPlan(s, rng)
	return err
}

func newBookPlan(s Size, rng *rand.Rand) (*bookPlan, error) {
	if s.Projects < 1 {
		return nil, fmt.Errorf("Size.Projects must be at least 1, got %d", s.Projects)
	}
	if s.Items < 25 {
		return nil, fmt.Errorf("Size.Items must be at least 25, got %d", s.Items)
	}
	if s.Events < s.Items {
		return nil, fmt.Errorf("Size.Events must be at least Size.Items (%d), got %d", s.Items, s.Events)
	}
	scale := float64(s.Items) / float64(Full.Items)
	p := &bookPlan{
		size:         s,
		sessionCount: maxInt(1, int(math.Round(10*scale))),
		rng:          rng,
		pendCount:    maxInt(1, int(math.Round(500*scale))),
		decCount:     maxInt(1, int(math.Round(500*scale))),
		unresolved:   maxInt(1, int(math.Round(50*scale))),
		nonItemPend:  maxInt(1, int(math.Round(50*scale))),
		nonItemDec:   maxInt(1, int(math.Round(50*scale))),
	}
	if p.sessionCount > s.Items {
		p.sessionCount = s.Items
	}
	if p.unresolved > p.pendCount {
		p.unresolved = p.pendCount
	}
	if p.nonItemPend > p.pendCount {
		p.nonItemPend = p.pendCount
	}
	if p.nonItemDec > p.decCount {
		p.nonItemDec = p.decCount
	}

	projectItems := splitProjects(s.Items, s.Projects)
	globalItem := 0
	globalTask := 0
	globalUnit := 0
	globalWork := 0
	for pi, itemCount := range projectItems {
		proj := &projectPlan{name: fmt.Sprintf("perf/project-%d", pi+1)}
		tasks, units, work := splitKinds(itemCount)
		if tasks < 1 || units < 1 || work < 1 {
			return nil, fmt.Errorf("project %d has %d items, but tasks, units and work items need at least 3 items", pi, itemCount)
		}
		proj.maxPerTask = (units + tasks - 1) / tasks

		proj.tasks = make([]*itemPlan, tasks)
		for i := 0; i < tasks; i++ {
			it := &itemPlan{
				key:         fmt.Sprintf("p%d-task-%d", pi, i),
				project:     pi,
				kind:        kindTask,
				localIndex:  i,
				globalIndex: globalItem,
				owner:       i % p.sessionCount,
			}
			globalItem++
			globalTask++
			proj.tasks[i] = it
		}
		proj.units = make([]*itemPlan, units)
		for i := 0; i < units; i++ {
			it := &itemPlan{
				key:         fmt.Sprintf("p%d-unit-%d", pi, i),
				project:     pi,
				kind:        kindUnit,
				localIndex:  i,
				globalIndex: globalItem,
				owner:       i % p.sessionCount,
				parent:      proj.tasks[i%tasks],
			}
			globalItem++
			globalUnit++
			proj.units[i] = it
		}

		openTarget := openItemTarget(pi, scale)
		if openTarget >= itemCount {
			openTarget = itemCount - 1
		}
		if openTarget < 1 {
			openTarget = 1
		}
		openUnitsTarget := 1
		if openTarget >= 3 {
			openUnitsTarget = maxInt(1, int(math.Round(float64(openTarget)*0.30)))
		} else if openTarget == 1 {
			openUnitsTarget = 1
		}
		if openUnitsTarget > units {
			openUnitsTarget = units
		}
		// The hub unit lives under an ended task when possible so open tasks
		// only contain open units plus normal ended units.
		hubTaskIndex := -1
		if pi == 0 {
			candidate := int(math.Ceil(float64(openUnitsTarget) / float64(proj.maxPerTask)))
			if candidate < 1 {
				candidate = 1
			}
			if candidate < tasks {
				hubTaskIndex = candidate
			} else {
				hubTaskIndex = tasks - 1
			}
		}
		openTaskCount := (openUnitsTarget + proj.maxPerTask - 1) / proj.maxPerTask
		if pi == 0 && hubTaskIndex >= 0 && hubTaskIndex < openTaskCount {
			openTaskCount = hubTaskIndex + 1
		}
		if openTaskCount < 1 {
			openTaskCount = 1
		}
		if openTaskCount > tasks {
			openTaskCount = tasks
		}
		if openUnitsTarget+openTaskCount > openTarget {
			openUnitsTarget = maxInt(1, openTarget-openTaskCount)
		}
		openWorkTarget := openTarget - openUnitsTarget - openTaskCount
		if openWorkTarget < 0 {
			openWorkTarget = 0
		}
		if openWorkTarget > work {
			openWorkTarget = work
		}
		requiredUnits := openUnitsTarget + 1
		if pi == 0 {
			requiredUnits++
		}
		if units < requiredUnits {
			minItems := itemCount + 1
			for ; ; minItems++ {
				_, candidateUnits, candidateWork := splitKinds(minItems)
				if candidateUnits >= requiredUnits && candidateWork >= 1 {
					break
				}
			}
			hubLabel := ""
			if pi == 0 {
				hubLabel = ", and the hub unit"
			}
			return nil, fmt.Errorf("project %d has %d items and %d units; it needs at least %d items to provide %d units (open units, a unit to parent ended work items%s)",
				pi, itemCount, units, minItems, requiredUnits, hubLabel)
		}
		for i := 0; i < openTaskCount; i++ {
			proj.tasks[i].open = true
			proj.openTasks = append(proj.openTasks, proj.tasks[i])
		}

		var hub *itemPlan
		if pi == 0 {
			hub = proj.units[hubTaskIndex]
			hub.hub = true
			p.hub = hub
		}
		openSlots := make([][]*itemPlan, openTaskCount)
		for ui := 0; ui < units; ui++ {
			unit := proj.units[ui]
			taskIdx := ui % tasks
			if taskIdx < openTaskCount && unit != hub {
				openSlots[taskIdx] = append(openSlots[taskIdx], unit)
			}
		}
		selected := 0
		slotCursor := make([]int, openTaskCount)
		for selected < openUnitsTarget {
			progress := false
			for ti := 0; ti < openTaskCount && selected < openUnitsTarget; ti++ {
				if slotCursor[ti] < len(openSlots[ti]) {
					unit := openSlots[ti][slotCursor[ti]]
					slotCursor[ti]++
					unit.open = true
					proj.openUnits = append(proj.openUnits, unit)
					selected++
					progress = true
				}
			}
			if !progress {
				break
			}
		}
		if selected < openUnitsTarget {
			return nil, fmt.Errorf("project %d selected %d open units, want %d; increase Size.Items so open tasks contain enough units", pi, selected, openUnitsTarget)
		}
		// Assign balanced owners and assignees to open waiters.
		for _, unit := range proj.openUnits {
			unit.owner = len(p.openUnits) % p.sessionCount
			unit.assignee = unit.owner
			p.openUnits = append(p.openUnits, unit)
		}
		for _, unit := range proj.units {
			if !unit.open && !unit.hub {
				unit.assignee = unit.owner
			}
		}
		if hub != nil {
			hub.owner = 0
			hub.assignee = 0
		}
		// Pick a short, valid completed unit to parent ended work items.
		for i := len(proj.units) - 1; i >= 0; i-- {
			unit := proj.units[i]
			if unit.open || unit.hub {
				continue
			}
			unit.minimal = true
			unit.assignee = unit.owner
			proj.minimalUnit = unit
			break
		}
		if proj.minimalUnit == nil {
			return nil, fmt.Errorf("project %d has no unit available as a work item parent; it needs at least %d units", pi, openUnitsTarget+1)
		}

		proj.workitems = make([]*itemPlan, work)
		for i := 0; i < work; i++ {
			it := &itemPlan{
				key:         fmt.Sprintf("p%d-work-%d", pi, i),
				project:     pi,
				kind:        kindWorkItem,
				localIndex:  i,
				globalIndex: globalItem,
				owner:       i % p.sessionCount,
			}
			globalItem++
			globalWork++
			proj.workitems[i] = it
		}
		for i, wi := range proj.workitems {
			if i < openWorkTarget {
				wi.open = true
				wi.parent = proj.openUnits[i%len(proj.openUnits)]
				proj.openWork = append(proj.openWork, wi)
			} else {
				wi.parent = proj.minimalUnit
			}
		}

		proj.allItems = append(proj.allItems, proj.tasks...)
		proj.allItems = append(proj.allItems, proj.units...)
		proj.allItems = append(proj.allItems, proj.workitems...)
		p.projects = append(p.projects, proj)
		p.allTasks = append(p.allTasks, proj.tasks...)
		p.allUnits = append(p.allUnits, proj.units...)
		p.allWork = append(p.allWork, proj.workitems...)
		p.allItems = append(p.allItems, proj.allItems...)
	}

	if globalItem != s.Items || globalTask+globalUnit+globalWork != s.Items {
		return nil, fmt.Errorf("planned %d items, want %d", globalItem, s.Items)
	}

	// The first project has the largest number of items.
	p.bookTask = p.projects[0].tasks[0]
	p.bookTask.bookTask = true
	for _, unit := range p.projects[0].openUnits {
		if unit.parent == p.bookTask {
			p.bookUnit = unit
			unit.bookUnit = true
			break
		}
	}
	if p.bookUnit == nil {
		return nil, fmt.Errorf("no open unit under the book task; increase Size.Items")
	}
	if p.hub == nil {
		return nil, fmt.Errorf("no hub unit was selected")
	}

	for _, proj := range p.projects {
		for _, unit := range proj.units {
			if !unit.open && !unit.hub && !unit.minimal {
				p.normalEnded = append(p.normalEnded, unit)
			}
		}
		for _, task := range proj.tasks {
			if !task.open {
				p.endedTasks = append(p.endedTasks, task)
			}
		}
	}

	// Notification hub toggles: every open waiter receives one notification
	// per toggle, so pick an even count that covers the scaled notification
	// target for the weakest session.
	notificationTarget := maxInt(1, int(math.Round(300*scale)))
	minWaiters := len(p.openUnits) / p.sessionCount
	if minWaiters < 1 {
		minWaiters = 1
	}
	need := (notificationTarget + minWaiters - 1) / minWaiters
	if need < 1 {
		need = 1
	}
	if need%2 == 1 {
		need++
	}
	for need*minWaiters < notificationTarget {
		need += 2
	}
	p.toggleCount = need

	// Compute exact target event rows: s.Events existing rows plus a small
	// deletion margin, so both total and live event counts satisfy the bound.
	p.deleteCount = deleteCountForEvents(s.Events)
	targetRows := s.Events + p.deleteCount
	if targetRows*100 > s.Events*101 {
		return nil, fmt.Errorf("Size.Events must be at least 100 so a required deleted event stays within 1%% of Size.Events, got %d", s.Events)
	}

	tasksRows := len(p.allTasks) + len(p.endedTasks)
	workTotal := len(p.allWork)
	workEnded := 0
	for _, wi := range p.allWork {
		if !wi.open {
			workEnded++
		}
	}
	if workEnded == 0 {
		return nil, fmt.Errorf("no ended work items; increase Size.Items")
	}
	if p.deleteCount > workEnded {
		maxEvents := int(math.Floor(float64(workEnded) / 0.0095))
		return nil, fmt.Errorf("Size.Events %d requires %d deletions but Size.Items %d provides only %d ended work items; use Size.Events at most %d",
			s.Events, p.deleteCount, s.Items, workEnded, maxEvents)
	}
	// Every ended work item needs one cycle and each deletion target needs a
	// second cycle, so the unit allocation cannot take these rows away.
	workRowsMin := workTotal + 2*(workEnded+p.deleteCount)

	// Units get fifteen events each: one returned rework cycle followed by a
	// clean submission, with non-status replanned events filling the rest.
	// Smaller ledgers shorten other open, book and minimal units first so the
	// event budget still fits every category.
	minimalUnits := 0
	otherOpenUnits := 0
	for _, unit := range p.allUnits {
		switch {
		case unit.minimal:
			minimalUnits++
		case unit.bookUnit:
		case unit.open:
			otherOpenUnits++
		}
	}
	scaledBookTarget := maxInt(1, int(math.Round(200*scale)))
	otherOpenTarget := fullOpenEvents
	bookTarget := maxInt(scaledBookTarget, compactOpenEvents)
	if otherOpenUnits > 0 {
		bookTarget = maxInt(bookTarget, otherOpenTarget+1)
	}
	if len(p.normalEnded)*2 <= len(p.allUnits) {
		bookTarget = maxInt(bookTarget, normalUnitEvents)
	}
	minimalTarget := fullMinimalEvents
	unitRowsForTargets := func(otherOpen, book, minimal int) int {
		return 6 + p.toggleCount +
			normalUnitEvents*len(p.normalEnded) +
			minimal*minimalUnits +
			otherOpen*otherOpenUnits +
			book
	}
	unitRowsFor := func() int {
		return unitRowsForTargets(otherOpenTarget, bookTarget, minimalTarget)
	}
	bookMinFor := func(otherOpen int) int {
		limit := maxInt(scaledBookTarget, compactOpenEvents)
		if otherOpenUnits > 0 {
			limit = maxInt(limit, otherOpen+1)
		}
		if len(p.normalEnded)*2 <= len(p.allUnits) {
			limit = maxInt(limit, normalUnitEvents)
		}
		return limit
	}
	minEventsForPlan := func() int {
		minUnitRows := unitRowsForTargets(compactOpenEvents, bookMinFor(compactOpenEvents), compactMinimal)
		for events := maxInt(100, s.Items); ; events++ {
			d := deleteCountForEvents(events)
			if (events+d)*100 > events*101 || d > workEnded {
				continue
			}
			workRowsMinForEvents := workTotal + 2*(workEnded+d)
			workRows := events + d - tasksRows - minUnitRows
			if workRows < workRowsMinForEvents {
				continue
			}
			if workRows%2 != workTotal%2 {
				if len(p.normalEnded) == 0 {
					continue
				}
				workRows--
				if workRows < workRowsMinForEvents {
					continue
				}
			}
			return events
		}
	}
	unitRowsBudget := targetRows - tasksRows - workRowsMin
	if unitRowsFor() > unitRowsBudget {
		otherOpenTarget = compactOpenEvents
	}
	if unitRowsFor() > unitRowsBudget {
		bookTarget = bookMinFor(otherOpenTarget)
	}
	if unitRowsFor() > unitRowsBudget {
		minimalTarget = compactMinimal
	}
	if unitRowsFor() > unitRowsBudget {
		return nil, fmt.Errorf("Size.Events %d leaves %d unit event rows, need %d; Size.Events must be at least %d",
			s.Events, unitRowsBudget, unitRowsFor(), minEventsForPlan())
	}
	for _, unit := range p.allUnits {
		switch {
		case unit.hub:
		case unit.bookUnit:
			unit.targetEvents = bookTarget
		case unit.minimal:
			unit.targetEvents = minimalTarget
		case unit.open:
			unit.targetEvents = otherOpenTarget
		default:
			unit.targetEvents = normalUnitEvents
		}
	}

	unitRows := p.unitRows()
	workRows := targetRows - tasksRows - unitRows
	if workRows < workRowsMin {
		return nil, fmt.Errorf("only %d work item event rows fit after %d task and %d unit rows, need at least %d; Size.Events must be at least %d",
			workRows, tasksRows, unitRows, workRowsMin, minEventsForPlan())
	}
	if workRows%2 != workTotal%2 {
		// Adjust one normal unit by one replanned event to flip the parity of
		// work item rows, which are always odd per work item.
		if len(p.normalEnded) == 0 {
			return nil, fmt.Errorf("no normal ended unit is available to adjust event parity; Size.Events must be at least %d", minEventsForPlan())
		}
		p.normalEnded[0].targetEvents++
		unitRows++
		workRows = targetRows - tasksRows - unitRows
	}
	if workRows < workRowsMin || workRows%2 != workTotal%2 {
		return nil, fmt.Errorf("work item event rows %d cannot be split across %d work items; Size.Events must be at least %d", workRows, workTotal, minEventsForPlan())
	}
	totalCycles := (workRows - workTotal) / 2
	baseK := totalCycles / workEnded
	remK := totalCycles % workEnded
	if baseK < 1 {
		return nil, fmt.Errorf("work item event rows %d leave only %d cycle steps for %d work items; Size.Events must be at least %d",
			workRows, totalCycles, workEnded, minEventsForPlan())
	}
	endedWorkOrdinal := 0
	for _, wi := range p.allWork {
		if wi.open {
			continue
		}
		wi.cycleCount = baseK
		if endedWorkOrdinal < remK {
			wi.cycleCount++
		}
		endedWorkOrdinal++
	}

	// Build event sequences after counts are final.
	for _, unit := range p.allUnits {
		if unit.hub {
			unit.steps = hubSteps(unit, p.toggleCount)
			continue
		}
		unit.steps = unitSteps(unit)
	}
	for _, wi := range p.allWork {
		if wi.open {
			continue
		}
		wi.steps = workItemSteps(wi.cycleCount)
	}

	// Pick token reporting units and attach the metric to their final step.
	p.tokenCount = maxInt(1, int(math.Round(2000*scale)))
	if p.tokenCount > len(p.normalEnded) {
		p.tokenCount = len(p.normalEnded)
	}
	for i := 0; i < p.tokenCount; i++ {
		unit := p.normalEnded[i]
		unit.token = true
		unit.tokenValue = float64(500 + p.rng.Intn(4500))
		last := &unit.steps[len(unit.steps)-1]
		last.token = true
		last.tokenValue = unit.tokenValue
	}
	// Prefer non-final work item events in the last project as deletion targets
	// and fall back to earlier projects when that project has too few; the final
	// full-ledger reconcile check covers every project.
	lastProject := len(p.projects) - 1
	deleteTargetCount := 0
	for pass := 0; pass < 2 && deleteTargetCount < p.deleteCount; pass++ {
		for _, wi := range p.allWork {
			if deleteTargetCount >= p.deleteCount {
				break
			}
			if wi.open || wi.cycleCount < 2 {
				continue
			}
			if pass == 0 && wi.project != lastProject {
				continue
			}
			if pass == 1 && wi.project == lastProject {
				continue
			}
			wi.deleteTarget = true
			deleteTargetCount++
		}
	}
	if deleteTargetCount < p.deleteCount {
		return nil, fmt.Errorf("only %d work items can be deletion targets, want %d; reduce Size.Events or increase Size.Items",
			deleteTargetCount, p.deleteCount)
	}

	// Choose dependencies: every open unit waits on the hub, and about thirty
	// percent of all units have a dependency including cross-project and unmet
	// cases.
	depCount := maxInt(1, int(math.Round(0.30*float64(len(p.allUnits)))))
	remainingDeps := depCount - len(p.openUnits)
	if remainingDeps < 0 {
		remainingDeps = 0
	}
	if remainingDeps > len(p.normalEnded) {
		remainingDeps = len(p.normalEnded)
	}
	var endedDepUnits []*itemPlan
	if remainingDeps > 0 {
		normal := p.normalEnded
		for j := 0; j < remainingDeps; j++ {
			idx := j * len(normal) / remainingDeps
			endedDepUnits = append(endedDepUnits, normal[idx])
		}
	}
	// Ensure cross-project dependencies exist when there is more than one
	// project.
	if len(p.projects) > 1 && len(endedDepUnits) > 0 {
		hasOther := false
		for _, unit := range endedDepUnits {
			if unit.project > 0 {
				hasOther = true
				break
			}
		}
		if !hasOther {
			selected := make(map[string]bool, len(endedDepUnits))
			for _, unit := range endedDepUnits {
				selected[unit.key] = true
			}
			var replacement *itemPlan
			for _, unit := range p.normalEnded {
				if unit.project > 0 && !selected[unit.key] {
					replacement = unit
					break
				}
			}
			if replacement != nil {
				endedDepUnits[len(endedDepUnits)-1] = replacement
			}
		}
	}
	normalEndedInProject := make([][]*itemPlan, len(p.projects))
	for _, unit := range p.normalEnded {
		normalEndedInProject[unit.project] = append(normalEndedInProject[unit.project], unit)
	}
	unitRank := func(unit *itemPlan) int {
		return len(p.allTasks) + unit.globalIndex
	}
	endedTaskForProject := func(project int) *itemPlan {
		for _, task := range p.endedTasks {
			if task.project == project {
				return task
			}
		}
		return p.endedTasks[0]
	}
	earlierNormal := func(rank int) []*itemPlan {
		var out []*itemPlan
		for _, unit := range p.normalEnded {
			if unitRank(unit) < rank {
				out = append(out, unit)
			}
		}
		return out
	}
	for _, unit := range p.openUnits {
		unit.dep = true
		unit.depTarget = p.hub
		unit.depUntil = "approved"
		unit.depReason = "waits for hub approval"
	}
	crossUnmetAssigned := false
	for _, unit := range endedDepUnits {
		unit.dep = true
		if len(p.projects) > 1 && unit.project > 0 && !crossUnmetAssigned {
			if targets := normalEndedInProject[0]; len(targets) > 0 {
				unit.depTarget = targets[0]
				unit.depUntil = "landed"
				unit.depReason = "waits for cross-project landing"
				crossUnmetAssigned = true
				continue
			}
		}
		if len(p.projects) > 1 && unit.project > 0 {
			// Second cross-project dependency is met through a completed task.
			crossTarget := endedTaskForProject(0)
			if crossTarget != nil && crossTarget.project != unit.project {
				unit.depTarget = crossTarget
				unit.depUntil = "completed"
				unit.depReason = "waits for cross-project task completion"
				continue
			}
		}
		candidates := earlierNormal(unitRank(unit))
		if len(candidates) > 0 && p.rng.Intn(7) == 3 {
			unit.depTarget = candidates[p.rng.Intn(len(candidates))]
			unit.depUntil = "landed"
			unit.depReason = "waits for landing to finish"
			continue
		}
		if len(candidates) > 0 {
			unit.depTarget = candidates[p.rng.Intn(len(candidates))]
			unit.depUntil = "approved"
			unit.depReason = "waits for approval"
			continue
		}
		target := endedTaskForProject(unit.project)
		if target == nil {
			target = p.allTasks[0]
		}
		unit.depTarget = target
		unit.depUntil = "completed"
		unit.depReason = "waits for task completion"
	}
	p.depUnits = append(p.depUnits, p.openUnits...)
	p.depUnits = append(p.depUnits, endedDepUnits...)
	return p, nil
}

func deleteCountForEvents(events int) int {
	count := int(math.Round(float64(events) * 0.0095))
	if count < 1 {
		count = 1
	}
	return count
}

// earlyEndedTasks returns the ended tasks of an earlier project that can be
// completed before the final project is built. The task holding the hub waits
// until the hub unit ends.
func earlyEndedTasks(p *bookPlan, project int) []*itemPlan {
	var out []*itemPlan
	for _, task := range p.endedTasks {
		if task.project != project {
			continue
		}
		if p.hub != nil && p.hub.parent != nil && task == p.hub.parent {
			continue
		}
		out = append(out, task)
	}
	return out
}

// finalEndedTasks returns the ended tasks completed at the end of the build:
// every ended task of the last project and the task holding the hub, when it
// ended. Earlier projects' other ended tasks were completed by
// earlyEndedTasks.
func finalEndedTasks(p *bookPlan, lastProject int) []*itemPlan {
	var out []*itemPlan
	for _, task := range p.endedTasks {
		if task.project == lastProject || (p.hub != nil && p.hub.parent != nil && task == p.hub.parent) {
			out = append(out, task)
		}
	}
	return out
}

func (p *bookPlan) unitRows() int {
	rows := 0
	for _, unit := range p.allUnits {
		if unit.hub {
			rows += 6 + p.toggleCount
			continue
		}
		rows += unit.targetEvents
	}
	return rows
}

func newStep(event, note string) stepPlan {
	return stepPlan{event: event, note: note, assignee: -1}
}

func unitSteps(unit *itemPlan) []stepPlan {
	steps := []stepPlan{{event: "dispatched", assignee: unit.assignee}}
	if unit.minimal {
		if unit.targetEvents <= compactMinimal {
			steps = []stepPlan{newStep("completed", "")}
			reindexSteps(steps)
			return steps
		}
		steps = append(steps,
			newStep("started", ""),
			newStep("submitted", "submitted for review"),
			newStep("approved", ""),
			newStep("completed", ""),
		)
		reindexSteps(steps)
		return steps
	}
	steps = append(steps,
		newStep("started", ""),
		newStep("submitted", "submitted for review"),
		newStep("returned", "changes requested"),
		newStep("started", ""),
		newStep("submitted", "submitted for review"),
		newStep("approved", ""),
	)
	if unit.open {
		steps[len(steps)-2].tail = true
		steps[len(steps)-2].note = "final review"
		steps[len(steps)-1].tail = true
	} else {
		steps = append(steps, newStep("completed", ""))
	}
	fillers := unit.targetEvents - (1 + len(steps))
	if fillers < 0 {
		fillers = 0
	}
	fillerSteps := make([]stepPlan, 0, fillers)
	for i := 0; i < fillers; i++ {
		fillerSteps = append(fillerSteps, newStep("replanned", fmt.Sprintf("plan adjusted %d", i+1)))
	}
	if len(fillerSteps) > 0 {
		combined := make([]stepPlan, 0, len(fillerSteps)+len(steps))
		combined = append(combined, steps[0])
		combined = append(combined, fillerSteps...)
		combined = append(combined, steps[1:]...)
		steps = combined
	}
	reindexSteps(steps)
	return steps
}

func hubSteps(unit *itemPlan, toggles int) []stepPlan {
	var steps []stepPlan
	steps = append(steps,
		stepPlan{event: "dispatched", assignee: unit.assignee},
		newStep("started", ""),
		newStep("submitted", "submitted for review"),
		newStep("approved", ""),
	)
	for i := 0; i < toggles; i++ {
		if i%2 == 0 {
			steps = append(steps, newStep("started", ""))
		} else {
			steps = append(steps, newStep("approved", ""))
		}
	}
	steps = append(steps, newStep("completed", ""))
	reindexSteps(steps)
	return steps
}

func workItemSteps(cycles int) []stepPlan {
	steps := make([]stepPlan, 0, cycles*2)
	for i := 0; i < cycles; i++ {
		steps = append(steps,
			newStep("started", ""),
			newStep("completed", ""),
		)
	}
	reindexSteps(steps)
	return steps
}

func reindexSteps(steps []stepPlan) {
	for i := range steps {
		steps[i].index = i + 1
	}
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func splitProjects(total, projects int) []int {
	if projects <= 1 {
		return []int{total}
	}
	first := (total + 1) / 2
	if first < 1 {
		first = 1
	}
	rest := total - first
	base := rest / (projects - 1)
	rem := rest % (projects - 1)
	out := make([]int, projects)
	out[0] = first
	for i := 1; i < projects; i++ {
		out[i] = base
		if i-1 < rem {
			out[i]++
		}
	}
	return out
}

func splitKinds(items int) (tasks, units, work int) {
	tasks = int(math.Round(float64(items) / 25.0))
	units = int(math.Round(float64(items) * 6.0 / 25.0))
	if tasks < 1 {
		tasks = 1
	}
	if units < 1 {
		units = 1
	}
	work = items - tasks - units
	if work < 1 {
		// Rebalance when the requested item count is tiny.
		if units > 1 {
			units--
			work = items - tasks - units
		}
		if work < 1 && tasks > 1 {
			tasks--
			work = items - tasks - units
		}
	}
	return tasks, units, work
}

func openItemTarget(project int, scale float64) int {
	base := 100.0
	minItems := 1
	if project == 0 {
		base = 300.0
		minItems = 3
	}
	n := int(math.Round(base * scale))
	if n < minItems {
		n = minItems
	}
	return n
}

type ledgerBuilder struct {
	t               testing.TB
	h               *testkit.Harness
	plan            *bookPlan
	sessions        []*testkit.FakeSession
	sessionName     []string
	ids             map[string]int64
	deleteIDs       map[string]int64
	pendingIDs      []int64
	clock           *testkit.ManualClock
	eventCumulative int
}

type operation struct {
	pos      float64
	seq      int
	explicit time.Time
	run      func()
	weight   int
}

func (b *ledgerBuilder) run() {
	b.clock = b.h.Clock()
	start := b.clock.Now()
	finalTime := start.Add(60 * 24 * time.Hour)
	bulkEnd := finalTime.Add(-15 * time.Minute)
	tailSubmittedAt := finalTime.Add(-10 * time.Minute)
	tailApprovedAt := finalTime.Add(-5 * time.Minute)
	deleteAt := finalTime.Add(-2 * time.Minute)

	var bulk []*operation
	seq := 0
	addEvent := func(weight int, run func()) *operation {
		seq++
		op := &operation{pos: float64(b.eventCumulative + weight), seq: seq, run: run, weight: weight}
		b.eventCumulative += weight
		bulk = append(bulk, op)
		return op
	}
	addZero := func(pos float64, run func()) *operation {
		seq++
		op := &operation{pos: pos, seq: seq, run: run}
		bulk = append(bulk, op)
		return op
	}

	createProject := func(proj *projectPlan) {
		for _, sessionIdx := range b.sessionOrder() {
			var tasks []*itemPlan
			for _, task := range proj.tasks {
				if task.owner == sessionIdx {
					tasks = append(tasks, task)
				}
			}
			if len(tasks) > 0 {
				items := tasks
				addEvent(len(items), func() { b.createBatch(proj.name, sessionIdx, items) })
			}
		}
		for _, sessionIdx := range b.sessionOrder() {
			var units []*itemPlan
			for _, unit := range proj.units {
				if unit.owner == sessionIdx {
					units = append(units, unit)
				}
			}
			if len(units) > 0 {
				items := units
				addEvent(len(items), func() { b.createBatch(proj.name, sessionIdx, items) })
			}
		}
		for _, sessionIdx := range b.sessionOrder() {
			var works []*itemPlan
			for _, wi := range proj.workitems {
				if wi.owner == sessionIdx {
					works = append(works, wi)
				}
			}
			if len(works) > 0 {
				items := works
				addEvent(len(items), func() { b.createBatch(proj.name, sessionIdx, items) })
			}
		}
	}
	addDeps := func(units []*itemPlan) {
		if len(units) == 0 {
			return
		}
		base := b.eventCumulative
		for i, unit := range units {
			u := unit
			pos := float64(base) + 0.1 + 0.8*float64(i+1)/float64(len(units)+1)
			addZero(pos, func() { b.addDependency(u) })
		}
	}
	recordTasksCompleted := func(tasks []*itemPlan) {
		if len(tasks) == 0 {
			return
		}
		b.recordEvent("completed", "", -1, tasks, 0, false)
		b.h.Settle()
	}

	var openDeps []*itemPlan
	endedDepsByProject := make([][]*itemPlan, len(b.plan.projects))
	for _, unit := range b.plan.depUnits {
		if unit.open {
			openDeps = append(openDeps, unit)
			continue
		}
		endedDepsByProject[unit.project] = append(endedDepsByProject[unit.project], unit)
	}
	hub := b.plan.hub
	cumAfterAllCreations := 0
	for pi, proj := range b.plan.projects {
		createProject(proj)
		if pi == 0 {
			// Hub initial lifecycle happens before dependencies are added, so
			// waiters start with a satisfied dependency.
			for i := 0; i < 4 && i < len(hub.steps); i++ {
				st := hub.steps[i]
				addEvent(1, func() { b.recordSingle(hub, st.event, st.note, st.assignee, st.index, false) })
			}
		}
		if pi == len(b.plan.projects)-1 {
			cumAfterAllCreations = b.eventCumulative
		}
		b.addRounds(addEvent, pi)
		addDeps(endedDepsByProject[pi])
		if pi < len(b.plan.projects)-1 {
			earlyTasks := earlyEndedTasks(b.plan, pi)
			if len(earlyTasks) > 0 {
				items := earlyTasks
				addEvent(len(items), func() { b.recordEvent("completed", "", -1, items, 0, false) })
			}
		}
	}

	lastProject := len(b.plan.projects) - 1
	finalTasks := finalEndedTasks(b.plan, lastProject)

	// Open waiters depend on the approved hub before its toggles begin.
	addDeps(openDeps)

	// Hub toggles create dependency changes for all open waiters.
	for t := 0; t < b.plan.toggleCount; t++ {
		eventName := "started"
		if t%2 == 1 {
			eventName = "approved"
		}
		ev := eventName
		addEvent(1, func() { b.recordSingle(b.plan.hub, ev, "", -1, 0, false) })
	}
	addEvent(1, func() { b.recordSingle(b.plan.hub, "completed", "", -1, 0, false) })

	// Tail submitted and approved events stay open and occur near the end.
	tailItems := append([]*itemPlan(nil), b.plan.openUnits...)
	openCount := len(tailItems)
	tailSubmitted := func() {
		b.recordEvent("submitted", "final review", -1, tailItems, 0, false)
	}
	tailApproved := func() {
		b.recordEvent("approved", "", -1, tailItems, 0, false)
	}

	tailStartPos := float64(b.eventCumulative)
	totalPlanned := b.eventCumulative + 2*openCount + len(finalTasks)
	targetRows := b.plan.size.Events + b.plan.deleteCount
	if totalPlanned != targetRows {
		b.t.Fatalf("perf: planned %d event rows, want %d", totalPlanned, targetRows)
	}

	// Pending items and decisions are scheduled after all projects exist and
	// before the tail batches.
	b.addPendingAndDecisionOps(addZero, float64(cumAfterAllCreations)+0.5, tailStartPos-0.5)

	// Sort bulk operations by their event-position clock.
	sortOps(bulk)
	now := b.clock.Now()
	for _, op := range bulk {
		var target time.Time
		if op.explicit.IsZero() {
			span := bulkEnd.Sub(start)
			fraction := op.pos / tailStartPos
			if fraction < 0 {
				fraction = 0
			}
			if fraction > 1 {
				fraction = 1
			}
			target = start.Add(time.Duration(float64(span) * fraction))
		} else {
			target = op.explicit
		}
		if target.After(now) {
			b.clock.Advance(target.Sub(now))
			now = target
		}
		op.run()
		b.h.Settle()
	}

	b.advanceTo(tailSubmittedAt)
	tailSubmitted()
	b.h.Settle()
	b.advanceTo(tailApprovedAt)
	tailApproved()
	b.h.Settle()

	// Execute deletions after all recordings.
	b.advanceTo(deleteAt)
	b.deleteTargets()
	b.h.Settle()

	b.advanceTo(finalTime)
	// Final task completions are recorded before the only full-module restart;
	// registration runs without reconcile, and the restart starts its watcher
	// at the ledger's current position.
	recordTasksCompleted(finalTasks)

	b.t.Logf("perf: starting full-module assembly after all registration writes")
	b.h.Restart(testkit.UpTo(""))
	fullSettleStart := time.Now()
	b.h.Settle()
	b.t.Logf("perf: first Settle after full module assembly took %s", time.Since(fullSettleStart))
}

func (b *ledgerBuilder) sessionOrder() []int {
	order := make([]int, b.plan.sessionCount)
	for i := range order {
		order[i] = i
	}
	return order
}

// callTool calls a POST body tool directly with the body wrapper, skipping the
// per-call tool schema listing that Call performs.
func (b *ledgerBuilder) callTool(session *testkit.FakeSession, tool string, args any, out any) {
	b.t.Helper()
	result := session.CallRaw(tool, map[string]any{"body": args})
	if result.Err != nil {
		b.t.Fatalf("perf: tool %s failed: %v", tool, result.Err)
	}
	if result.Status != http.StatusOK {
		b.t.Fatalf("perf: tool %s failed with status %d and code %q; body %s",
			tool, result.Status, result.Code, result.Body)
	}
	if out != nil {
		result.Decode(b.t, out)
	}
}

func (b *ledgerBuilder) advanceTo(target time.Time) {
	now := b.clock.Now()
	if target.After(now) {
		b.clock.Advance(target.Sub(now))
	}
}

func sortOps(ops []*operation) {
	sort.Slice(ops, func(i, j int) bool {
		if ops[i].pos != ops[j].pos {
			return ops[i].pos < ops[j].pos
		}
		return ops[i].seq < ops[j].seq
	})
}

type createItemArg struct {
	Kind   string `json:"kind"`
	Title  string `json:"title"`
	Parent string `json:"parent,omitempty"`
}

type createArgs struct {
	Project string          `json:"project,omitempty"`
	Items   []createItemArg `json:"items"`
}

type createResponse struct {
	Items []struct {
		ID        int64  `json:"id"`
		Kind      string `json:"kind"`
		Duplicate bool   `json:"duplicate"`
	} `json:"items"`
}

func (b *ledgerBuilder) createBatch(project string, sessionIdx int, items []*itemPlan) {
	if len(items) == 0 {
		return
	}
	itemArgs := make([]createItemArg, 0, len(items))
	for _, it := range items {
		arg := createItemArg{Kind: string(it.kind), Title: b.title(it)}
		if it.parent != nil {
			id, ok := b.ids[it.parent.key]
			if !ok {
				b.t.Fatalf("perf: parent %s of %s is not created yet", it.parent.key, it.key)
			}
			arg.Parent = strconv.FormatInt(id, 10)
		}
		itemArgs = append(itemArgs, arg)
	}
	baseRaw, err := json.Marshal(createArgs{Project: project, Items: []createItemArg{}})
	if err != nil {
		b.t.Fatalf("perf: encoding ledger.create request: %v", err)
	}
	chunks, err := chunkByEncodedSize(itemArgs, len(baseRaw)-2, batchBodyLimit, maxBatchItems, func(v createItemArg) ([]byte, error) {
		return json.Marshal(v)
	})
	if err != nil {
		b.t.Fatalf("perf: sizing ledger.create request: %v", err)
	}
	session := b.sessions[sessionIdx]
	offset := 0
	for _, chunk := range chunks {
		args := createArgs{Project: project, Items: chunk}
		raw, err := json.Marshal(args)
		if err != nil {
			b.t.Fatalf("perf: encoding ledger.create request: %v", err)
		}
		if len(raw) > requestBodyLimit {
			b.t.Fatalf("perf: ledger.create body is %d bytes, over 1 MiB", len(raw))
		}
		var resp createResponse
		b.callTool(session, "ledger.create", args, &resp)
		if len(resp.Items) != len(chunk) {
			b.t.Fatalf("perf: ledger.create returned %d items, want %d", len(resp.Items), len(chunk))
			return
		}
		for i, created := range resp.Items {
			if i >= len(chunk) {
				b.t.Fatalf("perf: ledger.create returned too many items")
				return
			}
			it := items[offset+i]
			if created.Duplicate {
				b.t.Fatalf("perf: ledger.create treated %s as a duplicate", it.key)
			}
			if created.ID == 0 {
				b.t.Fatalf("perf: ledger.create returned zero ID for %s", it.key)
			}
			b.ids[it.key] = created.ID
		}
		offset += len(chunk)
	}
}

func (b *ledgerBuilder) title(it *itemPlan) string {
	return fmt.Sprintf("%s %d", it.kind, it.globalIndex+1)
}

type metricArg struct {
	Name  string  `json:"name"`
	Value float64 `json:"value"`
}

type recordArgs struct {
	Items    []string    `json:"items"`
	Event    string      `json:"event"`
	Assignee string      `json:"assignee,omitempty"`
	Note     string      `json:"note,omitempty"`
	Metrics  []metricArg `json:"metrics,omitempty"`
}

type recordResponse struct {
	Records []struct {
		Item struct {
			ID int64 `json:"id"`
		} `json:"item"`
		Event     string `json:"event"`
		EventID   int64  `json:"event_id"`
		Duplicate bool   `json:"duplicate"`
	} `json:"records"`
}

func (b *ledgerBuilder) recordEvent(event, note string, assignee int, items []*itemPlan, stepIdx int, token bool) {
	if len(items) == 0 {
		return
	}
	args := recordArgs{Event: event, Note: note}
	if assignee >= 0 {
		args.Assignee = b.sessionName[assignee]
	}
	if token {
		if len(items) != 1 {
			b.t.Fatalf("perf: metric batch has %d items, want 1", len(items))
		}
		args.Metrics = []metricArg{{Name: "tokens", Value: items[0].tokenValue}}
	}
	refs := make([]string, len(items))
	for i, it := range items {
		id, ok := b.ids[it.key]
		if !ok {
			b.t.Fatalf("perf: item %s has no ID", it.key)
		}
		refs[i] = strconv.FormatInt(id, 10)
	}
	baseRaw, err := json.Marshal(recordArgs{
		Event:    args.Event,
		Assignee: args.Assignee,
		Note:     args.Note,
		Metrics:  args.Metrics,
		Items:    []string{},
	})
	if err != nil {
		b.t.Fatalf("perf: encoding ledger.record request: %v", err)
	}
	chunks, err := chunkByEncodedSize(refs, len(baseRaw)-2, batchBodyLimit, maxBatchItems, func(v string) ([]byte, error) {
		return json.Marshal(v)
	})
	if err != nil {
		b.t.Fatalf("perf: sizing ledger.record request: %v", err)
	}
	offset := 0
	for _, chunk := range chunks {
		args.Items = chunk
		raw, err := json.Marshal(args)
		if err != nil {
			b.t.Fatalf("perf: encoding ledger.record request: %v", err)
		}
		if len(raw) > requestBodyLimit {
			b.t.Fatalf("perf: ledger.record body is %d bytes, over 1 MiB", len(raw))
		}
		var resp recordResponse
		b.callTool(b.sessions[0], "ledger.record", args, &resp)
		if len(resp.Records) != len(chunk) {
			b.t.Fatalf("perf: ledger.record returned %d records, want %d", len(resp.Records), len(chunk))
			return
		}
		for i := range chunk {
			it := items[offset+i]
			rec := resp.Records[i]
			if rec.Duplicate {
				b.t.Fatalf("perf: ledger.record treated %s %s as duplicate", it.key, event)
			}
			if stepIdx == 3 && it.deleteTarget && it.kind == kindWorkItem {
				b.deleteIDs[it.key] = rec.EventID
			}
		}
		offset += len(chunk)
	}
}

func (b *ledgerBuilder) recordSingle(it *itemPlan, event, note string, assignee int, stepIdx int, token bool) {
	b.recordEvent(event, note, assignee, []*itemPlan{it}, stepIdx, token)
}

func (b *ledgerBuilder) addRounds(addEvent func(int, func()) *operation, project int) {
	type roundEntry struct {
		item *itemPlan
		step stepPlan
	}
	rounds := make(map[int][]roundEntry)
	maxRound := 0
	addItem := func(it *itemPlan) {
		for _, st := range it.steps {
			if st.tail {
				continue
			}
			rounds[st.index] = append(rounds[st.index], roundEntry{item: it, step: st})
			if st.index > maxRound {
				maxRound = st.index
			}
		}
	}
	for _, unit := range b.plan.allUnits {
		if unit.hub || unit.project != project {
			continue
		}
		addItem(unit)
	}
	for _, wi := range b.plan.allWork {
		if wi.open || wi.project != project {
			continue
		}
		addItem(wi)
	}
	for round := 1; round <= maxRound; round++ {
		entries := rounds[round]
		if len(entries) == 0 {
			continue
		}
		type groupKey struct {
			event    string
			note     string
			assignee int
		}
		var order []groupKey
		groups := make(map[groupKey][]*itemPlan)
		var tokenEntries []*itemPlan
		for _, entry := range entries {
			if entry.step.token {
				tokenEntries = append(tokenEntries, entry.item)
				continue
			}
			key := groupKey{event: entry.step.event, note: entry.step.note, assignee: entry.step.assignee}
			if _, ok := groups[key]; !ok {
				order = append(order, key)
			}
			groups[key] = append(groups[key], entry.item)
		}
		for _, key := range order {
			items := append([]*itemPlan(nil), groups[key]...)
			g := key
			roundNum := round
			addEvent(len(items), func() { b.recordEvent(g.event, g.note, g.assignee, items, roundNum, false) })
		}
		for _, it := range tokenEntries {
			item := it
			addEvent(1, func() { b.recordSingle(item, "completed", "", -1, 0, true) })
		}
	}
}

func chunkByEncodedSize[T any](items []T, base, limit, maxItems int, encode func(T) ([]byte, error)) ([][]T, error) {
	if len(items) == 0 {
		return nil, nil
	}
	var chunks [][]T
	start := 0
	size := base
	for i := range items {
		encoded, err := encode(items[i])
		if err != nil {
			return nil, err
		}
		add := len(encoded)
		if i > start {
			add++
		}
		overCount := i-start >= maxItems
		if overCount || size+add > limit {
			if i == start || base+len(encoded)+1 > limit {
				return nil, fmt.Errorf("a single item needs %d bytes, over the %d byte budget", base+len(encoded)+1, limit)
			}
			chunks = append(chunks, items[start:i])
			start = i
			size = base + len(encoded)
			continue
		}
		size += add
	}
	return append(chunks, items[start:]), nil
}

type updateDependencyArg struct {
	On     string `json:"on"`
	Until  string `json:"until"`
	Blocks string `json:"blocks"`
	Reason string `json:"reason"`
}

type updateArgs struct {
	Item            string                `json:"item"`
	AddDependencies []updateDependencyArg `json:"add_dependencies"`
}

func (b *ledgerBuilder) addDependency(unit *itemPlan) {
	unitID, ok := b.ids[unit.key]
	if !ok {
		b.t.Fatalf("perf: dependency waiter %s has no ID", unit.key)
	}
	if unit.depTarget == nil {
		b.t.Fatalf("perf: dependency waiter %s has no target", unit.key)
	}
	targetID, ok := b.ids[unit.depTarget.key]
	if !ok {
		b.t.Fatalf("perf: dependency target %s has no ID", unit.depTarget.key)
	}
	args := updateArgs{
		Item: strconv.FormatInt(unitID, 10),
		AddDependencies: []updateDependencyArg{{
			On:     strconv.FormatInt(targetID, 10),
			Until:  unit.depUntil,
			Blocks: "start",
			Reason: unit.depReason,
		}},
	}
	b.callTool(b.sessions[0], "ledger.update", args, nil)
}

func (b *ledgerBuilder) addPendingAndDecisionOps(addZero func(float64, func()) *operation, rangeStart, rangeEnd float64) {
	span := rangeEnd - rangeStart
	if span <= 0 {
		b.t.Fatalf("perf: no timeline room for pending items and decisions")
	}
	// Item-attached pendings and decisions use items from the last project;
	// the final full-ledger reconcile check covers every project.
	lastProject := b.plan.projects[len(b.plan.projects)-1]
	itemPool := lastProject.allItems
	// Pending items: unresolved ones first, non-item ones last.
	for i := 0; i < b.plan.pendCount; i++ {
		idx := i
		nonItem := idx >= b.plan.pendCount-b.plan.nonItemPend
		var item *itemPlan
		if !nonItem {
			item = itemPool[b.plan.rng.Intn(len(itemPool))]
		}
		raiser := idx % b.plan.sessionCount
		raiseFrac := 0.05 + 0.60*b.plan.rng.Float64()
		raisePos := rangeStart + raiseFrac*span
		kind := "decision"
		if idx%2 == 1 {
			kind = "blocker"
		}
		question := fmt.Sprintf("pending question %d", idx+1)
		context := fmt.Sprintf("pending context %d", idx+1)
		options := []string{"option a", "option b"}
		recommend := "option a"
		addZero(raisePos, func() {
			b.raisePending(idx, raiser, item, kind, question, context, options, recommend)
		})
		if idx >= b.plan.unresolved {
			resolver := (raiser + 1) % b.plan.sessionCount
			gap := 0.05 + 0.18*b.plan.rng.Float64()
			resolvePos := raisePos + gap*span
			if resolvePos >= rangeEnd-0.01 {
				resolvePos = rangeEnd - 0.01
			}
			if resolvePos <= raisePos {
				resolvePos = raisePos + 0.001
			}
			addZero(resolvePos, func() {
				b.resolvePending(idx, resolver)
			})
		}
	}
	for i := 0; i < b.plan.decCount; i++ {
		idx := i
		nonItem := idx >= b.plan.decCount-b.plan.nonItemDec
		var item *itemPlan
		if !nonItem {
			item = itemPool[b.plan.rng.Intn(len(itemPool))]
		}
		decider := idx % b.plan.sessionCount
		pos := rangeStart + (0.02+0.95*b.plan.rng.Float64())*span
		addZero(pos, func() {
			b.recordDecision(idx, decider, item)
		})
	}
}

type raiseOutput struct {
	ID int64 `json:"id"`
}

func (b *ledgerBuilder) raisePending(idx, raiser int, item *itemPlan, kind, question, context string, options []string, recommend string) {
	args := map[string]any{
		"kind":           kind,
		"question":       question,
		"context":        context,
		"options":        options,
		"recommendation": recommend,
	}
	if item != nil {
		id, ok := b.ids[item.key]
		if !ok {
			b.t.Fatalf("perf: pending item %s has no ID", item.key)
		}
		args["item"] = strconv.FormatInt(id, 10)
	} else {
		proj := b.plan.projects[idx%b.plan.size.Projects]
		args["project"] = proj.name
	}
	var resp raiseOutput
	b.callTool(b.sessions[raiser], "ledger.raise", args, &resp)
	if resp.ID == 0 {
		b.t.Fatalf("perf: ledger.raise returned zero ID for pending %d", idx)
	}
	b.pendingIDs[idx] = resp.ID
}

func (b *ledgerBuilder) resolvePending(idx, resolver int) {
	args := map[string]any{
		"pending":    b.pendingIDs[idx],
		"resolution": fmt.Sprintf("resolution %d", idx+1),
	}
	b.callTool(b.sessions[resolver], "ledger.resolve", args, nil)
}

type decideOutput struct {
	ID int64 `json:"id"`
}

func (b *ledgerBuilder) recordDecision(idx, decider int, item *itemPlan) {
	args := map[string]any{
		"question": fmt.Sprintf("decision question %d", idx+1),
		"options":  []string{"option a", "option b"},
		"choice":   "option a",
		"reason":   fmt.Sprintf("decision reason %d", idx+1),
		"undo":     fmt.Sprintf("decision undo %d", idx+1),
	}
	if item != nil {
		id, ok := b.ids[item.key]
		if !ok {
			b.t.Fatalf("perf: decision item %s has no ID", item.key)
		}
		args["item"] = strconv.FormatInt(id, 10)
	} else {
		proj := b.plan.projects[idx%b.plan.size.Projects]
		args["project"] = proj.name
	}
	var resp decideOutput
	b.callTool(b.sessions[decider], "ledger.decide", args, &resp)
	if resp.ID == 0 {
		b.t.Fatalf("perf: ledger.decide returned zero ID for decision %d", idx)
	}
}

func (b *ledgerBuilder) deleteTargets() {
	for _, wi := range b.plan.allWork {
		if !wi.deleteTarget {
			continue
		}
		eventID, ok := b.deleteIDs[wi.key]
		if !ok || eventID == 0 {
			b.t.Fatalf("perf: deletion target event for %s was not recorded", wi.key)
		}
		args := map[string]any{
			"event":  eventID,
			"reason": "remove misregistered event",
		}
		b.callTool(b.sessions[0], "ledger.delete", args, nil)
	}
}
