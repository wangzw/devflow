package ledger

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"reflect"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/vislake/speed/pkg/core"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

type fixture struct {
	db       *gorm.DB
	clock    *testclock.Clock
	sessions *fakeSessions
	external *fakeExternal
	fault    *dbtest.WriteFault
	svc      *service
}

type toolResult struct {
	Status int
	Code   apperr.Code
	Body   json.RawMessage
}

var (
	ledgerTestDBTemplateOnce sync.Once
	ledgerTestDBTemplate     *dbtest.Template
	ledgerTestDBTemplateErr  error
)

func ledgerTestDB(t testing.TB) *dbtest.Template {
	t.Helper()
	ledgerTestDBTemplateOnce.Do(func() {
		ledgerTestDBTemplate, ledgerTestDBTemplateErr = dbtest.NewTemplate(t, ledgerTestDBTemplateDir, Module(Options{}))
	})
	if ledgerTestDBTemplateErr != nil {
		t.Fatalf("prepare ledger test database template: %v", ledgerTestDBTemplateErr)
	}
	return ledgerTestDBTemplate
}

func newFixture(t testing.TB) *fixture {
	t.Helper()
	clk := testclock.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	fault := dbtest.NewWriteFault()
	db := ledgerTestDB(t).Open(t,
		Module(Options{Clock: clk}),
		core.Module{Name: "ledger-test-fault", Resources: []any{fault.Plugin()}},
	)
	ext := newFakeExternal(t, db)
	sessions := newFakeSessions(ext)
	svc := newService(db, ext, sessions, clk)
	return &fixture{
		db:       db,
		clock:    clk,
		sessions: sessions,
		external: ext,
		fault:    fault,
		svc:      svc,
	}
}

type fakeSessionContextKey struct{}

func withSession(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, fakeSessionContextKey{}, name)
}

func sessionNameFromContext(ctx context.Context) string {
	name, _ := ctx.Value(fakeSessionContextKey{}).(string)
	return name
}

type fakeSessions struct {
	ext         *fakeExternal
	mu          sync.Mutex
	nextID      session.SessionID
	byName      map[string]session.Session
	byID        map[session.SessionID]session.Session
	afterByName map[string]func()
}

var _ session.Service = (*fakeSessions)(nil)

func newFakeSessions(ext *fakeExternal) *fakeSessions {
	return &fakeSessions{
		ext:    ext,
		byName: make(map[string]session.Session),
		byID:   make(map[session.SessionID]session.Session),
	}
}

func (f *fakeSessions) add(name string, project external.ProjectID, peersAddress ...string) session.SessionID {
	f.mu.Lock()
	defer f.mu.Unlock()
	if existing, ok := f.byName[name]; ok {
		existing.Project = project
		if len(peersAddress) > 0 {
			existing.PeersAddress = peersAddress[0]
		}
		f.byName[name] = existing
		f.byID[existing.ID] = existing
		return existing.ID
	}
	f.nextID++
	address := ""
	if len(peersAddress) > 0 {
		address = peersAddress[0]
	}
	s := session.Session{ID: f.nextID, Name: name, Project: project, PeersAddress: address}
	f.byName[name] = s
	f.byID[s.ID] = s
	return s.ID
}

func (f *fakeSessions) Require(ctx context.Context, tx *gorm.DB) (session.Caller, error) {
	name := sessionNameFromContext(ctx)
	if name == "" {
		return session.Caller{}, apperr.New(apperr.NoSessionKey, "session has no identifier; start it with the startup script")
	}
	f.mu.Lock()
	s, ok := f.byName[name]
	f.mu.Unlock()
	if !ok {
		return session.Caller{}, apperr.New(apperr.NotRegistered, "register first")
	}
	return session.Caller{Session: s, Key: name}, nil
}

