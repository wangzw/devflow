package reconcile

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

const standInDecisionTable = "stand_in_decisions"

type standInDecisionRow struct {
	ID        int64              `gorm:"column:id;primaryKey;autoIncrement"`
	ProjectID external.ProjectID `gorm:"column:project_id"`
	ItemID    ledger.ItemID      `gorm:"column:item_id"`
	Question  string             `gorm:"column:question"`
	Options   string             `gorm:"column:options"`
	Choice    string             `gorm:"column:choice"`
	Reason    string             `gorm:"column:reason"`
	Undo      string             `gorm:"column:undo"`
	By        session.SessionID  `gorm:"column:by_session"`
	At        time.Time          `gorm:"column:at"`
}

func (standInDecisionRow) TableName() string {
	return standInDecisionTable
}

// standInDecisionTableModule returns a test module that creates the table the
// fake ledger's AddDecision writes to.
func standInDecisionTableModule(t testing.TB) core.Module {
	t.Helper()
	return dbtest.Migrations(t, map[string]string{
		"0001_stand_in_decisions.sql": `CREATE TABLE stand_in_decisions (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id INTEGER NOT NULL,
    item_id INTEGER NOT NULL,
    question TEXT NOT NULL,
    options TEXT NOT NULL,
    choice TEXT NOT NULL,
    reason TEXT NOT NULL,
    undo TEXT NOT NULL,
    by_session INTEGER NOT NULL,
    at DATETIME NOT NULL
);`,
	})
}

type fakeLedger struct {
	ledger.Service

	mu            sync.Mutex
	items         map[ledger.ItemID]ledger.Item
	owners        map[external.ProjectID][]session.SessionID
	getFn         func(tx *gorm.DB, id ledger.ItemID) (ledger.Item, error)
	ownersFn      func(tx *gorm.DB, project external.ProjectID) ([]session.SessionID, error)
	addDecisionFn func(tx *gorm.DB, d ledger.Decision) (ledger.DecisionID, error)

	getCalls      int
	ownersCalls   int
	decisionCalls int
	getTx         *gorm.DB
	ownersTx      *gorm.DB

	events       map[ledger.ItemID][]ledger.EventRecord
	deps         map[ledger.ItemID][]ledger.Dependency
	branches     map[external.ProjectID][]ledger.RegisteredBranch
	agentLinks   map[external.ProjectID][]ledger.AgentLink
	pendingSpans map[ledger.ItemID][]ledger.Span
	blocking     map[ledger.ItemID]*ledger.Blocking
	blockedSpans map[ledger.ItemID]map[ledger.Step][]ledger.Span
	usual        map[usualKey]usual
	usualCI      usual
	unitOf       map[external.ProjectID]map[string]ledger.ItemID
	sizes        map[ledger.EventID]ledger.Size
	eventChanges map[ledger.EventID]ledger.Change
	originsFrom  ledger.ItemID
	origins      map[ledger.ItemID]ledger.DefectOrigin
	traces       map[ledger.ItemID][]ledger.OriginTrace
	changes      []ledger.Change
	waits        []ledger.Wait
	inProgress   bool
	failures     map[string]error
	calls        []ledgerStandInCall
	subscribers  []chan struct{}
}

type ledgerStandInCall struct {
	Method     string
	Tx         *gorm.DB
	Project    external.ProjectID
	Item       ledger.ItemID
	Items      []ledger.ItemID
	EventID    ledger.EventID
	Filter     ledger.Filter
	WaitFilter ledger.WaitFilter
	Kind       ledger.Kind
	From       ledger.Event
	To         []ledger.Event
	Step       ledger.Step
	Since      time.Time
	Commit     string
	After      int64
	Limit      int
	Events     []ledger.Event
	EventIDs   []ledger.EventID
	AfterEvent ledger.EventID
	LinkFilter ledger.LinkFilter
}

func (f *fakeLedger) failure(method string) error {
	if f.failures == nil {
		return nil
	}
	return f.failures[method]
}

func newFakeLedger() *fakeLedger {
	return &fakeLedger{
		items:  make(map[ledger.ItemID]ledger.Item),
		owners: make(map[external.ProjectID][]session.SessionID),
	}
}

func (f *fakeLedger) putItem(it ledger.Item) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.items == nil {
		f.items = make(map[ledger.ItemID]ledger.Item)
	}
	f.items[it.ID] = it
}

func (f *fakeLedger) putOwners(project external.ProjectID, ids ...session.SessionID) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.owners == nil {
		f.owners = make(map[external.ProjectID][]session.SessionID)
	}
	f.owners[project] = append([]session.SessionID(nil), ids...)
}

