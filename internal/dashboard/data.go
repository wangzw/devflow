package dashboard

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/mdtext"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/telemetry"
	"github.com/wangzw/devflow/internal/train"
)

const (
	dataRecentWindow   = 7 * 24 * time.Hour
	dataMinUsualCount  = 5
	dataServiceName    = "service"
	dataTelemetryGrace = 10 * time.Minute
)

const (
	decisionCategoryUser             = "user"
	decisionCategoryAgent            = "agent"
	decisionCategoryAnomalyDismissal = "anomaly_dismissal"
)

type reader struct {
	external      external.Service
	session       session.Service
	ledger        ledger.Service
	reconcile     reconcile.Service
	telemetry     telemetry.Service
	notify        notify.Service
	checks        train.CheckDurationReader
	loc           *time.Location
	finishedCache readerCache[wireSlice[finishedEntry]]
	statsCache    readerCache[wireSlice[projectStats]]
	activeCache   readerCache[dataActiveCache]
	blockingCache readerCache[map[ledger.ItemID]*ledger.Blocking]
	usualCache    dataUsualCache
}

type dataCacheEntry[T any] struct {
	at         time.Time
	seq        int64
	day        string
	scope      string
	window     string
	metrics    string
	quality    string
	validUntil time.Time
	value      T
}

type readerCache[T any] struct {
	mu      sync.Mutex
	entries map[string]dataCacheEntry[T]
}

func (c *readerCache[T]) get(project string, seq int64, day, scope, window, metrics, quality string, now time.Time) (T, bool) {
	var zero T
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[project]
	if !ok || entry.seq != seq || entry.day != day || entry.scope != scope ||
		entry.window != window || entry.metrics != metrics || entry.quality != quality {
		return zero, false
	}
	if now.Before(entry.at) || !now.Before(entry.validUntil) {
		return zero, false
	}
	return entry.value, true
}

func (c *readerCache[T]) put(project string, seq int64, day, scope, window, metrics, quality string, now, validUntil time.Time, value T) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]dataCacheEntry[T])
	}
	if entry, ok := c.entries[project]; ok && entry.seq > seq {
		return
	}
	c.entries[project] = dataCacheEntry[T]{
		at:         now,
		seq:        seq,
		day:        day,
		scope:      scope,
		window:     window,
		metrics:    metrics,
		quality:    quality,
		validUntil: validUntil,
		value:      value,
	}
}

type dataActiveCache struct {
	items    []ledger.Item
	children map[ledger.ItemID][]ledger.Item
}

type dataRead struct {
	r              *reader
	tx             *gorm.DB
	now            time.Time
	project        string
	scope          []external.Project
	recentStart    time.Time
	statsStart     time.Time
	loc            *time.Location
	projectNames   map[external.ProjectID]string
	items          map[ledger.ItemID]ledger.Item
	activeChildren map[ledger.ItemID][]ledger.Item
	blocking       map[ledger.ItemID]*ledger.Blocking
	allSessions    []session.Session
	sessionsByID   map[session.SessionID]session.Session
	readStates     map[session.SessionID]notify.ReadState
	shelvedChanges []shelvedChange
	pendings       []ledger.Pending
	pendingsByID   map[ledger.ItemID][]ledger.Pending
	decisions      []ledger.Decision
	anomalies      []reconcile.Anomaly
	anomalyHistory []anomalyHistoryRecord
	waits          []ledger.Wait
	waitsByItem    map[ledger.ItemID][]ledger.Wait
	waitsByStart   map[session.SessionID][]ledger.Wait
	cacheProject   string
	cacheScope     string
	cacheDay       string
	nextDay        time.Time
	seq            int64
}

type dataUsualKey struct {
	project external.ProjectID
	kind    ledger.Kind
	from    ledger.Event
}

type dataUsualResult struct {
	median time.Duration
	count  int
}

type dataUsualCache struct {
	mu      sync.Mutex
	entries map[dataUsualKey]dataUsualCacheEntry
}

type dataUsualCacheEntry struct {
	seq    int64
	result dataUsualResult
}

func (c *dataUsualCache) get(key dataUsualKey, seq int64) (dataUsualResult, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok || entry.seq != seq {
		return dataUsualResult{}, false
	}
	return entry.result, true
}

func (c *dataUsualCache) put(key dataUsualKey, seq int64, result dataUsualResult) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[dataUsualKey]dataUsualCacheEntry)
	}
	if entry, ok := c.entries[key]; ok && entry.seq > seq {
		return
	}
	c.entries[key] = dataUsualCacheEntry{seq: seq, result: result}
}

type dataActive struct {
	tasks []ledger.Item
	units []ledger.Item
	view  activeView
}