func (f *fakeSessions) ProjectOf(ctx context.Context, tx *gorm.DB, explicit string) (external.Project, error) {
	if explicit != "" {
		project, ok := f.ext.projectByName(explicit)
		if !ok {
			return external.Project{}, apperr.New(apperr.UnknownProject, "project %q is not registered", explicit)
		}
		return project, nil
	}
	caller, err := f.Require(ctx, tx)
	if err != nil {
		return external.Project{}, err
	}
	if caller.Session.Project == 0 {
		return external.Project{}, apperr.New(apperr.InvalidArgument, "project was not given and the session has no default project")
	}
	project, ok := f.ext.projectByID(caller.Session.Project)
	if !ok {
		return external.Project{}, apperr.New(apperr.UnknownProject, "project %d is not registered", caller.Session.Project)
	}
	return project, nil
}

// onceAfterByName runs fn once, right after the next ByName for name has read the session it returns.
func (f *fakeSessions) onceAfterByName(name string, fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.afterByName == nil {
		f.afterByName = make(map[string]func())
	}
	f.afterByName[name] = fn
}

func (f *fakeSessions) ByName(tx *gorm.DB, name string) (session.Session, error) {
	f.mu.Lock()
	s, ok := f.byName[name]
	after := f.afterByName[name]
	delete(f.afterByName, name)
	f.mu.Unlock()
	if after != nil {
		after()
	}
	if !ok {
		return session.Session{}, apperr.New(apperr.UnknownSession, "no session named %q", name)
	}
	return s, nil
}

