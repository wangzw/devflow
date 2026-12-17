package notify

import (
	"fmt"
	"sync"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
)

type fakeExternal struct {
	external.Service

	mu         sync.Mutex
	projects   map[external.ProjectID]external.Project
	getErr     error
	getErrByID map[external.ProjectID]error
	getCalls   int
	getHandle  *gorm.DB
}

func (f *fakeExternal) putProject(p external.Project) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.projects == nil {
		f.projects = make(map[external.ProjectID]external.Project)
	}
	f.projects[p.ID] = p
}

func (f *fakeExternal) setGetErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.getErr = err
}

func (f *fakeExternal) lastGetHandle() *gorm.DB {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.getHandle
}

func (f *fakeExternal) setGetErrFor(id external.ProjectID, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.getErrByID == nil {
		f.getErrByID = make(map[external.ProjectID]error)
	}
	f.getErrByID[id] = err
}

func (f *fakeExternal) getCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.getCalls
}

func (f *fakeExternal) Get(handle *gorm.DB, id external.ProjectID) (external.Project, error) {
	f.mu.Lock()
	project, ok := f.projects[id]
	err := f.getErr
	if err == nil {
		err = f.getErrByID[id]
	}
	f.getCalls++
	f.getHandle = handle
	f.mu.Unlock()
	if err != nil {
		return external.Project{}, err
	}
	if !ok {
		return external.Project{}, fmt.Errorf("fakeExternal: project %d not found", id)
	}
	return project, nil
}

type fakeSession struct {
	session.Service
}

type issueKey struct {
	project external.ProjectID
	number  int
}

type unitOfKey struct {
	project external.ProjectID
	commit  string
}

type unitOfResult struct {
	id ledger.ItemID
	ok bool
}

type fakeLedger struct {
	ledger.Service

	mu        sync.Mutex
	items     map[ledger.ItemID]ledger.Item
	getErr    error
	getCalls  int
	getHandle *gorm.DB

	events      map[ledger.ItemID][]ledger.EventRecord
	eventsErr   error
	eventsCalls int

	summary      map[ledger.ItemID]string
	summaryErr   error
	summaryCalls int

	pendings        []ledger.Pending
	pendingsErr     error
	pendingsFilters []ledger.Filter

	byIssue      map[issueKey]ledger.Item
	byIssueErr   error
	byIssueCalls []issueKey

	owners      map[external.ProjectID][]session.SessionID
	ownersErr   error
	ownersCalls int

	unitOfs     map[unitOfKey]unitOfResult
	unitOfErr   error
	unitOfCalls []unitOfKey
}

func (f *fakeLedger) putItem(item ledger.Item) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.items == nil {
		f.items = make(map[ledger.ItemID]ledger.Item)
	}
	f.items[item.ID] = item
}

func (f *fakeLedger) setGetErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.getErr = err
}

func (f *fakeLedger) lastGetHandle() *gorm.DB {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.getHandle
}

func (f *fakeLedger) putEvents(id ledger.ItemID, events ...ledger.EventRecord) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.events == nil {
		f.events = make(map[ledger.ItemID][]ledger.EventRecord)
	}
	f.events[id] = append([]ledger.EventRecord(nil), events...)
}

func (f *fakeLedger) setEventsErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.eventsErr = err
}

func (f *fakeLedger) putSummary(id ledger.ItemID, summary string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.summary == nil {
		f.summary = make(map[ledger.ItemID]string)
	}
	f.summary[id] = summary
}

func (f *fakeLedger) setSummaryErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.summaryErr = err
}

func (f *fakeLedger) putPending(pending ledger.Pending) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pendings = append(f.pendings, pending)
}

func (f *fakeLedger) setPendingsErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pendingsErr = err
}

func (f *fakeLedger) putByIssue(project external.ProjectID, number int, item ledger.Item) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.byIssue == nil {
		f.byIssue = make(map[issueKey]ledger.Item)
	}
	f.byIssue[issueKey{project: project, number: number}] = item
}

func (f *fakeLedger) setByIssueErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.byIssueErr = err
}

func (f *fakeLedger) putOwners(project external.ProjectID, ids ...session.SessionID) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.owners == nil {
		f.owners = make(map[external.ProjectID][]session.SessionID)
	}
	f.owners[project] = append([]session.SessionID(nil), ids...)
}

func (f *fakeLedger) setOwnersErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ownersErr = err
}