func (r *reader) read(tx *gorm.DB, project string, now time.Time) (response, error) {
	allProjects, err := r.external.List(tx)
	if err != nil {
		return response{}, err
	}
	sortedProjects := append([]external.Project(nil), allProjects...)
	sort.SliceStable(sortedProjects, func(i, j int) bool {
		if sortedProjects[i].Name != sortedProjects[j].Name {
			return sortedProjects[i].Name < sortedProjects[j].Name
		}
		return sortedProjects[i].ID < sortedProjects[j].ID
	})

	periodStart, _ := statsPeriod(now, r.loc, statsFullDays)
	d := &dataRead{
		r:            r,
		tx:           tx,
		now:          now,
		project:      project,
		recentStart:  now.Add(-dataRecentWindow),
		statsStart:   periodStart,
		loc:          r.loc,
		projectNames: make(map[external.ProjectID]string, len(sortedProjects)),
		items:        make(map[ledger.ItemID]ledger.Item),
		sessionsByID: make(map[session.SessionID]session.Session),
	}
	for _, p := range sortedProjects {
		d.projectNames[p.ID] = p.Name
	}

	if project != "" {
		found, findErr := r.external.Find(tx, project)
		if findErr != nil {
			return response{}, findErr
		}
		if _, ok := d.projectNames[found.ID]; !ok {
			d.projectNames[found.ID] = found.Name
		}
		d.scope = []external.Project{found}
		d.cacheProject = found.Name
	} else {
		d.scope = sortedProjects
	}
	localNow := now.In(d.loc)
	y, m, day := localNow.Date()
	d.cacheDay = localNow.Format("2006-01-02")
	d.nextDay = time.Date(y, m, day+1, 0, 0, 0, 0, d.loc)
	var scope strings.Builder
	for _, p := range d.scope {
		fmt.Fprintf(&scope, "%d:%s\x00", p.ID, d.projectNames[p.ID])
	}
	d.cacheScope = scope.String()

	allSessions, err := r.session.All(tx)
	if err != nil {
		return response{}, err
	}
	d.allSessions = allSessions
	for _, s := range allSessions {
		d.sessionsByID[s.ID] = s
	}

	if err = d.loadNotify(); err != nil {
		return response{}, err
	}

	resp := response{
		Now:            clock.Local(now),
		Projects:       make(wireSlice[string], 0, len(sortedProjects)),
		Waiting:        wireSlice[waitingEntry]{},
		Active:         activeView{Tasks: wireSlice[taskEntry]{}, Units: wireSlice[unitEntry]{}},
		Anomalies:      wireSlice[anomalyEntry]{},
		Stats:          wireSlice[projectStats]{},
		Finished:       wireSlice[finishedEntry]{},
		Decisions:      wireSlice[decisionEntry]{},
		Sessions:       wireSlice[sessionEntry]{},
		ShelvedChanges: wireSlice[shelvedChange]{},
	}
	for _, p := range sortedProjects {
		resp.Projects = append(resp.Projects, p.Name)
	}

	for _, p := range d.scope {
		pendings, pendingErr := r.ledger.Pendings(tx, ledger.Filter{Project: p.ID, Unresolved: true})
		if pendingErr != nil {
			return response{}, pendingErr
		}
		d.pendings = append(d.pendings, pendings...)
	}
	d.indexPendings()

	seq, err := r.ledger.LastSeq(tx)
	if err != nil {
		return response{}, err
	}
	d.seq = seq
	activeItems, err := d.loadActiveItems()
	if err != nil {
		return response{}, err
	}
	if err = d.loadDecisions(); err != nil {
		return response{}, err
	}
	if err = d.loadAnomalies(); err != nil {
		return response{}, err
	}
	if err = d.loadAnomalyHistory(); err != nil {
		return response{}, err
	}
	if err = d.loadWaits(); err != nil {
		return response{}, err
	}
	activePlan := d.planActive(activeItems)
	if err = d.loadBlocking(activePlan.unfinishedUnits); err != nil {
		return response{}, err
	}
	finishedData, err := d.loadFinished()
	if err != nil {
		return response{}, err
	}
	if !finishedData.cached {
		for _, item := range finishedData.items {
			if item.Kind == ledger.KindUnit && item.Parent != 0 {
				activePlan.finishedParentIDs = append(activePlan.finishedParentIDs, item.Parent)
			}
		}
	}
	if err = d.prefetchItems(activePlan); err != nil {
		return response{}, err
	}
	finished, err := d.buildFinished(finishedData)
	if err != nil {
		return response{}, err
	}
	active, err := d.buildActive(activePlan)
	if err != nil {
		return response{}, err
	}
	waiting, err := d.readWaiting()
	if err != nil {
		return response{}, err
	}
	decisions, err := d.buildDecisions()
	if err != nil {
		return response{}, err
	}
	anomalies, err := d.buildAnomalies()
	if err != nil {
		return response{}, err
	}
	summary := d.buildAnomalySummary()
	stats, err := d.readStats()
	if err != nil {
		return response{}, err
	}
	sessions, err := d.readSessions(active)
	if err != nil {
		return response{}, err
	}

	resp.Active = active.view
	resp.Finished = finished
	resp.Waiting = waiting
	resp.Decisions = decisions
	resp.Anomalies = anomalies
	resp.AnomalySummary = summary
	resp.Stats = stats
	resp.Sessions = sessions
	resp.ShelvedChanges = d.shelvedChanges
	return resp, nil
}

func (d *dataRead) loadNotify() error {
	states, err := d.r.notify.ReadStates(d.tx)
	if err != nil {
		return err
	}
	d.readStates = make(map[session.SessionID]notify.ReadState, len(states))
	for _, state := range states {
		d.readStates[state.Session] = state
	}
	shelved, err := d.r.notify.Shelved(d.tx)
	if err != nil {
		return err
	}
	changes := make([]shelvedChange, 0)
	for _, change := range shelved {
		if change.Project != 0 {
			continue
		}
		changes = append(changes, shelvedChange{
			Source:        change.Source,
			Sequence:      change.Seq,
			Failures:      change.Attempts,
			LastError:     change.LastError,
			FirstFailedAt: clock.Local(change.FirstFailedAt),
			LastFailedAt:  clock.Local(change.LastFailedAt),
		})
	}
	sort.SliceStable(changes, func(i, j int) bool {
		if changes[i].Source != changes[j].Source {
			return changes[i].Source < changes[j].Source
		}
		return changes[i].Sequence < changes[j].Sequence
	})
	d.shelvedChanges = changes
	return nil
}

func dataWake(state notify.Wake) string {
	switch state {
	case notify.WakeSubscription, notify.WakePeers, notify.WakeIneffective, notify.WakeNone:
		return string(state)
	default:
		return string(notify.WakeNone)
	}
}

func (d *dataRead) indexPendings() {
	d.pendingsByID = make(map[ledger.ItemID][]ledger.Pending)
	for _, p := range d.pendings {
		if p.Item != 0 {
			d.pendingsByID[p.Item] = append(d.pendingsByID[p.Item], p)
		}
	}
	for id, list := range d.pendingsByID {
		sort.SliceStable(list, func(i, j int) bool { return list[i].ID < list[j].ID })
		d.pendingsByID[id] = list
	}
}

func (d *dataRead) loadActiveItems() ([]ledger.Item, error) {
	if cached, ok := d.r.activeCache.get(d.cacheProject, d.seq, d.cacheDay, d.cacheScope, "", "", "", d.now); ok {
		d.remember(cached.items...)
		for _, children := range cached.children {
			d.remember(children...)
		}
		d.activeChildren = cached.children
		return cached.items, nil
	}
	var activeItems []ledger.Item
	endedFalse := false
	for _, p := range d.scope {
		items, err := d.r.ledger.List(d.tx, ledger.Filter{
			Project: p.ID,
			Kinds:   []ledger.Kind{ledger.KindTask, ledger.KindUnit},
			Ended:   &endedFalse,
		})
		if err != nil {
			return nil, err
		}
		d.remember(items...)
		activeItems = append(activeItems, items...)
	}
	children := make(map[ledger.ItemID][]ledger.Item)
	for _, query := range dataTaskChildQueries(activeItems) {
		items, err := d.r.ledger.List(d.tx, ledger.Filter{
			Project: query.project,
			Parent:  query.id,
			Kinds:   []ledger.Kind{ledger.KindUnit},
		})
		if err != nil {
			return nil, err
		}
		d.remember(items...)
		children[query.id] = items
	}
	d.activeChildren = children
	d.r.activeCache.put(d.cacheProject, d.seq, d.cacheDay, d.cacheScope, "", "", "", d.now, d.nextDay,
		dataActiveCache{items: activeItems, children: children})
	return activeItems, nil
}

type dataTaskChildQuery struct {
	id      ledger.ItemID
	project external.ProjectID
}

func dataTaskChildQueries(items []ledger.Item) []dataTaskChildQuery {
	seen := make(map[ledger.ItemID]bool)
	queries := make([]dataTaskChildQuery, 0)
	add := func(id ledger.ItemID, project external.ProjectID) {
		if id == 0 || seen[id] {
			return
		}
		seen[id] = true
		queries = append(queries, dataTaskChildQuery{id: id, project: project})
	}
	for _, item := range items {
		switch item.Kind {
		case ledger.KindTask:
			add(item.ID, item.Project)
		case ledger.KindUnit:
			add(item.Parent, item.Project)
		}
	}
	return queries
}