func (f *fakeLedger) Get(tx *gorm.DB, id ledger.ItemID) (ledger.Item, error) {
	f.mu.Lock()
	f.getCalls++
	f.getTx = tx
	fn := f.getFn
	it, ok := f.items[id]
	f.mu.Unlock()
	if fn != nil {
		return fn(tx, id)
	}
	if !ok {
		return ledger.Item{}, apperr.New(apperr.NotFound, "item %d does not exist", id)
	}
	return it, nil
}

func (f *fakeLedger) Owners(tx *gorm.DB, project external.ProjectID) ([]session.SessionID, error) {
	f.mu.Lock()
	f.ownersCalls++
	f.ownersTx = tx
	fn := f.ownersFn
	ids := append([]session.SessionID(nil), f.owners[project]...)
	f.mu.Unlock()
	if fn != nil {
		return fn(tx, project)
	}
	return ids, nil
}

func (f *fakeLedger) AddDecision(tx *gorm.DB, d ledger.Decision) (ledger.DecisionID, error) {
	f.mu.Lock()
	f.decisionCalls++
	fn := f.addDecisionFn
	f.mu.Unlock()
	if fn != nil {
		return fn(tx, d)
	}
	options := d.Options
	if options == nil {
		options = []string{}
	}
	encoded, err := json.Marshal(options)
	if err != nil {
		return 0, err
	}
	row := standInDecisionRow{
		ProjectID: d.Project,
		ItemID:    d.Item,
		Question:  d.Question,
		Options:   string(encoded),
		Choice:    d.Choice,
		Reason:    d.Reason,
		Undo:      d.Undo,
		By:        d.By,
		At:        d.At,
	}
	if err := tx.Create(&row).Error; err != nil {
		return 0, err
	}
	return ledger.DecisionID(row.ID), nil
}

func (f *fakeLedger) putEvents(id ledger.ItemID, events ...ledger.EventRecord) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.events == nil {
		f.events = make(map[ledger.ItemID][]ledger.EventRecord)
	}
	f.events[id] = append([]ledger.EventRecord(nil), events...)
}

func (f *fakeLedger) putDeps(id ledger.ItemID, deps ...ledger.Dependency) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deps == nil {
		f.deps = make(map[ledger.ItemID][]ledger.Dependency)
	}
	f.deps[id] = append([]ledger.Dependency(nil), deps...)
}

func (f *fakeLedger) putBranches(project external.ProjectID, branches ...ledger.RegisteredBranch) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.branches == nil {
		f.branches = make(map[external.ProjectID][]ledger.RegisteredBranch)
	}
	f.branches[project] = append([]ledger.RegisteredBranch(nil), branches...)
}

func (f *fakeLedger) putAgentLinks(project external.ProjectID, links ...ledger.AgentLink) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.agentLinks == nil {
		f.agentLinks = make(map[external.ProjectID][]ledger.AgentLink)
	}
	f.agentLinks[project] = append([]ledger.AgentLink(nil), links...)
}

func (f *fakeLedger) putPendingSpans(id ledger.ItemID, spans ...ledger.Span) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pendingSpans == nil {
		f.pendingSpans = make(map[ledger.ItemID][]ledger.Span)
	}
	f.pendingSpans[id] = append([]ledger.Span(nil), spans...)
}

func (f *fakeLedger) putBlocking(id ledger.ItemID, blocking *ledger.Blocking) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.blocking == nil {
		f.blocking = make(map[ledger.ItemID]*ledger.Blocking)
	}
	f.blocking[id] = blocking
}

func (f *fakeLedger) putBlockedSpans(id ledger.ItemID, step ledger.Step, spans ...ledger.Span) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.blockedSpans == nil {
		f.blockedSpans = make(map[ledger.ItemID]map[ledger.Step][]ledger.Span)
	}
	if f.blockedSpans[id] == nil {
		f.blockedSpans[id] = make(map[ledger.Step][]ledger.Span)
	}
	f.blockedSpans[id][step] = append([]ledger.Span(nil), spans...)
}

func (f *fakeLedger) putUsual(key usualKey, u usual) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.usual == nil {
		f.usual = make(map[usualKey]usual)
	}
	f.usual[key] = u
}

func (f *fakeLedger) putUnitOf(project external.ProjectID, commit string, unit ledger.ItemID) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.unitOf == nil {
		f.unitOf = make(map[external.ProjectID]map[string]ledger.ItemID)
	}
	if f.unitOf[project] == nil {
		f.unitOf[project] = make(map[string]ledger.ItemID)
	}
	f.unitOf[project][commit] = unit
}

func (f *fakeLedger) putSize(event ledger.EventID, size ledger.Size) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sizes == nil {
		f.sizes = make(map[ledger.EventID]ledger.Size)
	}
	f.sizes[event] = size
}