func (f *fakeSessions) Names(tx *gorm.DB, ids []session.SessionID) (map[session.SessionID]string, error) {
	out := make(map[session.SessionID]string, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, id := range ids {
		if s, ok := f.byID[id]; ok {
			out[id] = s.Name
		}
	}
	return out, nil
}

func (f *fakeSessions) ByKey(tx *gorm.DB, key string) (session.SessionID, bool, error) {
	f.mu.Lock()
	s, ok := f.byName[key]
	f.mu.Unlock()
	if !ok {
		return 0, false, nil
	}
	return s.ID, true, nil
}

func (f *fakeSessions) All(tx *gorm.DB) ([]session.Session, error) {
	f.mu.Lock()
	out := make([]session.Session, 0, len(f.byID))
	for _, s := range f.byID {
		out = append(out, s)
	}
	f.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (f *fakeSessions) PeersAddress(tx *gorm.DB, id session.SessionID) (string, error) {
	f.mu.Lock()
	s, ok := f.byID[id]
	f.mu.Unlock()
	if !ok {
		return "", apperr.New(apperr.UnknownSession, "no session with ID %d", id)
	}
	return s.PeersAddress, nil
}

func (f *fakeSessions) PeersAddresses(tx *gorm.DB) (map[session.SessionID]string, error) {
	f.mu.Lock()
	ids := make([]session.SessionID, 0, len(f.byID))
	for id := range f.byID {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	out := make(map[session.SessionID]string, len(ids))
	for _, id := range ids {
		if address := f.byID[id].PeersAddress; address != "" {
			out[id] = address
		}
	}
	f.mu.Unlock()
	return out, nil
}

func (f *fakeSessions) CurrentOf(tx *gorm.DB, ids []session.SessionID) (map[session.SessionID]session.SessionID, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[session.SessionID]session.SessionID, len(ids))
	for _, id := range ids {
		if id == 0 {
			continue
		}
		at := id
		for steps := 0; at != 0; steps++ {
			s, ok := f.byID[at]
			if !ok || s.RetiredAt.IsZero() {
				break
			}
			if steps > len(f.byID) {
				return nil, apperr.New(apperr.Internal, "the hand-over chain of session %d loops", id)
			}
			at = s.HandedOverTo
		}
		out[id] = at
	}
	return out, nil
}

func (f *fakeSessions) Displaced(context.Context) (<-chan struct{}, func()) {
	ch := make(chan struct{})
	close(ch)
	return ch, func() {}
}

func (f *fakeSessions) SetHandoverSteps(...session.HandoverStep) {}

type fakeExternal struct {
	t  testing.TB
	db *gorm.DB

	mu       sync.Mutex
	projects map[external.ProjectID]external.Project
	nextID   external.ProjectID
	calls    map[string]int

	changes        []external.Change
	nextSeq        int64
	subscribers    map[int]chan struct{}
	nextSubscriber int

	RegisterFn       func(ctx context.Context, path, target string) (external.Project, error)
	LocateFn         func(ctx context.Context, dir string) (clone, name string, err error)
	AddCloneFn       func(tx *gorm.DB, id external.ProjectID, clone string) error
	FindFn           func(tx *gorm.DB, name string) (external.Project, error)
	GetFn            func(tx *gorm.DB, id external.ProjectID) (external.Project, error)
	ListFn           func(tx *gorm.DB) ([]external.Project, error)
	FactsFn          func(tx *gorm.DB, id external.ProjectID) (external.Facts, error)
	TargetCommitsFn  func(tx *gorm.DB, id external.ProjectID) ([]external.TargetCommit, error)
	OutagesFn        func(tx *gorm.DB, id external.ProjectID, since time.Time) ([]external.Outage, error)
	ResolveCommitFn  func(ctx context.Context, id external.ProjectID, sha string) (external.Commit, external.CommitState, error)
	OnTargetFn       func(ctx context.Context, id external.ProjectID, commit string) (bool, error)
	NotReachableFn   func(ctx context.Context, id external.ProjectID, from string, commits []string) ([]string, error)
	SegmentCommitsFn func(ctx context.Context, id external.ProjectID, tip, base string) ([]string, error)
	ChangeSizeFn     func(ctx context.Context, id external.ProjectID, tip, base string) (external.Size, error)
	ChangeIdentityFn func(ctx context.Context, id external.ProjectID, base, tip string) (external.ChangeIdentity, error)
	BlameFn          func(ctx context.Context, id external.ProjectID, commit string) ([]external.Blamed, error)
	RefreshFn        func(ctx context.Context, id external.ProjectID) error
}

var (
	_ external.Service               = (*fakeExternal)(nil)
	_ external.ChangeIdentityService = (*fakeExternal)(nil)
)

func newFakeExternal(t testing.TB, db *gorm.DB) *fakeExternal {
	return &fakeExternal{
		t:           t,
		db:          db,
		projects:    make(map[external.ProjectID]external.Project),
		calls:       make(map[string]int),
		subscribers: make(map[int]chan struct{}),
	}
}

func (f *fakeExternal) addProject(name string) external.ProjectID {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	project := external.Project{ID: f.nextID, Name: name}
	f.projects[project.ID] = project
	return project.ID
}

func (f *fakeExternal) projectByName(name string) (external.Project, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, project := range f.projects {
		if strings.EqualFold(project.Name, name) {
			return project, true
		}
	}
	return external.Project{}, false
}

func (f *fakeExternal) projectByID(id external.ProjectID) (external.Project, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	project, ok := f.projects[id]
	return project, ok
}

func (f *fakeExternal) recordCall(method string) {
	f.mu.Lock()
	f.calls[method]++
	f.mu.Unlock()
}

func (f *fakeExternal) callCount(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[method]
}

var dbtxWriteFunction = runtime.FuncForPC(reflect.ValueOf(dbtx.Write).Pointer()).Name()

// checkOutsideTransaction reports whether the calling goroutine runs the call
// outside a dbtx.Write transaction. Probing the SQLite write lock from another
// connection would confuse a concurrent writer's lock with the caller's own.
func (f *fakeExternal) checkOutsideTransaction(method string) bool {
	if f.db == nil {
		return true
	}
	if insideWriteTransaction() {
		if f.t != nil {
			f.t.Errorf("fakeExternal: %s must run outside a write transaction", method)
		}
		return false
	}
	return true
}

func insideWriteTransaction() bool {
	var pcs [64]uintptr
	n := runtime.Callers(2, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	for {
		frame, more := frames.Next()
		if frame.Function == dbtxWriteFunction {
			return true
		}
		if !more {
			return false
		}
	}
}

func (f *fakeExternal) Register(ctx context.Context, path, target string) (external.Project, error) {
	f.recordCall("Register")
	if !f.checkOutsideTransaction("Register") {
		return external.Project{}, nil
	}
	f.mu.Lock()
	fn := f.RegisterFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, path, target)
	}
	return external.Project{}, nil
}

func (f *fakeExternal) Locate(ctx context.Context, dir string) (string, string, error) {
	f.recordCall("Locate")
	if !f.checkOutsideTransaction("Locate") {
		return "", "", nil
	}
	f.mu.Lock()
	fn := f.LocateFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, dir)
	}
	return "", "", nil
}

