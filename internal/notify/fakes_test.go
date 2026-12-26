package notify

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/train"
)

type changeQuery struct {
	after  int64
	limit  int
	handle *gorm.DB
}

type handleCall struct {
	method string
	handle *gorm.DB
}

type fakeIssueComment struct {
	project   external.ProjectID
	issue     int
	seq       int64
	createdAt time.Time
}

type issueCommentsQuery struct {
	handle  *gorm.DB
	project external.ProjectID
	issue   int
	after   int64
	through int64
	except  []int64
}

type fakeExternal struct {
	external.Service

	mu         sync.Mutex
	projects   map[external.ProjectID]external.Project
	getErr     error
	getErrByID map[external.ProjectID]error
	getCalls   int
	getHandle  *gorm.DB

	changes      []external.Change
	changesErr   error
	changesCalls []changeQuery
	handles      []handleCall
	subscribers  map[int]chan struct{}
	nextSub      int

	issueComments      []fakeIssueComment
	issueCommentsErr   error
	issueCommentsCalls []issueCommentsQuery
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

func (f *fakeExternal) recordHandleLocked(method string, handle *gorm.DB) {
	f.handles = append(f.handles, handleCall{method: method, handle: handle})
}

func (f *fakeExternal) handlesSnapshot() []handleCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]handleCall(nil), f.handles...)
}

func (f *fakeExternal) resetHandles() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.handles = nil
}

func (f *fakeExternal) changeQueries() []changeQuery {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]changeQuery(nil), f.changesCalls...)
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
	f.recordHandleLocked("Get", handle)
	f.mu.Unlock()
	if err != nil {
		return external.Project{}, err
	}
	if !ok {
		return external.Project{}, fmt.Errorf("fakeExternal: project %d not found", id)
	}
	return project, nil
}

func (f *fakeExternal) putChange(c external.Change) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.changes = append(f.changes, c)
}

func (f *fakeExternal) setChangesErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.changesErr = err
}

func (f *fakeExternal) changesCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.changesCalls)
}

func (f *fakeExternal) Changes(handle *gorm.DB, after int64, limit int) ([]external.Change, error) {
	f.mu.Lock()
	f.changesCalls = append(f.changesCalls, changeQuery{after: after, limit: limit, handle: handle})
	f.recordHandleLocked("Changes", handle)
	if limit <= 0 {
		f.mu.Unlock()
		return nil, fmt.Errorf("fakeExternal: Changes limit %d must be positive", limit)
	}
	err := f.changesErr
	var out []external.Change
	for _, c := range f.changes {
		if c.Seq > after {
			out = append(out, c)
		}
	}
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (f *fakeExternal) CommentedIssues(handle *gorm.DB, through int64) ([]external.IssueRef, error) {
	f.mu.Lock()
	f.recordHandleLocked("CommentedIssues", handle)
	err := f.issueCommentsErr
	records := append([]fakeIssueComment(nil), f.issueComments...)
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	seen := make(map[external.IssueRef]struct{})
	out := make([]external.IssueRef, 0)
	for _, rec := range records {
		if rec.seq > through {
			continue
		}
		ref := external.IssueRef{ProjectID: rec.project, Issue: rec.issue}
		if _, ok := seen[ref]; ok {
			continue
		}
		seen[ref] = struct{}{}
		out = append(out, ref)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ProjectID != out[j].ProjectID {
			return out[i].ProjectID < out[j].ProjectID
		}
		return out[i].Issue < out[j].Issue
	})
	return out, nil
}

func (f *fakeExternal) putIssueComment(project external.ProjectID, issue int, seq int64, at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.issueComments = append(f.issueComments, fakeIssueComment{
		project: project, issue: issue, seq: seq, createdAt: at,
	})
}

func (f *fakeExternal) setIssueCommentsErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.issueCommentsErr = err
}

func (f *fakeExternal) issueCommentsQueries() []issueCommentsQuery {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]issueCommentsQuery, len(f.issueCommentsCalls))
	for i, q := range f.issueCommentsCalls {
		q.except = append([]int64(nil), q.except...)
		out[i] = q
	}
	return out
}