type dataActivePlan struct {
	unfinishedTasks   []ledger.Item
	unfinishedUnits   []ledger.Item
	taskList          []ledger.Item
	taskIDs           map[ledger.ItemID]bool
	children          map[ledger.ItemID][]ledger.Item
	allChildren       map[ledger.ItemID][]ledger.Item
	rootUnits         []ledger.Item
	parentIDs         []ledger.ItemID
	finishedParentIDs []ledger.ItemID
}

func (d *dataRead) planActive(activeItems []ledger.Item) dataActivePlan {
	plan := dataActivePlan{
		taskIDs:     make(map[ledger.ItemID]bool),
		children:    make(map[ledger.ItemID][]ledger.Item),
		allChildren: d.activeChildren,
	}
	for _, item := range activeItems {
		switch item.Kind {
		case ledger.KindTask:
			plan.unfinishedTasks = append(plan.unfinishedTasks, item)
			if !plan.taskIDs[item.ID] {
				plan.taskIDs[item.ID] = true
				plan.taskList = append(plan.taskList, item)
			}
		case ledger.KindUnit:
			plan.unfinishedUnits = append(plan.unfinishedUnits, item)
			if item.Parent != 0 {
				plan.children[item.Parent] = append(plan.children[item.Parent], item)
			} else {
				plan.rootUnits = append(plan.rootUnits, item)
			}
		}
	}
	seenParent := make(map[ledger.ItemID]bool)
	for _, unit := range plan.unfinishedUnits {
		if unit.Parent == 0 || plan.taskIDs[unit.Parent] || seenParent[unit.Parent] {
			continue
		}
		seenParent[unit.Parent] = true
		plan.parentIDs = append(plan.parentIDs, unit.Parent)
	}
	d.sortItemsByProject(plan.taskList)
	d.sortItemsByProject(plan.rootUnits)
	return plan
}

func (d *dataRead) sortItemsByProject(items []ledger.Item) {
	sort.SliceStable(items, func(i, j int) bool {
		pi, pj := d.projectNames[items[i].Project], d.projectNames[items[j].Project]
		if pi != pj {
			return pi < pj
		}
		return items[i].ID < items[j].ID
	})
}

func (d *dataRead) loadBlocking(units []ledger.Item) error {
	d.blocking = make(map[ledger.ItemID]*ledger.Blocking)
	if len(units) == 0 {
		return nil
	}
	if blocking, ok := d.r.blockingCache.get(d.cacheProject, d.seq, d.cacheDay, d.cacheScope, "", "", "", d.now); ok {
		d.blocking = blocking
		return nil
	}
	ids := make([]ledger.ItemID, len(units))
	for i, unit := range units {
		ids[i] = unit.ID
	}
	blocking, err := d.r.ledger.BlockedMany(d.tx, ids)
	if err != nil {
		return err
	}
	d.r.blockingCache.put(d.cacheProject, d.seq, d.cacheDay, d.cacheScope, "", "", "", d.now, d.nextDay, blocking)
	d.blocking = blocking
	return nil
}

func (d *dataRead) prefetchItems(plan dataActivePlan) error {
	ids := d.referencedItemIDs(plan)
	if len(ids) == 0 {
		return nil
	}
	items, err := d.r.ledger.GetMany(d.tx, ids)
	if err != nil {
		return err
	}
	for _, item := range items {
		d.remember(item)
	}
	return nil
}

func (d *dataRead) referencedItemIDs(plan dataActivePlan) []ledger.ItemID {
	ids := make([]ledger.ItemID, 0)
	seen := make(map[ledger.ItemID]bool)
	add := func(id ledger.ItemID) {
		if id == 0 || seen[id] {
			return
		}
		if _, ok := d.items[id]; ok {
			return
		}
		seen[id] = true
		ids = append(ids, id)
	}
	for _, id := range plan.parentIDs {
		add(id)
	}
	for _, id := range plan.finishedParentIDs {
		add(id)
	}
	for _, unit := range plan.unfinishedUnits {
		blocking := d.blocking[unit.ID]
		if blocking == nil {
			continue
		}
		for _, dep := range blocking.Dependencies {
			if !dep.Met {
				add(dep.On)
			}
		}
	}
	for _, pending := range d.pendings {
		add(pending.Item)
	}
	for _, decision := range d.decisions {
		add(decision.Item)
	}
	for _, anomaly := range d.anomalies {
		if anomaly.Item != nil {
			add(*anomaly.Item)
		}
	}
	for _, wait := range d.waits {
		add(wait.Item)
		add(wait.WaitedItem)
	}
	return ids
}

func (d *dataRead) buildActive(plan dataActivePlan) (dataActive, error) {
	taskList := append([]ledger.Item(nil), plan.taskList...)
	taskIDs := make(map[ledger.ItemID]bool, len(plan.taskIDs))
	for id := range plan.taskIDs {
		taskIDs[id] = true
	}
	for _, id := range plan.parentIDs {
		if taskIDs[id] {
			continue
		}
		parent, err := d.loadItem(id)
		if err != nil {
			return dataActive{}, err
		}
		if taskIDs[parent.ID] {
			continue
		}
		taskIDs[parent.ID] = true
		taskList = append(taskList, parent)
	}
	d.sortItemsByProject(taskList)

	taskEntries := make(wireSlice[taskEntry], 0, len(taskList))
	for _, task := range taskList {
		summary, err := d.r.ledger.Summary(d.tx, task.ID)
		if err != nil {
			return dataActive{}, err
		}
		taskWaits, err := d.buildWaits(d.waitsByItem[task.ID], nil)
		if err != nil {
			return dataActive{}, err
		}
		units := append([]ledger.Item(nil), plan.children[task.ID]...)
		d.sortItemsByProject(units)
		unitEntries := make(wireSlice[unitEntry], 0, len(units))
		openEntries := make(map[ledger.ItemID]unitEntry, len(units))
		for _, unit := range units {
			entry, err := d.readUnit(unit)
			if err != nil {
				return dataActive{}, err
			}
			openEntries[unit.ID] = entry
			unitEntries = append(unitEntries, entry)
		}
		allUnits := append([]ledger.Item(nil), plan.allChildren[task.ID]...)
		d.sortItemsByProject(allUnits)
		allUnitEntries := make(wireSlice[unitEntry], 0, len(allUnits))
		landedUnits := 0
		for _, unit := range allUnits {
			if unit.Status == ledger.EventLanded {
				landedUnits++
			}
			entry, ok := openEntries[unit.ID]
			if !ok {
				var err error
				entry, err = d.readUnit(unit)
				if err != nil {
					return dataActive{}, err
				}
			}
			allUnitEntries = append(allUnitEntries, entry)
		}
		taskEntries = append(taskEntries, taskEntry{
			Project:     d.projectNames[task.Project],
			Item:        d.itemView(task),
			Owner:       d.sessionPtr(task.Owner),
			Summary:     summary,
			Waits:       taskWaits,
			Units:       unitEntries,
			TotalUnits:  len(allUnits),
			LandedUnits: landedUnits,
			AllUnits:    allUnitEntries,
		})
	}

	rootEntries := make(wireSlice[unitEntry], 0, len(plan.rootUnits))
	for _, unit := range plan.rootUnits {
		entry, err := d.readUnit(unit)
		if err != nil {
			return dataActive{}, err
		}
		rootEntries = append(rootEntries, entry)
	}

	return dataActive{
		tasks: plan.unfinishedTasks,
		units: plan.unfinishedUnits,
		view: activeView{
			Tasks: taskEntries,
			Units: rootEntries,
		},
	}, nil
}