func (f *fakeLedger) removeSize(event ledger.EventID) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.sizes, event)
}

func (f *fakeLedger) putOriginsFrom(value ledger.ItemID) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.originsFrom = value
}

func (f *fakeLedger) putOrigin(id ledger.ItemID, origin ledger.DefectOrigin) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.origins == nil {
		f.origins = make(map[ledger.ItemID]ledger.DefectOrigin)
	}
	f.origins[id] = origin
}

func (f *fakeLedger) putTraces(id ledger.ItemID, traces ...ledger.OriginTrace) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.traces == nil {
		f.traces = make(map[ledger.ItemID][]ledger.OriginTrace)
	}
	f.traces[id] = append([]ledger.OriginTrace(nil), traces...)
}

func (f *fakeLedger) putChanges(changes ...ledger.Change) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.changes = append([]ledger.Change(nil), changes...)
}

func (f *fakeLedger) putEventChange(event ledger.EventID, change ledger.Change) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.eventChanges == nil {
		f.eventChanges = make(map[ledger.EventID]ledger.Change)
	}
	f.eventChanges[event] = change
}

func (f *fakeLedger) putWaits(waits ...ledger.Wait) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.waits = append([]ledger.Wait(nil), waits...)
}

func (f *fakeLedger) putInProgress(inProgress bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inProgress = inProgress
}

func (f *fakeLedger) failOn(method string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failures == nil {
		f.failures = make(map[string]error)
	}
	if err == nil {
		delete(f.failures, method)
		return
	}
	f.failures[method] = err
}

func (f *fakeLedger) List(tx *gorm.DB, filter ledger.Filter) ([]ledger.Item, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, ledgerStandInCall{Method: "List", Tx: tx, Filter: filter})
	if err := f.failure("List"); err != nil {
		return nil, err
	}
	out := make([]ledger.Item, 0, len(f.items))
	for _, item := range f.items {
		if filter.Project != 0 && item.Project != filter.Project {
			continue
		}
		if filter.Item != 0 && item.ID != filter.Item {
			continue
		}
		if filter.Parent != 0 && item.Parent != filter.Parent {
			continue
		}
		if len(filter.Kinds) > 0 && !slices.Contains(filter.Kinds, item.Kind) {
			continue
		}
		if filter.Ended != nil && item.Ended != *filter.Ended {
			continue
		}
		if !filter.EndedSince.IsZero() && (!item.Ended || item.EndedAt.Before(filter.EndedSince)) {
			continue
		}
		if filter.Owner != 0 && item.Owner != filter.Owner {
			continue
		}
		if filter.Assignee != 0 && item.Assignee != filter.Assignee {
			continue
		}
		out = append(out, item)
	}
	slices.SortFunc(out, func(a, b ledger.Item) int {
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})
	return out, nil
}

func (f *fakeLedger) Events(tx *gorm.DB, id ledger.ItemID) ([]ledger.EventRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, ledgerStandInCall{Method: "Events", Tx: tx, Item: id})
	if err := f.failure("Events"); err != nil {
		return nil, err
	}
	return slices.Clone(f.events[id]), nil
}

func (f *fakeLedger) EventsSince(tx *gorm.DB, project external.ProjectID, events []ledger.Event, since time.Time) ([]ledger.EventRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, ledgerStandInCall{
		Method:  "EventsSince",
		Tx:      tx,
		Project: project,
		Events:  slices.Clone(events),
		Since:   since,
	})
	if err := f.failure("EventsSince"); err != nil {
		return nil, err
	}
	ids := make([]ledger.ItemID, 0, len(f.items))
	for id, item := range f.items {
		if item.Project == project {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	out := make([]ledger.EventRecord, 0)
	for _, id := range ids {
		for _, event := range f.events[id] {
			if !since.IsZero() && event.At.Before(since) {
				continue
			}
			if len(events) > 0 && !slices.Contains(events, event.Event) {
				continue
			}
			out = append(out, event)
		}
	}
	return out, nil
}

func (f *fakeLedger) ContentSnapshot(tx *gorm.DB, project external.ProjectID, after ledger.EventID) ([]ledger.Item, map[ledger.ItemID][]ledger.EventRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, ledgerStandInCall{Method: "ContentSnapshot", Tx: tx, Project: project, AfterEvent: after})
	if err := f.failure("ContentSnapshot"); err != nil {
		return nil, nil, err
	}
	return f.contentSnapshotLocked(project, after, nil)
}