func (f *fakeExternal) IssueComments(handle *gorm.DB, id external.ProjectID, issue int, after, through int64, except []int64) (external.CommentCount, error) {
	f.mu.Lock()
	f.issueCommentsCalls = append(f.issueCommentsCalls, issueCommentsQuery{
		handle: handle, project: id, issue: issue, after: after, through: through,
		except: append([]int64(nil), except...),
	})
	f.recordHandleLocked("IssueComments", handle)
	err := f.issueCommentsErr
	records := append([]fakeIssueComment(nil), f.issueComments...)
	f.mu.Unlock()
	if err != nil {
		return external.CommentCount{}, err
	}
	excluded := make(map[int64]struct{}, len(except))
	for _, seq := range except {
		excluded[seq] = struct{}{}
	}
	var out external.CommentCount
	for _, rec := range records {
		if rec.project != id || rec.issue != issue || rec.seq <= after || rec.seq > through {
			continue
		}
		if _, skip := excluded[rec.seq]; skip {
			continue
		}
		out.Count++
		if rec.createdAt.After(out.Latest) {
			out.Latest = rec.createdAt
		}
	}
	return out, nil
}

func (f *fakeExternal) Subscribe() <-chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.subscribers == nil {
		f.subscribers = make(map[int]chan struct{})
	}
	ch := make(chan struct{}, 1)
	f.nextSub++
	f.subscribers[f.nextSub] = ch
	return ch
}

func (f *fakeExternal) signal() {
	f.mu.Lock()
	subscribers := make([]chan struct{}, 0, len(f.subscribers))
	for _, ch := range f.subscribers {
		subscribers = append(subscribers, ch)
	}
	f.mu.Unlock()
	for _, ch := range subscribers {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

type fakeSession struct {
	session.Service

	mu            sync.Mutex
	caller        session.Caller
	requireErr    error
	requireFn     func(context.Context, *gorm.DB) (session.Caller, error)
	requireCalls  int
	requireHandle *gorm.DB
	requireCtx    context.Context
	requireHook   func(context.Context, *gorm.DB)
	displacedFn   func(context.Context) (<-chan struct{}, func())
	names         map[session.SessionID]string
	namesErr      error
	namesCalls    int
	namesIDs      []session.SessionID
	namesHandle   *gorm.DB

	sessions  []session.Session
	allErr    error
	allCalls  int
	allHandle *gorm.DB

	addresses            map[session.SessionID]string
	peersAddressErr      error
	peersAddressesErr    error
	peersAddressCalls    int
	peersAddressHandle   *gorm.DB
	peersAddressesCalls  int
	peersAddressesHandle *gorm.DB
	peersAddressesHook   func(*gorm.DB)

	current       map[session.SessionID]session.SessionID
	currentErr    error
	currentHandle *gorm.DB
}

func (f *fakeSession) setCaller(c session.Caller) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.caller = c
}

func (f *fakeSession) setRequireErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requireErr = err
}

func (f *fakeSession) setRequireFn(fn func(context.Context, *gorm.DB) (session.Caller, error)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requireFn = fn
}

func (f *fakeSession) setDisplacedFn(fn func(context.Context) (<-chan struct{}, func())) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.displacedFn = fn
}

func (f *fakeSession) setNames(names map[session.SessionID]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.names = make(map[session.SessionID]string, len(names))
	for id, name := range names {
		f.names[id] = name
	}
}

func (f *fakeSession) putName(id session.SessionID, name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.names == nil {
		f.names = make(map[session.SessionID]string)
	}
	f.names[id] = name
}

func (f *fakeSession) setNamesErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.namesErr = err
}

func (f *fakeSession) setSessions(sessions ...session.Session) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessions = append([]session.Session(nil), sessions...)
}

func (f *fakeSession) setAllErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.allErr = err
}

func (f *fakeSession) setAddress(id session.SessionID, address string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.addresses == nil {
		f.addresses = make(map[session.SessionID]string)
	}
	f.addresses[id] = address
}

func (f *fakeSession) setPeersAddressErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.peersAddressErr = err
}

func (f *fakeSession) setPeersAddressesErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.peersAddressesErr = err
}

func (f *fakeSession) setPeersAddressesHook(hook func(*gorm.DB)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.peersAddressesHook = hook
}

func (f *fakeSession) peersAddressCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.peersAddressCalls
}

func (f *fakeSession) peersAddressesCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.peersAddressesCalls
}

func (f *fakeSession) lastPeersAddressHandle() *gorm.DB {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.peersAddressHandle
}

func (f *fakeSession) lastPeersAddressesHandle() *gorm.DB {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.peersAddressesHandle
}