func (d *dataRead) readUnit(unit ledger.Item) (unitEntry, error) {
	sessionID := unit.Owner
	role := sessionRoleOwner
	if unit.Dispatched {
		sessionID = unit.Assignee
		role = sessionRoleAssignee
	}

	usual, err := d.usual(unit.Project, unit.Kind, unit.Status)
	if err != nil {
		return unitEntry{}, err
	}
	var usualSeconds *int64
	if usual.count >= dataMinUsualCount {
		seconds := int64(math.Round(usual.median.Seconds()))
		usualSeconds = &seconds
	}

	blocked := wireSlice[blockedEntry]{}
	waits := wireSlice[waitEntry]{}
	if !dataUnitEnded(unit) {
		blocked, err = d.readBlocked(unit)
		if err != nil {
			return unitEntry{}, err
		}
		waits, err = d.unitWaits(unit.ID)
		if err != nil {
			return unitEntry{}, err
		}
	}

	return unitEntry{
		Project:      d.projectNames[unit.Project],
		Item:         d.itemView(unit),
		Session:      d.sessionPtr(sessionID),
		SessionRole:  role,
		StatusAt:     clock.Local(unit.StatusAt),
		UsualSeconds: usualSeconds,
		UsualCount:   usual.count,
		Blocked:      blocked,
		Waits:        waits,
	}, nil
}

func dataUnitEnded(unit ledger.Item) bool {
	if unit.Ended {
		return true
	}
	switch unit.Status {
	case ledger.EventLanded, ledger.EventCompleted, ledger.EventWithdrawn:
		return true
	default:
		return false
	}
}

func (d *dataRead) readBlocked(unit ledger.Item) (wireSlice[blockedEntry], error) {
	blocking := d.blocking[unit.ID]
	entries := make(wireSlice[blockedEntry], 0)
	if blocking != nil {
		deps := append([]ledger.Dependency(nil), blocking.Dependencies...)
		sort.SliceStable(deps, func(i, j int) bool {
			if deps[i].On != deps[j].On {
				return deps[i].On < deps[j].On
			}
			if deps[i].Until != deps[j].Until {
				return deps[i].Until < deps[j].Until
			}
			return deps[i].Blocks < deps[j].Blocks
		})
		for _, dep := range deps {
			if dep.Met {
				continue
			}
			var target ledger.Item
			var item *itemView
			if dep.On != 0 {
				var err error
				target, err = d.loadItem(dep.On)
				if err != nil {
					return nil, err
				}
				view := d.itemView(target)
				item = &view
			}
			until := dep.Until
			entries = append(entries, blockedEntry{
				Kind:  blockedKindDependency,
				Text:  d.dependencyText(unit.Project, dep, target),
				Item:  item,
				Until: &until,
			})
		}
	}
	for _, pending := range d.pendingsByID[unit.ID] {
		entries = append(entries, blockedEntry{
			Kind: blockedKindPending,
			Text: dataPendingBlockedText(pending),
		})
	}
	return entries, nil
}

func (d *dataRead) dependencyText(fromProject external.ProjectID, dep ledger.Dependency, target ledger.Item) string {
	until := dataUntilLabel(dep.Until)
	if target.Project != fromProject {
		return fmt.Sprintf("waiting for %s %d in %s to %s", target.Kind.Label(), target.ID, d.projectNames[target.Project], until)
	}
	return fmt.Sprintf("waiting for %s %d to %s", target.Kind.Label(), target.ID, until)
}

func dataUntilLabel(event ledger.Event) string {
	switch event {
	case ledger.EventStarted:
		return "start"
	case ledger.EventSubmitted:
		return "be submitted"
	case ledger.EventApproved:
		return "be approved"
	case ledger.EventBoarded:
		return "board"
	case ledger.EventLanded:
		return "land"
	case ledger.EventCompleted:
		return "complete"
	default:
		return event.Label()
	}
}

func dataPendingBlockedText(pending ledger.Pending) string {
	switch pending.Kind {
	case ledger.PendingDecision:
		return "Waiting for a decision: " + pending.Question
	case ledger.PendingBlocker:
		return "Waiting for someone to resolve: " + pending.Question
	default:
		return pending.Kind + ": " + pending.Question
	}
}

type dataFinished struct {
	cachedEntries wireSlice[finishedEntry]
	items         []ledger.Item
	validUntil    time.Time
	cached        bool
}

func (d *dataRead) loadFinished() (dataFinished, error) {
	if entries, ok := d.r.finishedCache.get(d.cacheProject, d.seq, d.cacheDay, d.cacheScope, "", "", "", d.now); ok {
		return dataFinished{cachedEntries: entries, cached: true}, nil
	}
	finished := dataFinished{validUntil: d.nextDay}
	endedTrue := true
	for _, p := range d.scope {
		items, err := d.r.ledger.List(d.tx, ledger.Filter{
			Project:    p.ID,
			Kinds:      []ledger.Kind{ledger.KindTask, ledger.KindUnit},
			Ended:      &endedTrue,
			EndedSince: d.recentStart,
		})
		if err != nil {
			return dataFinished{}, err
		}
		d.remember(items...)
		for _, item := range items {
			if horizon := item.EndedAt.Add(dataRecentWindow); horizon.Before(finished.validUntil) {
				finished.validUntil = horizon
			}
		}
		finished.items = append(finished.items, items...)
	}
	return finished, nil
}

func (d *dataRead) buildFinished(finished dataFinished) (wireSlice[finishedEntry], error) {
	if finished.cached {
		return finished.cachedEntries, nil
	}
	entries := make(wireSlice[finishedEntry], 0, len(finished.items))
	for _, item := range finished.items {
		var task *itemView
		if item.Kind == ledger.KindUnit && item.Parent != 0 {
			parent, err := d.loadItem(item.Parent)
			if err != nil {
				return nil, err
			}
			view := d.itemView(parent)
			task = &view
		}
		entries = append(entries, finishedEntry{
			Project: d.projectNames[item.Project],
			Item:    d.itemView(item),
			EndedAt: clock.Local(item.EndedAt),
			Task:    task,
		})
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if !entries[i].EndedAt.Equal(entries[j].EndedAt) {
			return entries[i].EndedAt.After(entries[j].EndedAt)
		}
		if entries[i].Project != entries[j].Project {
			return entries[i].Project < entries[j].Project
		}
		return entries[i].Item.ID < entries[j].Item.ID
	})
	d.r.finishedCache.put(d.cacheProject, d.seq, d.cacheDay, d.cacheScope, "", "", "", d.now, finished.validUntil, entries)
	return entries, nil
}