func (f *fakeLedger) contentSnapshotLocked(project external.ProjectID, after ledger.EventID, deleted map[ledger.EventID]bool) ([]ledger.Item, map[ledger.ItemID][]ledger.EventRecord, error) {
	ids := make([]ledger.ItemID, 0, len(f.items))
	for id, item := range f.items {
		if item.Project == project {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	items := make([]ledger.Item, 0)
	byItem := make(map[ledger.ItemID][]ledger.EventRecord)
	for _, id := range ids {
		events := make([]ledger.EventRecord, 0, len(f.events[id]))
		candidate := false
		for _, event := range f.events[id] {
			if deleted[event.ID] {
				continue
			}
			events = append(events, event)
			if event.ID > after {
				candidate = true
			}
		}
		if !candidate {
			continue
		}
		items = append(items, f.items[id])
		byItem[id] = events
	}
	return items, byItem, nil
}

func (f *fakeLedger) WorkItemCounts(tx *gorm.DB, parents []ledger.ItemID) (map[ledger.ItemID]int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, ledgerStandInCall{Method: "WorkItemCounts", Tx: tx, Items: slices.Clone(parents)})
	if err := f.failure("WorkItemCounts"); err != nil {
		return nil, err
	}
	wanted := make(map[ledger.ItemID]bool, len(parents))
	for _, id := range parents {
		wanted[id] = true
	}
	out := make(map[ledger.ItemID]int)
	for _, item := range f.items {
		if item.Kind != ledger.KindWorkItem || item.Parent == 0 || item.Status == ledger.EventWithdrawn || !wanted[item.Parent] {
			continue
		}
		out[item.Parent]++
	}
	return out, nil
}

func (f *fakeLedger) SizeOfMany(tx *gorm.DB, events []ledger.EventID) (map[ledger.EventID]ledger.Size, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, ledgerStandInCall{Method: "SizeOfMany", Tx: tx, EventIDs: slices.Clone(events)})
	if err := f.failure("SizeOfMany"); err != nil {
		return nil, err
	}
	out := make(map[ledger.EventID]ledger.Size)
	for _, id := range events {
		if _, seen := out[id]; seen {
			continue
		}
		if size := f.sizes[id]; size.State != "" {
			out[id] = size
		}
	}
	return out, nil
}

func (f *fakeLedger) ChangeOfMany(tx *gorm.DB, events []ledger.EventID) (map[ledger.EventID]ledger.Change, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, ledgerStandInCall{Method: "ChangeOfMany", Tx: tx, EventIDs: slices.Clone(events)})
	if err := f.failure("ChangeOfMany"); err != nil {
		return nil, err
	}
	out := make(map[ledger.EventID]ledger.Change)
	for _, id := range events {
		if _, seen := out[id]; seen {
			continue
		}
		if change, ok := f.eventChanges[id]; ok && change.State != "" {
			out[id] = change
		}
	}
	return out, nil
}

func (f *fakeLedger) SizeFingerprint(tx *gorm.DB, project external.ProjectID, after ledger.EventID) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, ledgerStandInCall{
		Method: "SizeFingerprint", Tx: tx, Project: project, AfterEvent: after,
	})
	if err := f.failure("SizeFingerprint"); err != nil {
		return "", err
	}
	return f.sizeFingerprintLocked(project, after, nil), nil
}

func (f *fakeLedger) SizeFingerprints(tx *gorm.DB, projects []external.ProjectID, after ledger.EventID) (map[external.ProjectID]string, error) {
	out := make(map[external.ProjectID]string, len(projects))
	for _, project := range projects {
		got, err := f.SizeFingerprint(tx, project, after)
		if err != nil {
			return nil, err
		}
		out[project] = got
	}
	return out, nil
}

func (f *fakeLedger) sizeFingerprintLocked(project external.ProjectID, after ledger.EventID, skip map[ledger.EventID]bool) string {
	var ids []ledger.EventID
	seen := make(map[ledger.EventID]bool)
	for itemID, item := range f.items {
		if item.Project != project {
			continue
		}
		for _, event := range f.events[itemID] {
			if seen[event.ID] || skip[event.ID] || event.ID <= after {
				continue
			}
			if size, ok := f.sizes[event.ID]; ok && size.State == ledger.SizeReady {
				seen[event.ID] = true
				ids = append(ids, event.ID)
			}
		}
	}
	slices.Sort(ids)
	h := sha256.New()
	for _, id := range ids {
		fmt.Fprintf(h, "%d:%+v\n", id, f.sizes[id])
	}
	return fmt.Sprintf("sizes:%x", h.Sum(nil))
}

func (f *fakeLedger) Dependencies(tx *gorm.DB, id ledger.ItemID) ([]ledger.Dependency, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, ledgerStandInCall{Method: "Dependencies", Tx: tx, Item: id})
	if err := f.failure("Dependencies"); err != nil {
		return nil, err
	}
	return slices.Clone(f.deps[id]), nil
}