func (f *fakeSession) allCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.allCalls
}

func (f *fakeSession) lastAllHandle() *gorm.DB {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.allHandle
}

func (f *fakeSession) setRequireHook(hook func(context.Context, *gorm.DB)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requireHook = hook
}

func (f *fakeSession) requireCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requireCalls
}

func (f *fakeSession) namesCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.namesCalls
}

func (f *fakeSession) lastRequireHandle() *gorm.DB {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requireHandle
}

func (f *fakeSession) lastRequireContext() context.Context {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requireCtx
}

func (f *fakeSession) lastNamesHandle() *gorm.DB {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.namesHandle
}

func (f *fakeSession) lastNamesIDs() []session.SessionID {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]session.SessionID(nil), f.namesIDs...)
}

func (f *fakeSession) Require(ctx context.Context, tx *gorm.DB) (session.Caller, error) {
	f.mu.Lock()
	f.requireCalls++
	f.requireHandle = tx
	f.requireCtx = ctx
	hook := f.requireHook
	caller := f.caller
	err := f.requireErr
	fn := f.requireFn
	f.mu.Unlock()
	if hook != nil {
		hook(ctx, tx)
	}
	if fn != nil {
		return fn(ctx, tx)
	}
	if err != nil {
		return session.Caller{}, err
	}
	return caller, nil
}

func (f *fakeSession) All(tx *gorm.DB) ([]session.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.allCalls++
	f.allHandle = tx
	if f.allErr != nil {
		return nil, f.allErr
	}
	out := append([]session.Session(nil), f.sessions...)
	for i := range out {
		if address, ok := f.addresses[out[i].ID]; ok {
			out[i].PeersAddress = address
		}
	}
	return out, nil
}

func (f *fakeSession) PeersAddress(tx *gorm.DB, id session.SessionID) (string, error) {
	f.mu.Lock()
	f.peersAddressCalls++
	f.peersAddressHandle = tx
	err := f.peersAddressErr
	address, known := f.addresses[id]
	if !known {
		for _, s := range f.sessions {
			if s.ID == id {
				address = s.PeersAddress
				known = true
				break
			}
		}
	}
	f.mu.Unlock()
	if err != nil {
		return "", err
	}
	if !known {
		return "", apperr.New(apperr.UnknownSession, "fakeSession: no session with ID %d", id)
	}
	return address, nil
}

func (f *fakeSession) PeersAddresses(tx *gorm.DB) (map[session.SessionID]string, error) {
	f.mu.Lock()
	f.peersAddressesCalls++
	f.peersAddressesHandle = tx
	hook := f.peersAddressesHook
	err := f.peersAddressesErr
	out := make(map[session.SessionID]string)
	for id, address := range f.addresses {
		if address != "" {
			out[id] = address
		}
	}
	for _, s := range f.sessions {
		if _, inTable := f.addresses[s.ID]; inTable {
			continue
		}
		if s.PeersAddress != "" {
			out[s.ID] = s.PeersAddress
		}
	}
	f.mu.Unlock()
	if hook != nil {
		hook(tx)
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (f *fakeSession) Names(tx *gorm.DB, ids []session.SessionID) (map[session.SessionID]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.namesCalls++
	f.namesHandle = tx
	f.namesIDs = append([]session.SessionID(nil), ids...)
	if f.namesErr != nil {
		return nil, f.namesErr
	}
	out := make(map[session.SessionID]string, len(ids))
	for _, id := range ids {
		if name, ok := f.names[id]; ok {
			out[id] = name
		}
	}
	return out, nil
}

func (f *fakeSession) setCurrent(id, current session.SessionID) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.current == nil {
		f.current = make(map[session.SessionID]session.SessionID)
	}
	f.current[id] = current
}

func (f *fakeSession) setCurrentErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.currentErr = err
}

func (f *fakeSession) lastCurrentOfHandle() *gorm.DB {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.currentHandle
}

func (f *fakeSession) CurrentOf(tx *gorm.DB, ids []session.SessionID) (map[session.SessionID]session.SessionID, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.currentHandle = tx
	if f.currentErr != nil {
		return nil, f.currentErr
	}
	out := make(map[session.SessionID]session.SessionID, len(ids))
	for _, id := range ids {
		if id == 0 {
			continue
		}
		if current, ok := f.current[id]; ok {
			out[id] = current
			continue
		}
		out[id] = id
	}
	return out, nil
}