func (d *dataRead) readWaiting() (wireSlice[waitingEntry], error) {
	entries := make(wireSlice[waitingEntry], 0, len(d.pendings))
	for _, pending := range d.pendings {
		item, err := d.itemViewByID(pending.Item)
		if err != nil {
			return nil, err
		}
		entries = append(entries, waitingEntry{
			Project:            d.projectNames[pending.Project],
			ID:                 pending.ID,
			Kind:               pending.Kind,
			Question:           pending.Question,
			QuestionHTML:       mdtext.RenderInline(pending.Question),
			Context:            pending.Context,
			ContextHTML:        mdtext.RenderBlock(pending.Context),
			Options:            dataStrings(pending.Options),
			OptionsHTML:        dataInlineHTML(pending.Options),
			Recommendation:     pending.Recommendation,
			RecommendationHTML: mdtext.RenderBlock(pending.Recommendation),
			RaisedBy:           d.sessionName(pending.RaisedBy),
			RaisedAt:           clock.Local(pending.RaisedAt),
			Item:               item,
		})
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if !entries[i].RaisedAt.Equal(entries[j].RaisedAt) {
			return entries[i].RaisedAt.Before(entries[j].RaisedAt)
		}
		if entries[i].Project != entries[j].Project {
			return entries[i].Project < entries[j].Project
		}
		return entries[i].ID < entries[j].ID
	})
	return entries, nil
}

func (d *dataRead) loadDecisions() error {
	for _, p := range d.scope {
		decisions, err := d.r.ledger.Decisions(d.tx, ledger.Filter{Project: p.ID, Since: d.recentStart})
		if err != nil {
			return err
		}
		d.decisions = append(d.decisions, decisions...)
	}
	return nil
}

func (d *dataRead) buildDecisions() (wireSlice[decisionEntry], error) {
	dismissIDs := make(map[ledger.DecisionID][]reconcile.AnomalyID)
	for _, entry := range d.anomalyHistory {
		if entry.record.DismissDecision == 0 {
			continue
		}
		dismissIDs[entry.record.DismissDecision] = append(dismissIDs[entry.record.DismissDecision], entry.record.ID)
	}
	entries := make(wireSlice[decisionEntry], 0, len(d.decisions))
	for _, decision := range d.decisions {
		item, err := d.itemViewByID(decision.Item)
		if err != nil {
			return nil, err
		}
		var correctedAt *time.Time
		if !decision.CorrectedAt.IsZero() {
			local := clock.Local(decision.CorrectedAt)
			correctedAt = &local
		}
		ids := sortedUniqueAnomalyIDs(dismissIDs[decision.ID])
		category := decisionCategoryAgent
		if decision.Source == "user" {
			category = decisionCategoryUser
		} else if len(ids) > 0 {
			category = decisionCategoryAnomalyDismissal
		}
		entries = append(entries, decisionEntry{
			Project:           d.projectNames[decision.Project],
			ID:                decision.ID,
			Source:            decision.Source,
			Question:          decision.Question,
			QuestionHTML:      mdtext.RenderInline(decision.Question),
			Options:           dataStrings(decision.Options),
			OptionsHTML:       dataInlineHTML(decision.Options),
			Choice:            decision.Choice,
			ChoiceHTML:        mdtext.RenderBlock(decision.Choice),
			Reason:            decision.Reason,
			ReasonHTML:        mdtext.RenderBlock(decision.Reason),
			Undo:              decision.Undo,
			UndoHTML:          mdtext.RenderInline(decision.Undo),
			By:                d.sessionName(decision.By),
			At:                clock.Local(decision.At),
			CorrectedAt:       correctedAt,
			Item:              item,
			Category:          category,
			DismissAnomalyIDs: ids,
		})
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if !entries[i].At.Equal(entries[j].At) {
			return entries[i].At.After(entries[j].At)
		}
		if entries[i].Project != entries[j].Project {
			return entries[i].Project < entries[j].Project
		}
		return entries[i].ID < entries[j].ID
	})
	return entries, nil
}