func (f *fakeExternal) AddClone(tx *gorm.DB, id external.ProjectID, clone string) error {
	f.recordCall("AddClone")
	f.mu.Lock()
	fn := f.AddCloneFn
	f.mu.Unlock()
	if fn != nil {
		return fn(tx, id, clone)
	}
	return nil
}

func (f *fakeExternal) Find(tx *gorm.DB, name string) (external.Project, error) {
	f.recordCall("Find")
	f.mu.Lock()
	fn := f.FindFn
	f.mu.Unlock()
	if fn != nil {
		return fn(tx, name)
	}
	return external.Project{}, nil
}

func (f *fakeExternal) Get(tx *gorm.DB, id external.ProjectID) (external.Project, error) {
	f.recordCall("Get")
	f.mu.Lock()
	fn := f.GetFn
	f.mu.Unlock()
	if fn != nil {
		return fn(tx, id)
	}
	return external.Project{}, nil
}

func (f *fakeExternal) List(tx *gorm.DB) ([]external.Project, error) {
	f.recordCall("List")
	f.mu.Lock()
	fn := f.ListFn
	f.mu.Unlock()
	if fn != nil {
		return fn(tx)
	}
	return nil, nil
}

func (f *fakeExternal) Facts(tx *gorm.DB, id external.ProjectID) (external.Facts, error) {
	f.recordCall("Facts")
	f.mu.Lock()
	fn := f.FactsFn
	f.mu.Unlock()
	if fn != nil {
		return fn(tx, id)
	}
	return external.Facts{}, nil
}

func (f *fakeExternal) TargetCommits(tx *gorm.DB, id external.ProjectID) ([]external.TargetCommit, error) {
	f.recordCall("TargetCommits")
	f.mu.Lock()
	fn := f.TargetCommitsFn
	f.mu.Unlock()
	if fn != nil {
		return fn(tx, id)
	}
	return nil, nil
}

func (f *fakeExternal) Outages(tx *gorm.DB, id external.ProjectID, since time.Time) ([]external.Outage, error) {
	f.recordCall("Outages")
	f.mu.Lock()
	fn := f.OutagesFn
	f.mu.Unlock()
	if fn != nil {
		return fn(tx, id, since)
	}
	return nil, nil
}

func (f *fakeExternal) ResolveCommit(ctx context.Context, id external.ProjectID, sha string) (external.Commit, external.CommitState, error) {
	f.recordCall("ResolveCommit")
	if !f.checkOutsideTransaction("ResolveCommit") {
		return external.Commit{}, "", nil
	}
	f.mu.Lock()
	fn := f.ResolveCommitFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, id, sha)
	}
	return external.Commit{}, "", nil
}

func (f *fakeExternal) OnTarget(ctx context.Context, id external.ProjectID, commit string) (bool, error) {
	f.recordCall("OnTarget")
	if !f.checkOutsideTransaction("OnTarget") {
		return false, nil
	}
	f.mu.Lock()
	fn := f.OnTargetFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, id, commit)
	}
	return false, nil
}

func (f *fakeExternal) NotReachable(ctx context.Context, id external.ProjectID, from string, commits []string) ([]string, error) {
	f.recordCall("NotReachable")
	if !f.checkOutsideTransaction("NotReachable") {
		return nil, nil
	}
	f.mu.Lock()
	fn := f.NotReachableFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, id, from, commits)
	}
	return nil, nil
}