func (f *fakeSession) Displaced(ctx context.Context) (<-chan struct{}, func()) {
	f.mu.Lock()
	fn := f.displacedFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx)
	}
	ch := make(chan struct{})
	close(ch)
	return ch, func() {}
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

type segmentKey struct {
	project external.ProjectID
	branch  string
	commit  string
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

	segmentUnits      map[segmentKey][]ledger.ItemID
	segmentUnitsErr   error
	segmentUnitsCalls []segmentKey

	openAssignees      map[external.ProjectID][]session.SessionID
	openAssigneesErr   error
	openAssigneesCalls []external.ProjectID

	getManyErr   error
	getManyCalls [][]ledger.ItemID

	changes      []ledger.Change
	changesErr   error
	changesCalls []changeQuery
	handles      []handleCall
	subscribers  map[int]chan struct{}
	nextSub      int

	now            func() time.Time
	waits          []ledger.Wait
	lastRecorded   map[session.SessionID]time.Time
	raised         []ledger.SessionQuestion
	resolved       []sessionQuestionResolve
	afterCommits   int
	questionHandle *gorm.DB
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

func (f *fakeLedger) recordHandleLocked(method string, handle *gorm.DB) {
	f.handles = append(f.handles, handleCall{method: method, handle: handle})
}

func (f *fakeLedger) handlesSnapshot() []handleCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]handleCall(nil), f.handles...)
}

func (f *fakeLedger) resetHandles() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.handles = nil
}

func (f *fakeLedger) changeQueries() []changeQuery {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]changeQuery(nil), f.changesCalls...)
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

func (f *fakeLedger) putSegmentUnits(project external.ProjectID, branch, commit string, ids ...ledger.ItemID) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.segmentUnits == nil {
		f.segmentUnits = make(map[segmentKey][]ledger.ItemID)
	}
	f.segmentUnits[segmentKey{project: project, branch: branch, commit: commit}] = append([]ledger.ItemID(nil), ids...)
}

func (f *fakeLedger) setSegmentUnitsErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.segmentUnitsErr = err
}

func (f *fakeLedger) segmentUnitsQueries() []segmentKey {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]segmentKey(nil), f.segmentUnitsCalls...)
}

func (f *fakeLedger) putOpenAssignees(project external.ProjectID, ids ...session.SessionID) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.openAssignees == nil {
		f.openAssignees = make(map[external.ProjectID][]session.SessionID)
	}
	f.openAssignees[project] = append([]session.SessionID(nil), ids...)
}

func (f *fakeLedger) setOpenAssigneesErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.openAssigneesErr = err
}

func (f *fakeLedger) openAssigneesCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.openAssigneesCalls)
}

func (f *fakeLedger) setGetManyErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.getManyErr = err
}

func (f *fakeLedger) getManyKeys() [][]ledger.ItemID {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([][]ledger.ItemID, len(f.getManyCalls))
	for i, ids := range f.getManyCalls {
		out[i] = append([]ledger.ItemID(nil), ids...)
	}
	return out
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
	f.segmentUnitsErr = err
	f.openAssigneesErr = err
	f.getManyErr = err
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
	f.recordHandleLocked("Get", handle)
	f.mu.Unlock()
	if err != nil {
		return ledger.Item{}, err
	}
	if !ok {
		return ledger.Item{}, fmt.Errorf("fakeLedger: item %d not found", id)
	}
	return item, nil
}

func (f *fakeLedger) removeByIssue(project external.ProjectID, number int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.byIssue, issueKey{project: project, number: number})
}