func sortedUniqueAnomalyIDs(ids []reconcile.AnomalyID) wireSlice[reconcile.AnomalyID] {
	seen := make(map[reconcile.AnomalyID]bool, len(ids))
	out := make(wireSlice[reconcile.AnomalyID], 0, len(ids))
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func (d *dataRead) loadAnomalies() error {
	projectIDs := make([]external.ProjectID, 0, len(d.scope))
	for _, p := range d.scope {
		projectIDs = append(projectIDs, p.ID)
	}
	anomalies, err := d.r.reconcile.Current(d.tx, projectIDs, nil)
	if err != nil {
		return err
	}
	d.anomalies = anomalies
	return nil
}

func (d *dataRead) loadAnomalyHistory() error {
	from := d.now.Add(-anomalyWindowLong)
	to := d.now.Add(time.Nanosecond)
	for _, p := range d.scope {
		records, err := d.r.reconcile.History(d.tx, p.ID, from, to)
		if err != nil {
			return err
		}
		for _, record := range records {
			d.anomalyHistory = append(d.anomalyHistory, anomalyHistoryRecord{project: p.ID, record: record})
		}
	}
	return nil
}

func (d *dataRead) loadWaits() error {
	open := true
	d.waits = nil
	d.waitsByItem = make(map[ledger.ItemID][]ledger.Wait)
	d.waitsByStart = make(map[session.SessionID][]ledger.Wait)
	for _, p := range d.scope {
		waits, err := d.r.ledger.Waits(d.tx, ledger.WaitFilter{Project: p.ID, Open: &open})
		if err != nil {
			return err
		}
		d.waits = append(d.waits, waits...)
	}
	sort.SliceStable(d.waits, func(i, j int) bool { return d.waits[i].ID < d.waits[j].ID })
	for _, wait := range d.waits {
		if wait.Item == 0 {
			d.waitsByStart[wait.StartedBy] = append(d.waitsByStart[wait.StartedBy], wait)
			continue
		}
		d.waitsByItem[wait.Item] = append(d.waitsByItem[wait.Item], wait)
	}
	return nil
}

func (d *dataRead) buildWaits(waits []ledger.Wait, workItem *itemView) (wireSlice[waitEntry], error) {
	entries := make(wireSlice[waitEntry], 0, len(waits))
	for _, wait := range waits {
		entry, err := d.waitView(wait, workItem)
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

func (d *dataRead) unitWaits(unitID ledger.ItemID) (wireSlice[waitEntry], error) {
	type waitTarget struct {
		wait     ledger.Wait
		workItem *itemView
	}
	var all []waitTarget
	for _, wait := range d.waitsByItem[unitID] {
		all = append(all, waitTarget{wait: wait})
	}
	for itemID, waits := range d.waitsByItem {
		if itemID == unitID {
			continue
		}
		item, ok := d.items[itemID]
		if !ok || item.Kind != ledger.KindWorkItem || item.Parent != unitID {
			continue
		}
		view := d.itemView(item)
		for _, wait := range waits {
			work := view
			all = append(all, waitTarget{wait: wait, workItem: &work})
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].wait.ID < all[j].wait.ID })
	entries := make(wireSlice[waitEntry], 0, len(all))
	for _, target := range all {
		entry, err := d.waitView(target.wait, target.workItem)
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

func (d *dataRead) waitView(wait ledger.Wait, workItem *itemView) (waitEntry, error) {
	waitedItem, err := d.itemViewByID(wait.WaitedItem)
	if err != nil {
		return waitEntry{}, err
	}
	var waitedSession *string
	if wait.WaitedSession != 0 {
		name := d.sessionName(wait.WaitedSession)
		waitedSession = &name
	}
	var hostLoad1 *float64
	var hostCPUs *int
	var hostMemRatio *float64
	if wait.HostLoad != nil {
		load1 := math.Round(wait.HostLoad.Load1*100) / 100
		cpus := wait.HostLoad.CPUs
		ratio := math.Round(wait.HostLoad.MemAvailableRatio*1000) / 1000
		hostLoad1 = &load1
		hostCPUs = &cpus
		hostMemRatio = &ratio
	}
	return waitEntry{
		Project:       d.projectNames[wait.Project],
		ID:            wait.ID,
		Kind:          wait.Kind,
		WaitedSession: waitedSession,
		WaitedItem:    waitedItem,
		Reason:        wait.Reason,
		ReasonHTML:    mdtext.RenderInline(wait.Reason),
		StartedAt:     clock.Local(wait.StartedAt),
		WorkItem:      workItem,
		HostLoad1:     hostLoad1,
		HostCPUs:      hostCPUs,
		HostMemRatio:  hostMemRatio,
	}, nil
}

func (d *dataRead) buildAnomalies() (wireSlice[anomalyEntry], error) {
	entries := make(wireSlice[anomalyEntry], 0, len(d.anomalies))
	for _, anomaly := range d.anomalies {
		var item *itemView
		if anomaly.Item != nil {
			var err error
			item, err = d.itemViewByID(*anomaly.Item)
			if err != nil {
				return nil, err
			}
		}
		recipients := make(wireSlice[string], 0, len(anomaly.Recipients))
		for _, id := range anomaly.Recipients {
			recipients = append(recipients, d.sessionName(id))
		}
		entries = append(entries, anomalyEntry{
			Project:    d.projectNames[anomaly.Project],
			ID:         anomaly.ID,
			Kind:       anomaly.Kind,
			Item:       item,
			Text:       anomaly.Text,
			Since:      clock.Local(anomaly.Since),
			Recipients: recipients,
		})
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if !entries[i].Since.Equal(entries[j].Since) {
			return entries[i].Since.Before(entries[j].Since)
		}
		if entries[i].Project != entries[j].Project {
			return entries[i].Project < entries[j].Project
		}
		return entries[i].ID < entries[j].ID
	})
	return entries, nil
}

func (d *dataRead) readStats() (wireSlice[projectStats], error) {
	projectIDs := make([]external.ProjectID, len(d.scope))
	for i, p := range d.scope {
		projectIDs[i] = p.ID
	}
	// The real reconcile service can recheck its in-memory rules snapshot without
	// repeating the fingerprint's ledger queries inside the same read snapshot.
	rulesVersioner, hasRulesVersioner := d.r.reconcile.(reconcile.ContentQualityRulesVersioner)
	rulesBefore := ""
	if hasRulesVersioner {
		rulesBefore = rulesVersioner.ContentQualityRulesVersion()
	}
	qualityVersion, err := d.r.reconcile.ContentQualityFingerprint(d.tx, projectIDs, d.statsStart)
	if err != nil {
		return nil, err
	}
	statsStartDay := d.statsStart.In(d.loc).Format("2006-01-02")
	periodStart, periodEnd := statsPeriod(d.now, d.loc, statsFullDays)
	windowKey := statsStartDay + "|" + periodStart.Format(time.RFC3339Nano) + "|" + periodEnd.Format(time.RFC3339Nano)
	checksByProject, metricsVersion, err := d.readCheckDurations()
	if err != nil {
		return nil, err
	}
	tokenDaysByProject := make(map[string]map[telemetry.Day]projectTokenDay, len(d.scope))
	for _, p := range d.scope {
		days, tokenErr := d.readProjectTokenDays(p.ID)
		if tokenErr != nil {
			return nil, tokenErr
		}
		tokenDaysByProject[p.Name] = days
	}
	if entries, ok := d.r.statsCache.get(d.cacheProject, d.seq, d.cacheDay, d.cacheScope,
		windowKey, metricsVersion, qualityVersion, d.now); ok {
		result := make(wireSlice[projectStats], len(entries))
		copy(result, entries)
		for i := range result {
			statsRefreshTokens(&result[i], tokenDaysByProject[result[i].Project], d.now, d.loc)
		}
		return result, nil
	}
	qualities := make(map[external.ProjectID]map[int]reconcile.Quality, len(d.scope))
	for _, p := range d.scope {
		byWindow := make(map[int]reconcile.Quality, 3)
		for _, days := range []int{statsFullDays, statsWeekDays, statsDayDays} {
			windowStart, _ := statsPeriod(d.now, d.loc, days)
			var quality reconcile.Quality
			quality, err = d.r.reconcile.ContentQuality(d.tx, p.ID, windowStart)
			if err != nil {
				return nil, err
			}
			byWindow[days] = quality
		}
		qualities[p.ID] = byWindow
	}
	entries := make(wireSlice[projectStats], 0, len(d.scope))
	validUntil := d.nextDay
	if periodEnd.Before(validUntil) {
		validUntil = periodEnd
	}
	for _, p := range d.scope {
		checks := checksByProject[p.ID]
		for _, check := range checks {
			if horizon, ok := dataStatsHorizon(check.Ended, d.statsStart, d.now, d.loc); ok && horizon.Before(validUntil) {
				validUntil = horizon
			}
		}
		items, itemErr := d.readStatsItems(p.ID, periodStart, periodEnd)
		if itemErr != nil {
			return nil, itemErr
		}
		entries = append(entries, buildProjectStats(p.Name, checks, tokenDaysByProject[p.Name], items, qualities[p.ID], d.now, d.loc))
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].Project < entries[j].Project })
	unchanged := false
	if hasRulesVersioner {
		unchanged = rulesVersioner.ContentQualityRulesVersion() == rulesBefore
	} else {
		qualityAfter, afterErr := d.r.reconcile.ContentQualityFingerprint(d.tx, projectIDs, d.statsStart)
		if afterErr != nil {
			return nil, afterErr
		}
		unchanged = qualityAfter == qualityVersion
	}
	if unchanged {
		cached := make(wireSlice[projectStats], len(entries))
		copy(cached, entries)
		for i := range cached {
			cached[i].Tokens = tokenStats{}
			cached[i].Windows.Day.Tokens = tokenStats{}
			cached[i].Windows.Week.Tokens = tokenStats{}
		}
		d.r.statsCache.put(d.cacheProject, d.seq, d.cacheDay, d.cacheScope, windowKey, metricsVersion,
			qualityVersion, d.now, validUntil, cached)
	}
	return entries, nil
}

func (d *dataRead) readStatsItems(project external.ProjectID, start, end time.Time) ([]statsItemData, error) {
	ended := true
	items, err := d.r.ledger.List(d.tx, ledger.Filter{
		Project:    project,
		Kinds:      []ledger.Kind{ledger.KindTask, ledger.KindUnit, ledger.KindWorkItem},
		Ended:      &ended,
		EndedSince: start,
		EndedUntil: end,
	})
	if err != nil {
		return nil, err
	}
	selected := make([]ledger.Item, 0, len(items))
	ids := make([]ledger.ItemID, 0, len(items))
	for _, item := range items {
		if !statsSelectedItem(item, start, end) {
			continue
		}
		selected = append(selected, item)
		ids = append(ids, item.ID)
	}
	if len(selected) == 0 {
		return []statsItemData{}, nil
	}
	eventsByItem, err := d.r.ledger.EventsMany(d.tx, ids)
	if err != nil {
		return nil, err
	}
	metrics, err := d.r.ledger.Metrics(d.tx, ledger.Filter{Project: project, Items: ids})
	if err != nil {
		return nil, err
	}
	metricsByItem := make(map[ledger.ItemID][]ledger.Metric, len(selected))
	for _, metric := range metrics {
		metricsByItem[metric.Item] = append(metricsByItem[metric.Item], metric)
	}
	sources := make([]statsItemData, 0, len(selected))
	for _, item := range selected {
		sources = append(sources, statsItemData{
			Item:    item,
			Events:  eventsByItem[item.ID],
			Metrics: metricsByItem[item.ID],
		})
	}
	return sources, nil
}

func (d *dataRead) readProjectTokenDays(project external.ProjectID) (map[telemetry.Day]projectTokenDay, error) {
	links, err := d.r.ledger.AgentLinks(d.tx, ledger.LinkFilter{Project: project})
	if err != nil {
		return nil, err
	}
	linkIDs := make([]ledger.LinkID, 0, len(links))
	for _, link := range links {
		linkIDs = append(linkIDs, link.ID)
	}
	dates := statsTrendDates(d.statsStart, d.now, d.loc)
	var from, to telemetry.Day
	if len(dates) > 0 {
		from = telemetry.Day(dates[0])
		to = telemetry.Day(dates[len(dates)-1])
	}
	attributed, err := d.r.telemetry.LinkTokensByDay(d.tx, linkIDs, from, to)
	if err != nil {
		return nil, err
	}
	sessionIDs := make([]session.SessionID, 0)
	for _, s := range d.allSessions {
		if s.Project == project {
			sessionIDs = append(sessionIDs, s.ID)
		}
	}
	sessionTokens, err := d.r.telemetry.SessionTokensByDay(d.tx, sessionIDs, from, to)
	if err != nil {
		return nil, err
	}
	days := make(map[telemetry.Day]projectTokenDay, len(attributed)+len(sessionTokens))
	for day, tokens := range attributed {
		entry := days[day]
		entry.Attributed = tokens
		days[day] = entry
	}
	for day, tokens := range sessionTokens {
		entry := days[day]
		entry.MainSessions = tokens.Overhead
		entry.UnlinkedSubagents = tokens.Unattributed
		days[day] = entry
	}
	return days, nil
}

// readCheckDurations reads the merge segment check durations of every project in
// scope and fingerprints them: train writes them without new ledger changes. Without
// a reader every project has no records.
func (d *dataRead) readCheckDurations() (map[external.ProjectID][]train.CheckDuration, string, error) {
	byProject := make(map[external.ProjectID][]train.CheckDuration, len(d.scope))
	var version strings.Builder
	if d.r.checks == nil {
		return byProject, "", nil
	}
	for _, p := range d.scope {
		checks, err := d.r.checks.CheckDurations(d.tx, p.ID, d.statsStart)
		if err != nil {
			return nil, "", err
		}
		byProject[p.ID] = checks
		fmt.Fprintf(&version, "%d", p.ID)
		for _, check := range checks {
			fmt.Fprintf(&version, ":%d,%d,%d", check.Segment, check.Started.UnixNano(), check.Ended.UnixNano())
		}
		version.WriteByte(0)
	}
	return byProject, version.String(), nil
}

func dataStatsHorizon(at, start, now time.Time, loc *time.Location) (time.Time, bool) {
	if at.After(now) {
		return at, true
	}
	if at.Before(start) {
		return time.Time{}, false
	}
	local := at.In(loc)
	day := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, 30)
	return statsLocalDateStart(day, loc), true
}