func (f *fakeExternal) SegmentCommits(ctx context.Context, id external.ProjectID, tip, base string) ([]string, error) {
	f.recordCall("SegmentCommits")
	if !f.checkOutsideTransaction("SegmentCommits") {
		return nil, nil
	}
	f.mu.Lock()
	fn := f.SegmentCommitsFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, id, tip, base)
	}
	return nil, nil
}

func (f *fakeExternal) ChangeSize(ctx context.Context, id external.ProjectID, tip, base string) (external.Size, error) {
	f.recordCall("ChangeSize")
	if !f.checkOutsideTransaction("ChangeSize") {
		return external.Size{}, nil
	}
	f.mu.Lock()
	fn := f.ChangeSizeFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, id, tip, base)
	}
	return external.Size{}, nil
}

func (f *fakeExternal) ChangeIdentity(ctx context.Context, id external.ProjectID, base, tip string) (external.ChangeIdentity, error) {
	f.recordCall("ChangeIdentity")
	if !f.checkOutsideTransaction("ChangeIdentity") {
		return external.ChangeIdentity{}, nil
	}
	f.mu.Lock()
	fn := f.ChangeIdentityFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, id, base, tip)
	}
	return external.ChangeIdentity{}, nil
}

func (f *fakeExternal) Blame(ctx context.Context, id external.ProjectID, commit string) ([]external.Blamed, error) {
	f.recordCall("Blame")
	if !f.checkOutsideTransaction("Blame") {
		return []external.Blamed{}, nil
	}
	f.mu.Lock()
	fn := f.BlameFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, id, commit)
	}
	return []external.Blamed{}, nil
}

func (f *fakeExternal) Token(ctx context.Context) (string, error) {
	f.recordCall("Token")
	return "", nil
}

func (f *fakeExternal) ValidateSegmentLinear(ctx context.Context, id external.ProjectID, base, head string) (external.LinearState, error) {
	f.recordCall("ValidateSegmentLinear")
	return "", nil
}

func (f *fakeExternal) SegmentDiffFiles(ctx context.Context, id external.ProjectID, base, head string) ([]string, error) {
	f.recordCall("SegmentDiffFiles")
	return nil, nil
}

func (f *fakeExternal) LocalCommitRelation(ctx context.Context, id external.ProjectID, base, head string) (external.CommitRelation, error) {
	f.recordCall("LocalCommitRelation")
	return "", nil
}

func (f *fakeExternal) Refresh(ctx context.Context, id external.ProjectID) error {
	f.recordCall("Refresh")
	if !f.checkOutsideTransaction("Refresh") {
		return nil
	}
	f.mu.Lock()
	fn := f.RefreshFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, id)
	}
	return nil
}

func (f *fakeExternal) IssueComments(tx *gorm.DB, id external.ProjectID, issue int, after, through int64, except []int64) (external.CommentCount, error) {
	return external.CommentCount{}, nil
}

func (f *fakeExternal) CommentedIssues(tx *gorm.DB, through int64) ([]external.IssueRef, error) {
	return nil, nil
}

func (f *fakeExternal) Changes(tx *gorm.DB, after int64, limit int) ([]external.Change, error) {
	f.recordCall("Changes")
	if limit <= 0 {
		return nil, apperr.New(apperr.InvalidArgument, "limit must be greater than zero")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]external.Change, 0, limit)
	for _, change := range f.changes {
		if change.Seq <= after {
			continue
		}
		out = append(out, change)
		if len(out) == limit {
			break
		}
	}
	return out, nil
}

func (f *fakeExternal) Subscribe() <-chan struct{} {
	f.recordCall("Subscribe")
	f.mu.Lock()
	defer f.mu.Unlock()
	ch := make(chan struct{}, 1)
	f.nextSubscriber++
	f.subscribers[f.nextSubscriber] = ch
	return ch
}