func (f *fakeLedger) PendingSpans(tx *gorm.DB, id ledger.ItemID, since time.Time) ([]ledger.Span, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, ledgerStandInCall{Method: "PendingSpans", Tx: tx, Item: id, Since: since})
	if err := f.failure("PendingSpans"); err != nil {
		return nil, err
	}
	return slices.Clone(f.pendingSpans[id]), nil
}

func (f *fakeLedger) Blocked(tx *gorm.DB, id ledger.ItemID) (*ledger.Blocking, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, ledgerStandInCall{Method: "Blocked", Tx: tx, Item: id})
	if err := f.failure("Blocked"); err != nil {
		return nil, err
	}
	return f.blocking[id], nil
}

func (f *fakeLedger) BlockedMany(tx *gorm.DB, ids []ledger.ItemID) (map[ledger.ItemID]*ledger.Blocking, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, ledgerStandInCall{Method: "BlockedMany", Tx: tx, Items: slices.Clone(ids)})
	if err := f.failure("BlockedMany"); err != nil {
		return nil, err
	}
	out := make(map[ledger.ItemID]*ledger.Blocking, len(ids))
	for _, id := range ids {
		out[id] = f.blocking[id]
	}
	return out, nil
}

func (f *fakeLedger) BlockedSpans(tx *gorm.DB, id ledger.ItemID, step ledger.Step, since time.Time) ([]ledger.Span, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, ledgerStandInCall{Method: "BlockedSpans", Tx: tx, Item: id, Step: step, Since: since})
	if err := f.failure("BlockedSpans"); err != nil {
		return nil, err
	}
	return slices.Clone(f.blockedSpans[id][step]), nil
}

func (f *fakeLedger) RegisteredBranches(tx *gorm.DB, project external.ProjectID) ([]ledger.RegisteredBranch, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, ledgerStandInCall{Method: "RegisteredBranches", Tx: tx, Project: project})
	if err := f.failure("RegisteredBranches"); err != nil {
		return nil, err
	}
	return slices.Clone(f.branches[project]), nil
}

func (f *fakeLedger) AgentLinks(tx *gorm.DB, filter ledger.LinkFilter) ([]ledger.AgentLink, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, ledgerStandInCall{Method: "AgentLinks", Tx: tx, LinkFilter: filter})
	if err := f.failure("AgentLinks"); err != nil {
		return nil, err
	}
	return slices.Clone(f.agentLinks[filter.Project]), nil
}

func (f *fakeLedger) Usual(tx *gorm.DB, project external.ProjectID, kind ledger.Kind, from ledger.Event, to []ledger.Event) (time.Duration, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	toCopy := slices.Clone(to)
	f.calls = append(f.calls, ledgerStandInCall{
		Method:  "Usual",
		Tx:      tx,
		Project: project,
		Kind:    kind,
		From:    from,
		To:      toCopy,
	})
	if err := f.failure("Usual"); err != nil {
		return 0, 0, err
	}
	u := f.usual[usualKey{Kind: kind, From: from, To: joinLedgerEvents(to)}]
	return u.Median, u.Count, nil
}

func joinLedgerEvents(events []ledger.Event) string {
	parts := make([]string, len(events))
	for i, event := range events {
		parts[i] = string(event)
	}
	return strings.Join(parts, ",")
}

func (f *fakeLedger) UsualCI(tx *gorm.DB, project external.ProjectID) (time.Duration, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, ledgerStandInCall{Method: "UsualCI", Tx: tx, Project: project})
	if err := f.failure("UsualCI"); err != nil {
		return 0, 0, err
	}
	return f.usualCI.Median, f.usualCI.Count, nil
}

func (f *fakeLedger) UnitOf(tx *gorm.DB, project external.ProjectID, commit string) (ledger.ItemID, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, ledgerStandInCall{Method: "UnitOf", Tx: tx, Project: project, Commit: commit})
	if err := f.failure("UnitOf"); err != nil {
		return 0, false, err
	}
	unit, ok := f.unitOf[project][commit]
	return unit, ok, nil
}

func (f *fakeLedger) OriginsFrom(tx *gorm.DB) (ledger.ItemID, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, ledgerStandInCall{Method: "OriginsFrom", Tx: tx})
	if err := f.failure("OriginsFrom"); err != nil {
		return 0, err
	}
	return f.originsFrom, nil
}

func (f *fakeLedger) Origins(tx *gorm.DB, ids []ledger.ItemID) (map[ledger.ItemID]ledger.DefectOrigin, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, ledgerStandInCall{Method: "Origins", Tx: tx, Items: slices.Clone(ids)})
	if err := f.failure("Origins"); err != nil {
		return nil, err
	}
	wanted := make(map[ledger.ItemID]bool, len(ids))
	for _, id := range ids {
		wanted[id] = true
	}
	out := make(map[ledger.ItemID]ledger.DefectOrigin)
	for id, origin := range f.origins {
		if wanted[id] {
			out[id] = origin
		}
	}
	return out, nil
}