func (d *dataRead) readSessions(active dataActive) (wireSlice[sessionEntry], error) {
	taskSessions := make(map[session.SessionID]bool)
	ownerUnits := make(map[session.SessionID][]ledger.Item)
	assigneeUnits := make(map[session.SessionID][]ledger.Item)
	for _, task := range active.tasks {
		if task.Owner != 0 {
			taskSessions[task.Owner] = true
		}
		if task.Assignee != 0 {
			taskSessions[task.Assignee] = true
		}
	}
	for _, unit := range active.units {
		if unit.Owner != 0 {
			ownerUnits[unit.Owner] = append(ownerUnits[unit.Owner], unit)
		}
		if unit.Assignee != 0 {
			assigneeUnits[unit.Assignee] = append(assigneeUnits[unit.Assignee], unit)
		}
	}

	allProjects := d.project == ""
	sessions := append([]session.Session(nil), d.allSessions...)
	sort.SliceStable(sessions, func(i, j int) bool {
		if sessions[i].Name != sessions[j].Name {
			return sessions[i].Name < sessions[j].Name
		}
		return sessions[i].ID < sessions[j].ID
	})

	var viewedProject external.ProjectID
	if !allProjects && len(d.scope) > 0 {
		viewedProject = d.scope[0].ID
	}

	included := make([]session.Session, 0, len(sessions))
	lastRecorded := make(map[session.SessionID]time.Time, len(sessions))
	for _, s := range sessions {
		if !s.RetiredAt.IsZero() {
			continue
		}
		responsible := taskSessions[s.ID] || len(ownerUnits[s.ID]) > 0 || len(assigneeUnits[s.ID]) > 0
		hasItemlessWait := len(d.waitsByStart[s.ID]) > 0
		candidate := responsible || hasItemlessWait
		recentName := !s.RegisteredAt.Before(d.recentStart)
		var last time.Time
		var include bool
		if allProjects {
			recorded, err := d.r.ledger.LastRecorded(d.tx, s.ID)
			if err != nil {
				return nil, err
			}
			last = recorded
			recentLedger := !last.IsZero() && !last.Before(d.recentStart)
			include = candidate || recentName || recentLedger
		} else {
			registeredHere := recentName && viewedProject != 0 && s.Project == viewedProject
			include = candidate || registeredHere
			if include {
				recorded, err := d.r.ledger.LastRecorded(d.tx, s.ID)
				if err != nil {
					return nil, err
				}
				last = recorded
			}
		}
		if !include {
			continue
		}
		included = append(included, s)
		if !last.IsZero() {
			lastRecorded[s.ID] = last
		}
	}

	received := make(map[session.SessionID]time.Time, len(included))
	if len(included) > 0 {
		ids := make([]session.SessionID, 0, len(included))
		for _, s := range included {
			ids = append(ids, s.ID)
		}
		got, err := d.r.telemetry.LastReceived(d.tx, ids)
		if err != nil {
			return nil, err
		}
		received = got
	}

	entries := make(wireSlice[sessionEntry], 0, len(included))
	for _, s := range included {
		waits, err := d.buildWaits(d.waitsByStart[s.ID], nil)
		if err != nil {
			return nil, err
		}
		var lastRecordedAt *time.Time
		if last := lastRecorded[s.ID]; !last.IsZero() {
			local := clock.Local(last)
			lastRecordedAt = &local
		}
		var offlineSince, lastCallAt *time.Time
		if !s.OfflineSince.IsZero() {
			local := clock.Local(s.OfflineSince)
			offlineSince = &local
		}
		if !s.LastCallAt.IsZero() {
			local := clock.Local(s.LastCallAt)
			lastCallAt = &local
		}
		receivedAt, hasReceived := received[s.ID]
		var lastReceived *time.Time
		if hasReceived && !receivedAt.IsZero() {
			local := clock.Local(receivedAt)
			lastReceived = &local
		}
		noTelemetry := !s.RegisteredAt.IsZero() &&
			!d.now.Before(s.RegisteredAt.Add(dataTelemetryGrace)) &&
			(!hasReceived || !receivedAt.After(s.RegisteredAt))
		var lastQueriedAt *time.Time
		wake := string(notify.WakeNone)
		unread := 0
		var oldestUnreadAt, oldestUnofferedAt *time.Time
		if state, ok := d.readStates[s.ID]; ok {
			if state.LastQueriedAt != nil {
				local := clock.Local(*state.LastQueriedAt)
				lastQueriedAt = &local
			}
			wake = dataWake(state.Wake)
			unread = state.Unread
			if state.OldestUnreadAt != nil {
				local := clock.Local(*state.OldestUnreadAt)
				oldestUnreadAt = &local
			}
			if state.OldestUnofferedAt != nil {
				local := clock.Local(*state.OldestUnofferedAt)
				oldestUnofferedAt = &local
			}
		}
		entries = append(entries, sessionEntry{
			Name:                s.Name,
			OwnerUnits:          d.projectItems(ownerUnits[s.ID]),
			AssigneeUnits:       d.projectItems(assigneeUnits[s.ID]),
			Waits:               waits,
			LastRecorded:        lastRecordedAt,
			RegisteredAt:        clock.Local(s.RegisteredAt),
			OfflineSince:        offlineSince,
			LastCallAt:          lastCallAt,
			LastReceived:        lastReceived,
			NoTelemetryReceived: noTelemetry,
			LastQueriedAt:       lastQueriedAt,
			Wake:                wake,
			Unread:              unread,
			OldestUnreadAt:      oldestUnreadAt,
			OldestUnofferedAt:   oldestUnofferedAt,
		})
	}
	return entries, nil
}