func (f *fakeExternal) addChange(change external.Change) {
	f.mu.Lock()
	f.nextSeq++
	change.Seq = f.nextSeq
	f.changes = append(f.changes, change)
	chans := f.subscriberChannelsLocked()
	f.mu.Unlock()
	signalChannels(chans)
}

func (f *fakeExternal) signal() {
	f.mu.Lock()
	chans := f.subscriberChannelsLocked()
	f.mu.Unlock()
	signalChannels(chans)
}

func (f *fakeExternal) subscriberChannelsLocked() []chan struct{} {
	chans := make([]chan struct{}, 0, len(f.subscribers))
	for _, ch := range f.subscribers {
		chans = append(chans, ch)
	}
	return chans
}

func signalChannels(chans []chan struct{}) {
	for _, ch := range chans {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (f *fixture) lookupTool(name string) (tool, bool) {
	for _, tl := range tools() {
		if !tl.implemented() {
			continue
		}
		id := tl.operation.Descriptor().ID
		if id == name || id == "ledger."+name {
			return tl, true
		}
	}
	return tool{}, false
}

const ginModeChildEnv = "DEVFLOW_GIN_MODE_CHILD"

// TestGinMode checks that a test running alone, with GIN_MODE unset, builds a gin engine without gin's debug-mode warning.
func TestGinMode(t *testing.T) {
	if os.Getenv(ginModeChildEnv) == "1" {
		f := newFixture(t)
		f.call(t, "engineer-1", "ledger.link_agent", map[string]any{})
		return
	}
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	env := make([]string, 0, len(os.Environ())+1)
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, "GIN_MODE=") || strings.HasPrefix(entry, ginModeChildEnv+"=") {
			continue
		}
		env = append(env, entry)
	}
	env = append(env, ginModeChildEnv+"=1")
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+regexp.QuoteMeta(t.Name())+"$", "-test.count=1", "-test.v")
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("child test timed out:\n%s", out)
	}
	if err != nil {
		t.Fatalf("child test failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "--- PASS: "+t.Name()) {
		t.Fatalf("child test did not run %s:\n%s", t.Name(), out)
	}
	if strings.Contains(string(out), "[GIN-debug]") {
		t.Fatalf("gin printed a debug-mode warning:\n%s", out)
	}
}