func (f *fakeLedger) Traces(tx *gorm.DB, ids []ledger.ItemID) (map[ledger.ItemID][]ledger.OriginTrace, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, ledgerStandInCall{Method: "Traces", Tx: tx, Items: slices.Clone(ids)})
	if err := f.failure("Traces"); err != nil {
		return nil, err
	}
	wanted := make(map[ledger.ItemID]bool, len(ids))
	for _, id := range ids {
		wanted[id] = true
	}
	out := make(map[ledger.ItemID][]ledger.OriginTrace)
	for id, traces := range f.traces {
		if wanted[id] {
			out[id] = slices.Clone(traces)
		}
	}
	return out, nil
}

func (f *fakeLedger) Changes(tx *gorm.DB, after int64, limit int) ([]ledger.Change, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, ledgerStandInCall{Method: "Changes", Tx: tx, After: after, Limit: limit})
	if err := f.failure("Changes"); err != nil {
		return nil, err
	}
	out := make([]ledger.Change, 0, len(f.changes))
	for _, change := range f.changes {
		if change.Seq > after {
			out = append(out, change)
		}
	}
	slices.SortFunc(out, func(a, b ledger.Change) int {
		if a.Seq < b.Seq {
			return -1
		}
		if a.Seq > b.Seq {
			return 1
		}
		return 0
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (f *fakeLedger) Waits(tx *gorm.DB, filter ledger.WaitFilter) ([]ledger.Wait, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, ledgerStandInCall{Method: "Waits", Tx: tx, Project: filter.Project, WaitFilter: filter})
	if err := f.failure("Waits"); err != nil {
		return nil, err
	}
	out := make([]ledger.Wait, 0, len(f.waits))
	for _, wait := range f.waits {
		if filter.Project != 0 && wait.Project != filter.Project {
			continue
		}
		if filter.Item != 0 && wait.Item != filter.Item {
			continue
		}
		if filter.Kind != "" && wait.Kind != filter.Kind {
			continue
		}
		if filter.StartedBy != 0 && wait.StartedBy != filter.StartedBy {
			continue
		}
		if filter.Open != nil && wait.EndedAt.IsZero() != *filter.Open {
			continue
		}
		out = append(out, wait)
	}
	slices.SortFunc(out, func(a, b ledger.Wait) int {
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})
	return out, nil
}

func (f *fakeLedger) InProgress(tx *gorm.DB) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, ledgerStandInCall{Method: "InProgress", Tx: tx})
	if err := f.failure("InProgress"); err != nil {
		return false, err
	}
	return f.inProgress, nil
}

func (f *fakeLedger) SizeOf(tx *gorm.DB, event ledger.EventID) ledger.Size {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, ledgerStandInCall{Method: "SizeOf", Tx: tx, EventID: event})
	return f.sizes[event]
}

func (f *fakeLedger) LastSeq(tx *gorm.DB) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, ledgerStandInCall{Method: "LastSeq", Tx: tx})
	if err := f.failure("LastSeq"); err != nil {
		return 0, err
	}
	var maxSeq int64
	for _, change := range f.changes {
		if change.Seq > maxSeq {
			maxSeq = change.Seq
		}
	}
	return maxSeq, nil
}

func (f *fakeLedger) Subscribe() <-chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	ch := make(chan struct{}, 1)
	f.subscribers = append(f.subscribers, ch)
	return ch
}

func (f *fakeLedger) signalChanges() {
	f.mu.Lock()
	channels := append([]chan struct{}(nil), f.subscribers...)
	f.mu.Unlock()
	for _, ch := range channels {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func loadStandInDecisions(tx *gorm.DB) ([]ledger.Decision, error) {
	var rows []standInDecisionRow
	if err := tx.Table(standInDecisionTable).Order("id").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]ledger.Decision, 0, len(rows))
	for _, row := range rows {
		var options []string
		if err := json.Unmarshal([]byte(row.Options), &options); err != nil {
			return nil, err
		}
		out = append(out, ledger.Decision{
			ID:       ledger.DecisionID(row.ID),
			Project:  row.ProjectID,
			Item:     row.ItemID,
			Question: row.Question,
			Options:  options,
			Choice:   row.Choice,
			Reason:   row.Reason,
			Undo:     row.Undo,
			By:       row.By,
			At:       row.At,
		})
	}
	return out, nil
}

type fakeSessions struct {
	session.Service

	mu        sync.Mutex
	current   map[session.SessionID]session.SessionID
	missing   map[session.SessionID]bool
	currentTx []*gorm.DB
	err       error
}