func (f *fakeLedger) putUnitOf(project external.ProjectID, commit string, id ledger.ItemID) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.unitOfs == nil {
		f.unitOfs = make(map[unitOfKey]unitOfResult)
	}
	f.unitOfs[unitOfKey{project: project, commit: commit}] = unitOfResult{id: id, ok: true}
}

func (f *fakeLedger) setUnitOfErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unitOfErr = err
}

func (f *fakeLedger) setAllErrors(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.getErr = err
	f.eventsErr = err
	f.summaryErr = err
	f.pendingsErr = err
	f.byIssueErr = err
	f.ownersErr = err
	f.unitOfErr = err
}

func (f *fakeLedger) getCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.getCalls
}

func (f *fakeLedger) eventsCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.eventsCalls
}

func (f *fakeLedger) summaryCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.summaryCalls
}

func (f *fakeLedger) pendingsCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.pendingsFilters)
}

func (f *fakeLedger) byIssueCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.byIssueCalls)
}

func (f *fakeLedger) ownersCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ownersCalls
}

func (f *fakeLedger) unitOfCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.unitOfCalls)
}

func (f *fakeLedger) unitOfKeys() []unitOfKey {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]unitOfKey(nil), f.unitOfCalls...)
}

func (f *fakeLedger) byIssueKeys() []issueKey {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]issueKey(nil), f.byIssueCalls...)
}

func (f *fakeLedger) pendingFilters() []ledger.Filter {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]ledger.Filter(nil), f.pendingsFilters...)
}

func (f *fakeLedger) Get(handle *gorm.DB, id ledger.ItemID) (ledger.Item, error) {
	f.mu.Lock()
	item, ok := f.items[id]
	err := f.getErr
	f.getCalls++
	f.getHandle = handle
	f.mu.Unlock()
	if err != nil {
		return ledger.Item{}, err
	}
	if !ok {
		return ledger.Item{}, fmt.Errorf("fakeLedger: item %d not found", id)
	}
	return item, nil
}

func (f *fakeLedger) ByIssue(_ *gorm.DB, project external.ProjectID, number int) (ledger.Item, error) {
	f.mu.Lock()
	key := issueKey{project: project, number: number}
	item, ok := f.byIssue[key]
	err := f.byIssueErr
	f.byIssueCalls = append(f.byIssueCalls, key)
	f.mu.Unlock()
	if err != nil {
		return ledger.Item{}, err
	}
	if !ok {
		return ledger.Item{}, apperr.New(apperr.NotRecorded, "fakeLedger: issue %d is not recorded", number)
	}
	return item, nil
}

func (f *fakeLedger) Summary(_ *gorm.DB, id ledger.ItemID) (string, error) {
	f.mu.Lock()
	summary := f.summary[id]
	err := f.summaryErr
	f.summaryCalls++
	f.mu.Unlock()
	if err != nil {
		return "", err
	}
	return summary, nil
}

func (f *fakeLedger) Events(_ *gorm.DB, id ledger.ItemID) ([]ledger.EventRecord, error) {
	f.mu.Lock()
	events := append([]ledger.EventRecord(nil), f.events[id]...)
	err := f.eventsErr
	f.eventsCalls++
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return events, nil
}

func (f *fakeLedger) Pendings(_ *gorm.DB, filter ledger.Filter) ([]ledger.Pending, error) {
	f.mu.Lock()
	f.pendingsFilters = append(f.pendingsFilters, filter)
	err := f.pendingsErr
	var out []ledger.Pending
	for _, pending := range f.pendings {
		if filter.Pending != 0 && pending.ID != filter.Pending {
			continue
		}
		out = append(out, pending)
	}
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (f *fakeLedger) Owners(_ *gorm.DB, project external.ProjectID) ([]session.SessionID, error) {
	f.mu.Lock()
	owners := append([]session.SessionID(nil), f.owners[project]...)
	err := f.ownersErr
	f.ownersCalls++
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return owners, nil
}

func (f *fakeLedger) UnitOf(_ *gorm.DB, project external.ProjectID, commit string) (ledger.ItemID, bool, error) {
	f.mu.Lock()
	key := unitOfKey{project: project, commit: commit}
	result, ok := f.unitOfs[key]
	err := f.unitOfErr
	f.unitOfCalls = append(f.unitOfCalls, key)
	f.mu.Unlock()
	if err != nil {
		return 0, false, err
	}
	if !ok {
		return 0, false, nil
	}
	return result.id, result.ok, nil
}