func (f *fixture) call(t testing.TB, as, name string, args any) toolResult {
	t.Helper()
	tl, ok := f.lookupTool(name)
	if !ok {
		t.Fatalf("ledger: tool %q is not implemented", name)
	}
	desc := tl.operation.Descriptor()
	path := tl.spec.ResolvePath(desc.Path)
	var body []byte
	if desc.Method == http.MethodGet {
		query, err := encodeQuery(args)
		if err != nil {
			t.Fatalf("ledger: encoding query for %s: %v", name, err)
		}
		if len(query) > 0 {
			path += "?" + query.Encode()
		}
	} else {
		encoded, err := encodeBody(args)
		if err != nil {
			t.Fatalf("ledger: encoding body for %s: %v", name, err)
		}
		body = encoded
	}
	var requestBody io.Reader
	if body != nil {
		requestBody = bytes.NewReader(body)
	}
	req := httptest.NewRequest(desc.Method, path, requestBody)
	if as != "" {
		req.Header.Set("Devflow-Session", as)
		req = req.WithContext(withSession(req.Context(), as))
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = req
	tl.handler(f.svc)(c)

	result := toolResult{Status: recorder.Code}
	if trimmed := bytes.TrimSpace(recorder.Body.Bytes()); len(trimmed) > 0 {
		result.Body = append(json.RawMessage(nil), trimmed...)
	}
	if result.Status < 200 || result.Status >= 300 {
		var problem struct {
			Type string `json:"type"`
		}
		if len(result.Body) > 0 && json.Unmarshal(result.Body, &problem) == nil {
			if code, ok := apperr.FromType(problem.Type); ok {
				result.Code = code
			}
		}
	}
	return result
}

func encodeBody(args any) ([]byte, error) {
	switch value := args.(type) {
	case nil:
		return nil, nil
	case json.RawMessage:
		return []byte(value), nil
	case []byte:
		return value, nil
	default:
		return json.Marshal(args)
	}
}

func encodeQuery(args any) (url.Values, error) {
	if args == nil {
		return nil, nil
	}
	if values, ok := args.(url.Values); ok {
		return values, nil
	}
	value := reflect.ValueOf(args)
	for value.Kind() == reflect.Pointer || value.Kind() == reflect.Interface {
		if value.IsNil() {
			return nil, nil
		}
		value = value.Elem()
	}
	values := url.Values{}
	switch value.Kind() {
	case reflect.Map:
		if value.Type().Key().Kind() != reflect.String {
			return nil, fmt.Errorf("query map keys must be strings, not %s", value.Type().Key())
		}
		iter := value.MapRange()
		for iter.Next() {
			if err := addQueryValue(values, iter.Key().String(), iter.Value()); err != nil {
				return nil, err
			}
		}
	case reflect.Struct:
		kind := value.Type()
		for i := 0; i < value.NumField(); i++ {
			field := kind.Field(i)
			if field.PkgPath != "" {
				continue
			}
			name := field.Tag.Get("query")
			if name == "" {
				name = field.Tag.Get("json")
			}
			if name == "-" {
				continue
			}
			if comma := strings.IndexByte(name, ','); comma >= 0 {
				name = name[:comma]
			}
			if name == "" {
				name = field.Name
			}
			if err := addQueryValue(values, name, value.Field(i)); err != nil {
				return nil, err
			}
		}
	default:
		return nil, fmt.Errorf("query arguments must be a map or struct, not %s", value.Kind())
	}
	return values, nil
}

func addQueryValue(values url.Values, name string, value reflect.Value) error {
	if !value.IsValid() {
		return nil
	}
	for value.Kind() == reflect.Pointer || value.Kind() == reflect.Interface {
		if value.IsNil() {
			return nil
		}
		value = value.Elem()
	}
	switch value.Kind() {
	case reflect.Slice, reflect.Array:
		for i := 0; i < value.Len(); i++ {
			if err := addQueryValue(values, name, value.Index(i)); err != nil {
				return err
			}
		}
	case reflect.String:
		values.Add(name, value.String())
	case reflect.Bool,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		values.Add(name, fmt.Sprint(value.Interface()))
	default:
		return fmt.Errorf("query value %q has unsupported type %s", name, value.Type())
	}
	return nil
}

func countEventRowsRead(t *testing.T, db *gorm.DB, fn func()) int {
	t.Helper()
	var rows atomic.Int64
	const name = "ledger-test-count-event-rows"
	cb := db.Callback().Query()
	eventSlice := reflect.TypeOf([]eventRow{})
	if err := cb.After("gorm:query").Register(name, func(tx *gorm.DB) {
		if tx.Statement == nil || tx.Statement.Dest == nil {
			return
		}
		value := reflect.ValueOf(tx.Statement.Dest)
		for value.Kind() == reflect.Pointer {
			if value.IsNil() {
				return
			}
			value = value.Elem()
		}
		if value.Kind() == reflect.Slice && value.Type() == eventSlice {
			rows.Add(int64(value.Len()))
		}
	}); err != nil {
		t.Fatalf("registering event row counter: %v", err)
	}
	defer func() {
		if err := cb.Remove(name); err != nil {
			t.Errorf("removing event row counter: %v", err)
		}
	}()
	fn()
	return int(rows.Load())
}

func (f *fixture) event(t testing.TB, as string, e newEvent) EventID {
	t.Helper()
	var id EventID
	err := f.svc.write(t.Context(), f.clock.Now(), func(w *writer) error {
		if as != "" {
			s, err := f.sessions.ByName(w.tx, as)
			if err != nil {
				return err
			}
			w.by = s.ID
		}
		var err error
		id, err = w.addEvent(e)
		return err
	})
	if err != nil {
		t.Fatalf("ledger: recording fixture event: %v", err)
	}
	return id
}