func (f *fakeLedger) ByIssue(handle *gorm.DB, project external.ProjectID, number int) (ledger.Item, error) {
	f.mu.Lock()
	f.recordHandleLocked("ByIssue", handle)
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

func (f *fakeLedger) Summary(handle *gorm.DB, id ledger.ItemID) (string, error) {
	f.mu.Lock()
	f.recordHandleLocked("Summary", handle)
	summary := f.summary[id]
	err := f.summaryErr
	f.summaryCalls++
	f.mu.Unlock()
	if err != nil {
		return "", err
	}
	return summary, nil
}

func (f *fakeLedger) Events(handle *gorm.DB, id ledger.ItemID) ([]ledger.EventRecord, error) {
	f.mu.Lock()
	f.recordHandleLocked("Events", handle)
	events := append([]ledger.EventRecord(nil), f.events[id]...)
	err := f.eventsErr
	f.eventsCalls++
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return events, nil
}

func (f *fakeLedger) Pendings(handle *gorm.DB, filter ledger.Filter) ([]ledger.Pending, error) {
	f.mu.Lock()
	f.recordHandleLocked("Pendings", handle)
	f.pendingsFilters = append(f.pendingsFilters, filter)
	err := f.pendingsErr
	var out []ledger.Pending
	for _, pending := range f.pendings {
		if filter.Pending != 0 && pending.ID != filter.Pending {
			continue
		}
		if !filter.From.IsZero() {
			end := pending.ResolvedAt
			if end.IsZero() {
				end = f.nowLocked()
			}
			if !pending.RaisedAt.Before(filter.To) || end.Before(filter.From) {
				continue
			}
		}
		out = append(out, pending)
	}
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (f *fakeLedger) Owners(handle *gorm.DB, project external.ProjectID) ([]session.SessionID, error) {
	f.mu.Lock()
	f.recordHandleLocked("Owners", handle)
	owners := append([]session.SessionID(nil), f.owners[project]...)
	err := f.ownersErr
	f.ownersCalls++
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return owners, nil
}

func (f *fakeLedger) UnitOf(handle *gorm.DB, project external.ProjectID, commit string) (ledger.ItemID, bool, error) {
	f.mu.Lock()
	f.recordHandleLocked("UnitOf", handle)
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

func (f *fakeLedger) UnitsOfSegment(handle *gorm.DB, project external.ProjectID, branch, commit string) ([]ledger.ItemID, error) {
	f.mu.Lock()
	f.recordHandleLocked("UnitsOfSegment", handle)
	key := segmentKey{project: project, branch: branch, commit: commit}
	ids := append([]ledger.ItemID(nil), f.segmentUnits[key]...)
	err := f.segmentUnitsErr
	f.segmentUnitsCalls = append(f.segmentUnitsCalls, key)
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return append([]ledger.ItemID{}, ids...), nil
}

func (f *fakeLedger) OpenUnitAssignees(handle *gorm.DB, project external.ProjectID) ([]session.SessionID, error) {
	f.mu.Lock()
	f.recordHandleLocked("OpenUnitAssignees", handle)
	ids := append([]session.SessionID(nil), f.openAssignees[project]...)
	err := f.openAssigneesErr
	f.openAssigneesCalls = append(f.openAssigneesCalls, project)
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return append([]session.SessionID{}, ids...), nil
}

func (f *fakeLedger) GetMany(handle *gorm.DB, ids []ledger.ItemID) (map[ledger.ItemID]ledger.Item, error) {
	f.mu.Lock()
	f.recordHandleLocked("GetMany", handle)
	f.getManyCalls = append(f.getManyCalls, append([]ledger.ItemID(nil), ids...))
	err := f.getManyErr
	if err != nil {
		f.mu.Unlock()
		return nil, err
	}
	out := make(map[ledger.ItemID]ledger.Item, len(ids))
	for _, id := range ids {
		item, ok := f.items[id]
		if !ok {
			f.mu.Unlock()
			return nil, fmt.Errorf("fakeLedger: item %d not found", id)
		}
		out[id] = item
	}
	f.mu.Unlock()
	return out, nil
}

func (f *fakeLedger) putChange(c ledger.Change) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.changes = append(f.changes, c)
}

func (f *fakeLedger) addChange(c ledger.Change) {
	f.putChange(c)
	f.signal()
}

func (f *fakeLedger) signal() {
	f.mu.Lock()
	subscribers := make([]chan struct{}, 0, len(f.subscribers))
	for _, ch := range f.subscribers {
		subscribers = append(subscribers, ch)
	}
	f.mu.Unlock()
	for _, ch := range subscribers {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (f *fakeLedger) setChangesErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.changesErr = err
}

func (f *fakeLedger) changesCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.changesCalls)
}

func (f *fakeLedger) Changes(handle *gorm.DB, after int64, limit int) ([]ledger.Change, error) {
	f.mu.Lock()
	f.changesCalls = append(f.changesCalls, changeQuery{after: after, limit: limit, handle: handle})
	f.recordHandleLocked("Changes", handle)
	err := f.changesErr
	var out []ledger.Change
	for _, c := range f.changes {
		if c.Seq > after {
			out = append(out, c)
		}
	}
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (f *fakeLedger) LastSeq(handle *gorm.DB) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recordHandleLocked("LastSeq", handle)
	if f.changesErr != nil {
		return 0, f.changesErr
	}
	var maxSeq int64
	for _, c := range f.changes {
		if c.Seq > maxSeq {
			maxSeq = c.Seq
		}
	}
	return maxSeq, nil
}

func (f *fakeLedger) Subscribe() <-chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.subscribers == nil {
		f.subscribers = make(map[int]chan struct{})
	}
	ch := make(chan struct{}, 1)
	f.nextSub++
	f.subscribers[f.nextSub] = ch
	return ch
}