func (d *dataRead) projectItems(items []ledger.Item) wireSlice[projectItemView] {
	sorted := append([]ledger.Item(nil), items...)
	sort.SliceStable(sorted, func(i, j int) bool {
		pi, pj := d.projectNames[sorted[i].Project], d.projectNames[sorted[j].Project]
		if pi != pj {
			return pi < pj
		}
		return sorted[i].ID < sorted[j].ID
	})
	out := make(wireSlice[projectItemView], 0, len(sorted))
	for _, item := range sorted {
		out = append(out, projectItemView{
			Project: d.projectNames[item.Project],
			Item:    d.itemView(item),
		})
	}
	return out
}

func (d *dataRead) usual(project external.ProjectID, kind ledger.Kind, from ledger.Event) (dataUsualResult, error) {
	key := dataUsualKey{project: project, kind: kind, from: from}
	if result, ok := d.r.usualCache.get(key, d.seq); ok {
		return result, nil
	}
	median, count, err := d.r.ledger.Usual(d.tx, project, kind, from, nil)
	if err != nil {
		return dataUsualResult{}, err
	}
	result := dataUsualResult{median: median, count: count}
	d.r.usualCache.put(key, d.seq, result)
	return result, nil
}

func (d *dataRead) loadItem(id ledger.ItemID) (ledger.Item, error) {
	item, ok := d.items[id]
	if !ok {
		return ledger.Item{}, fmt.Errorf("dashboard: item %d was not prefetched", id)
	}
	return item, nil
}

func (d *dataRead) remember(items ...ledger.Item) {
	for _, item := range items {
		if item.ID != 0 {
			d.items[item.ID] = item
		}
	}
}

func (d *dataRead) itemViewByID(id ledger.ItemID) (*itemView, error) {
	if id == 0 {
		return nil, nil
	}
	item, err := d.loadItem(id)
	if err != nil {
		return nil, err
	}
	view := d.itemView(item)
	return &view, nil
}

func (d *dataRead) itemView(item ledger.Item) itemView {
	var issue *string
	if item.Issue != 0 {
		text := fmt.Sprintf("%s#%d", d.projectNames[item.Project], item.Issue)
		issue = &text
	}
	return itemView{
		ID:     item.ID,
		Kind:   item.Kind,
		Title:  item.Title,
		Issue:  issue,
		Status: item.Status.Label(),
	}
}

func (d *dataRead) sessionName(id session.SessionID) string {
	if id == 0 {
		return dataServiceName
	}
	if s, ok := d.sessionsByID[id]; ok {
		return s.Name
	}
	return ""
}

func (d *dataRead) sessionPtr(id session.SessionID) *string {
	if id == 0 {
		return nil
	}
	s, ok := d.sessionsByID[id]
	if !ok {
		return nil
	}
	name := s.Name
	return &name
}

func dataInlineHTML(values []string) wireSlice[string] {
	out := make(wireSlice[string], len(values))
	for i, value := range values {
		out[i] = mdtext.RenderInline(value)
	}
	return out
}

func dataStrings(values []string) wireSlice[string] {
	out := make(wireSlice[string], len(values))
	copy(out, values)
	return out
}