func newFakeSessions() *fakeSessions {
	return &fakeSessions{
		current: make(map[session.SessionID]session.SessionID),
		missing: make(map[session.SessionID]bool),
	}
}

// leaveOutOfCurrent makes CurrentOf return no entry for id.
func (f *fakeSessions) leaveOutOfCurrent(id session.SessionID) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.missing[id] = true
}

// putCurrent makes CurrentOf map from to to; a zero to stands for a retirement without a hand-over.
func (f *fakeSessions) putCurrent(from, to session.SessionID) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.current[from] = to
}

func (f *fakeSessions) failCurrentOf(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

func (f *fakeSessions) currentOfTxs() []*gorm.DB {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.currentTx)
}

func (f *fakeSessions) CurrentOf(tx *gorm.DB, ids []session.SessionID) (map[session.SessionID]session.SessionID, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.currentTx = append(f.currentTx, tx)
	if f.err != nil {
		return nil, f.err
	}
	out := make(map[session.SessionID]session.SessionID, len(ids))
	for _, id := range ids {
		if id == 0 || f.missing[id] {
			continue
		}
		if to, ok := f.current[id]; ok {
			out[id] = to
			continue
		}
		out[id] = id
	}
	return out, nil
}

type outageCall struct {
	Project external.ProjectID
	Since   time.Time
	Tx      *gorm.DB
}

type fakeExternal struct {
	external.Service

	mu          sync.Mutex
	outages     map[external.ProjectID][]external.Outage
	outagesFn   func(tx *gorm.DB, project external.ProjectID, since time.Time) ([]external.Outage, error)
	outageCalls []outageCall

	facts          map[external.ProjectID]external.Facts
	factsFn        func(tx *gorm.DB, project external.ProjectID) (external.Facts, error)
	targets        map[external.ProjectID][]external.TargetCommit
	projects       map[external.ProjectID]external.Project
	failures       map[string]error
	calls          []externalStandInCall
	reachCalls     []reachStandInCall
	notReachableFn func(ctx context.Context, id external.ProjectID, from string, commits []string) ([]string, error)
	listFn         func(tx *gorm.DB) ([]external.Project, error)
	refreshFn      func(ctx context.Context, id external.ProjectID) error
}

type reachStandInCall struct {
	Project external.ProjectID
	From    string
	Commits []string
}

type externalStandInCall struct {
	Method  string
	Tx      *gorm.DB
	Project external.ProjectID
}

func (f *fakeExternal) failure(method string) error {
	if f.failures == nil {
		return nil
	}
	return f.failures[method]
}

func (f *fakeExternal) failOn(method string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failures == nil {
		f.failures = make(map[string]error)
	}
	if err == nil {
		delete(f.failures, method)
		return
	}
	f.failures[method] = err
}

func (f *fakeExternal) putFacts(project external.ProjectID, facts external.Facts) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.facts == nil {
		f.facts = make(map[external.ProjectID]external.Facts)
	}
	f.facts[project] = facts
}

func (f *fakeExternal) putTargetCommits(project external.ProjectID, commits ...external.TargetCommit) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.targets == nil {
		f.targets = make(map[external.ProjectID][]external.TargetCommit)
	}
	f.targets[project] = append([]external.TargetCommit(nil), commits...)
}

func (f *fakeExternal) putProject(project external.Project) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.projects == nil {
		f.projects = make(map[external.ProjectID]external.Project)
	}
	f.projects[project.ID] = project
}

func newFakeExternal() *fakeExternal {
	return &fakeExternal{outages: make(map[external.ProjectID][]external.Outage)}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *syncBuffer) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Reset()
}

func newTestLogger() (*syncBuffer, *slog.Logger) {
	buf := &syncBuffer{}
	return buf, slog.New(slog.NewTextHandler(buf, nil))
}

func (f *fakeExternal) putOutages(project external.ProjectID, outages ...external.Outage) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.outages == nil {
		f.outages = make(map[external.ProjectID][]external.Outage)
	}
	f.outages[project] = append([]external.Outage(nil), outages...)
}

func (f *fakeExternal) Outages(tx *gorm.DB, project external.ProjectID, since time.Time) ([]external.Outage, error) {
	f.mu.Lock()
	f.outageCalls = append(f.outageCalls, outageCall{Project: project, Since: since, Tx: tx})
	fn := f.outagesFn
	list := append([]external.Outage(nil), f.outages[project]...)
	f.mu.Unlock()
	if fn != nil {
		return fn(tx, project, since)
	}
	overlapping := make([]external.Outage, 0, len(list))
	for _, outage := range list {
		if !outage.To.IsZero() && !outage.To.After(since) {
			continue
		}
		overlapping = append(overlapping, outage)
	}
	return overlapping, nil
}