func (f *fakeLedger) nowLocked() time.Time {
	if f.now != nil {
		return f.now().UTC()
	}
	return time.Now().UTC()
}

func (f *fakeLedger) List(handle *gorm.DB, filter ledger.Filter) ([]ledger.Item, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recordHandleLocked("List", handle)
	out := make([]ledger.Item, 0, len(f.items))
	for _, item := range f.items {
		if filter.Project != 0 && item.Project != filter.Project {
			continue
		}
		if len(filter.Kinds) > 0 && !slices.Contains(filter.Kinds, item.Kind) {
			continue
		}
		if filter.Ended != nil && item.Ended != *filter.Ended {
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
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (f *fakeLedger) putWait(w ledger.Wait) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.waits = append(f.waits, w)
}

func (f *fakeLedger) Waits(handle *gorm.DB, filter ledger.WaitFilter) ([]ledger.Wait, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recordHandleLocked("Waits", handle)
	out := make([]ledger.Wait, 0, len(f.waits))
	for _, w := range f.waits {
		if filter.ID != 0 && w.ID != filter.ID {
			continue
		}
		if filter.Project != 0 && w.Project != filter.Project {
			continue
		}
		if filter.StartedBy != 0 && w.StartedBy != filter.StartedBy {
			continue
		}
		if filter.Open != nil && w.EndedAt.IsZero() != *filter.Open {
			continue
		}
		out = append(out, w)
	}
	return out, nil
}

func (f *fakeLedger) putLastRecorded(id session.SessionID, at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.lastRecorded == nil {
		f.lastRecorded = make(map[session.SessionID]time.Time)
	}
	f.lastRecorded[id] = at
}

func (f *fakeLedger) LastRecorded(handle *gorm.DB, id session.SessionID) (time.Time, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recordHandleLocked("LastRecorded", handle)
	return f.lastRecorded[id], nil
}

func (f *fakeLedger) RaiseSessionQuestion(handle *gorm.DB, q ledger.SessionQuestion) (ledger.PendingID, func(), error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recordHandleLocked("RaiseSessionQuestion", handle)
	f.questionHandle = handle
	q.Options = append([]string(nil), q.Options...)
	f.raised = append(f.raised, q)
	for _, p := range f.pendings {
		if p.Session == q.Session && p.ResolvedAt.IsZero() {
			return p.ID, f.afterCommit, nil
		}
	}
	var next ledger.PendingID
	for _, p := range f.pendings {
		if p.ID > next {
			next = p.ID
		}
	}
	next++
	f.pendings = append(f.pendings, ledger.Pending{
		ID:       next,
		Project:  q.Project,
		Kind:     ledger.PendingDecision,
		Question: q.Question,
		Context:  q.Context,
		Options:  q.Options,
		RaisedAt: f.nowLocked(),
		Session:  q.Session,
	})
	return next, f.afterCommit, nil
}

func (f *fakeLedger) ResolveSessionQuestion(handle *gorm.DB, id ledger.PendingID, resolution string) (func(), error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recordHandleLocked("ResolveSessionQuestion", handle)
	f.questionHandle = handle
	f.resolved = append(f.resolved, sessionQuestionResolve{id: id, resolution: resolution})
	for i, p := range f.pendings {
		if p.ID != id {
			continue
		}
		if p.ResolvedAt.IsZero() {
			f.pendings[i].Resolution = resolution
			f.pendings[i].ResolvedAt = f.nowLocked()
		}
		return f.afterCommit, nil
	}
	return func() {}, apperr.New(apperr.NotFound, "fakeLedger: pending item %d does not exist", id)
}

func (f *fakeLedger) afterCommit() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.afterCommits++
}

func (f *fakeLedger) resolveByUser(id ledger.PendingID, by session.SessionID, resolution string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, p := range f.pendings {
		if p.ID == id {
			f.pendings[i].Resolution = resolution
			f.pendings[i].ResolvedBy = by
			f.pendings[i].ResolvedAt = f.nowLocked()
		}
	}
}

func (f *fakeLedger) raisedQuestions() []ledger.SessionQuestion {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]ledger.SessionQuestion(nil), f.raised...)
}

func (f *fakeLedger) resolvedQuestions() []sessionQuestionResolve {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]sessionQuestionResolve(nil), f.resolved...)
}

func (f *fakeLedger) sessionQuestions() []ledger.Pending {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []ledger.Pending
	for _, p := range f.pendings {
		if p.Session != 0 {
			out = append(out, p)
		}
	}
	return out
}

func (f *fakeLedger) afterCommitCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.afterCommits
}

func (f *fakeLedger) lastQuestionHandle() *gorm.DB {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.questionHandle
}

type trainEventsQuery struct {
	after  int64
	limit  int
	handle *gorm.DB
}

type fakeTrainManager struct {
	train.ManagerService

	mu sync.Mutex

	startCalls   int
	stopCalls    int
	resolveCalls int

	events      []train.SourceEvent
	eventsErr   error
	eventsCalls []trainEventsQuery

	boundsOldest int64
	boundsLatest int64
	boundsErr    error
	boundsCalls  []*gorm.DB

	subscribeCalls int
	subscribers    map[int]chan struct{}
	nextSub        int
}

func (f *fakeTrainManager) putEvent(event train.SourceEvent) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, event)
}

func (f *fakeTrainManager) setBounds(oldest, latest int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.boundsOldest = oldest
	f.boundsLatest = latest
}

func (f *fakeTrainManager) setBoundsErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.boundsErr = err
}

func (f *fakeTrainManager) setEventsErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.eventsErr = err
}

func (f *fakeTrainManager) eventsQueries() []trainEventsQuery {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]trainEventsQuery(nil), f.eventsCalls...)
}

func (f *fakeTrainManager) boundsSnapshot() []*gorm.DB {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*gorm.DB(nil), f.boundsCalls...)
}

func (f *fakeTrainManager) subscribeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.subscribeCalls
}

func (f *fakeTrainManager) startCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.startCalls
}

func (f *fakeTrainManager) stopCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stopCalls
}

func (f *fakeTrainManager) resolveCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.resolveCalls
}

func (f *fakeTrainManager) Start(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.startCalls++
	return nil
}

func (f *fakeTrainManager) Stop(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopCalls++
	return nil
}

func (f *fakeTrainManager) Resolve(context.Context, string) (*train.Service, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resolveCalls++
	return nil, nil
}

func (f *fakeTrainManager) SourceEvents(handle *gorm.DB, after int64, limit int) ([]train.SourceEvent, error) {
	f.mu.Lock()
	f.eventsCalls = append(f.eventsCalls, trainEventsQuery{after: after, limit: limit, handle: handle})
	err := f.eventsErr
	events := append([]train.SourceEvent(nil), f.events...)
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	sort.Slice(events, func(i, j int) bool { return events[i].ID < events[j].ID })
	out := make([]train.SourceEvent, 0, limit)
	for _, event := range events {
		if event.ID <= after {
			continue
		}
		out = append(out, event)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (f *fakeTrainManager) SourceBounds(handle *gorm.DB) (oldest, latest int64, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.boundsCalls = append(f.boundsCalls, handle)
	if f.boundsErr != nil {
		return 0, 0, f.boundsErr
	}
	return f.boundsOldest, f.boundsLatest, nil
}

func (f *fakeTrainManager) Subscribe() <-chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.subscribers == nil {
		f.subscribers = make(map[int]chan struct{})
	}
	ch := make(chan struct{}, 1)
	f.nextSub++
	f.subscribeCalls++
	f.subscribers[f.nextSub] = ch
	return ch
}

func (f *fakeTrainManager) signal() {
	f.mu.Lock()
	subscribers := make([]chan struct{}, 0, len(f.subscribers))
	for _, ch := range f.subscribers {
		subscribers = append(subscribers, ch)
	}
	f.mu.Unlock()
	for _, ch := range subscribers {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}