func (f *fakeExternal) putFactsFn(fn func(tx *gorm.DB, project external.ProjectID) (external.Facts, error)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.factsFn = fn
}

func (f *fakeExternal) Facts(tx *gorm.DB, project external.ProjectID) (external.Facts, error) {
	f.mu.Lock()
	f.calls = append(f.calls, externalStandInCall{Method: "Facts", Tx: tx, Project: project})
	failure := f.failure("Facts")
	fn := f.factsFn
	facts := f.facts[project]
	if facts.ReadAt != nil {
		readAt := make(map[external.Source]time.Time, len(facts.ReadAt))
		for source, at := range facts.ReadAt {
			readAt[source] = at
		}
		facts.ReadAt = readAt
	}
	f.mu.Unlock()
	if failure != nil {
		return external.Facts{}, failure
	}
	if fn != nil {
		return fn(tx, project)
	}
	return facts, nil
}

func (f *fakeExternal) TargetCommits(tx *gorm.DB, project external.ProjectID) ([]external.TargetCommit, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, externalStandInCall{Method: "TargetCommits", Tx: tx, Project: project})
	if err := f.failure("TargetCommits"); err != nil {
		return nil, err
	}
	return slices.Clone(f.targets[project]), nil
}

func (f *fakeExternal) putNotReachable(fn func(ctx context.Context, id external.ProjectID, from string, commits []string) ([]string, error)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.notReachableFn = fn
}

func (f *fakeExternal) NotReachable(ctx context.Context, id external.ProjectID, from string, commits []string) ([]string, error) {
	f.mu.Lock()
	f.calls = append(f.calls, externalStandInCall{Method: "NotReachable", Project: id})
	f.reachCalls = append(f.reachCalls, reachStandInCall{Project: id, From: from, Commits: slices.Clone(commits)})
	fn := f.notReachableFn
	failure := f.failure("NotReachable")
	f.mu.Unlock()
	if failure != nil {
		return nil, failure
	}
	if fn != nil {
		return fn(ctx, id, from, commits)
	}
	return nil, nil
}

func (f *fakeExternal) putList(fn func(tx *gorm.DB) ([]external.Project, error)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listFn = fn
}

func (f *fakeExternal) putRefresh(fn func(ctx context.Context, id external.ProjectID) error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refreshFn = fn
}

func (f *fakeExternal) List(tx *gorm.DB) ([]external.Project, error) {
	f.mu.Lock()
	f.calls = append(f.calls, externalStandInCall{Method: "List", Tx: tx})
	fn := f.listFn
	failure := f.failure("List")
	projects := make([]external.Project, 0, len(f.projects))
	for _, project := range f.projects {
		projects = append(projects, project)
	}
	f.mu.Unlock()
	if failure != nil {
		return nil, failure
	}
	if fn != nil {
		return fn(tx)
	}
	slices.SortFunc(projects, func(a, b external.Project) int {
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})
	return projects, nil
}

func (f *fakeExternal) Refresh(ctx context.Context, id external.ProjectID) error {
	f.mu.Lock()
	f.calls = append(f.calls, externalStandInCall{Method: "Refresh", Project: id})
	fn := f.refreshFn
	failure := f.failure("Refresh")
	f.mu.Unlock()
	if failure != nil {
		return failure
	}
	if fn != nil {
		return fn(ctx, id)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return nil
}

// TestFakeExternalGetUnknownProject checks the fake reports an unregistered project as unknown-project.
func TestFakeExternalGetUnknownProject(t *testing.T) {
	t.Parallel()

	f := newFakeExternal()
	_, err := f.Get(nil, 7)
	code, ok := apperr.CodeOf(err)
	if !ok || code != apperr.UnknownProject {
		t.Fatalf("fakeExternal.Get unknown project error = %v, want unknown-project", err)
	}
}

// TestFakeExternalNotReachableFailureReadUnderLock checks the fake reads the NotReachable failure under its lock.
func TestFakeExternalNotReachableFailureReadUnderLock(t *testing.T) {
	t.Parallel()

	f := newFakeExternal()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 200 {
			f.failOn("NotReachable", errors.New("unavailable"))
			f.failOn("NotReachable", nil)
		}
	}()
	for range 200 {
		_, _ = f.NotReachable(context.Background(), 1, "from", []string{"commit"})
	}
	<-done
}

func (f *fakeExternal) Get(tx *gorm.DB, id external.ProjectID) (external.Project, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, externalStandInCall{Method: "Get", Tx: tx, Project: id})
	if err := f.failure("Get"); err != nil {
		return external.Project{}, err
	}
	project, ok := f.projects[id]
	if !ok {
		return external.Project{}, apperr.New(apperr.UnknownProject, "project %d is not registered", id)
	}
	return project, nil
}
