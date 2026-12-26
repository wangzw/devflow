package reconcile

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/db"
	speedhttp "github.com/vislake/speed/pkg/http"
	speedlog "github.com/vislake/speed/pkg/log"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/reconcile/rules"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/testclock"
	"github.com/wangzw/devflow/internal/train"
)

type toolsResolveCall struct {
	ctx     context.Context
	tx      *gorm.DB
	ref     string
	project string
}

type toolsDecisionCall struct {
	tx       *gorm.DB
	decision ledger.Decision
}

type toolsLedger struct {
	*fakeLedger

	mu            sync.Mutex
	resolveFn     func(context.Context, *gorm.DB, string, string) (ledger.Item, error)
	resolveCalls  []toolsResolveCall
	decisionCalls []toolsDecisionCall
}

func newToolsLedger() *toolsLedger {
	return &toolsLedger{fakeLedger: newFakeLedger()}
}

func (l *toolsLedger) ResolveItem(ctx context.Context, tx *gorm.DB, ref, project string) (ledger.Item, error) {
	l.mu.Lock()
	l.resolveCalls = append(l.resolveCalls, toolsResolveCall{ctx: ctx, tx: tx, ref: ref, project: project})
	fn := l.resolveFn
	l.mu.Unlock()
	if fn != nil {
		return fn(ctx, tx, ref, project)
	}
	return ledger.Item{}, apperr.New(apperr.NotFound, "item reference %s does not exist", ref)
}

func (l *toolsLedger) AddDecision(tx *gorm.DB, d ledger.Decision) (ledger.DecisionID, error) {
	l.mu.Lock()
	l.decisionCalls = append(l.decisionCalls, toolsDecisionCall{tx: tx, decision: d})
	l.mu.Unlock()
	return l.fakeLedger.AddDecision(tx, d)
}

func (l *toolsLedger) setResolveFn(fn func(context.Context, *gorm.DB, string, string) (ledger.Item, error)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.resolveFn = fn
}

func (l *toolsLedger) resetCalls() {
	l.mu.Lock()
	l.resolveCalls = nil
	l.decisionCalls = nil
	l.mu.Unlock()
	l.fakeLedger.mu.Lock()
	l.getCalls = 0
	l.ownersCalls = 0
	l.getTx = nil
	l.ownersTx = nil
	l.fakeLedger.mu.Unlock()
}

func (l *toolsLedger) resolveCallsSnapshot() []toolsResolveCall {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]toolsResolveCall(nil), l.resolveCalls...)
}

func (l *toolsLedger) decisionCallsSnapshot() []toolsDecisionCall {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]toolsDecisionCall(nil), l.decisionCalls...)
}

func (l *toolsLedger) getItemCallCount() int {
	l.fakeLedger.mu.Lock()
	defer l.fakeLedger.mu.Unlock()
	return l.getCalls
}

func (l *toolsLedger) getItemTx() *gorm.DB {
	l.fakeLedger.mu.Lock()
	defer l.fakeLedger.mu.Unlock()
	return l.getTx
}

type toolsExternalGetCall struct {
	tx *gorm.DB
	id external.ProjectID
}

type toolsExternal struct {
	*fakeExternal

	mu       sync.Mutex
	projects map[external.ProjectID]external.Project
	getFn    func(*gorm.DB, external.ProjectID) (external.Project, error)
	getCalls []toolsExternalGetCall
}

func newToolsExternal() *toolsExternal {
	return &toolsExternal{
		fakeExternal: newFakeExternal(),
		projects:     make(map[external.ProjectID]external.Project),
	}
}

func (e *toolsExternal) putProject(project external.Project) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.projects == nil {
		e.projects = make(map[external.ProjectID]external.Project)
	}
	e.projects[project.ID] = project
}

func (e *toolsExternal) setGetFn(fn func(*gorm.DB, external.ProjectID) (external.Project, error)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.getFn = fn
}

func (e *toolsExternal) Get(tx *gorm.DB, id external.ProjectID) (external.Project, error) {
	e.mu.Lock()
	e.getCalls = append(e.getCalls, toolsExternalGetCall{tx: tx, id: id})
	fn := e.getFn
	project, ok := e.projects[id]
	e.mu.Unlock()
	if fn != nil {
		return fn(tx, id)
	}
	if !ok {
		return external.Project{}, apperr.New(apperr.UnknownProject, "project %d is not registered", id)
	}
	return project, nil
}

func (e *toolsExternal) resetCalls() {
	e.mu.Lock()
	e.getCalls = nil
	e.mu.Unlock()
	e.fakeExternal.mu.Lock()
	e.outageCalls = nil
	e.fakeExternal.mu.Unlock()
}

func (e *toolsExternal) getCallsSnapshot() []toolsExternalGetCall {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]toolsExternalGetCall(nil), e.getCalls...)
}

type toolsSession struct {
	session.Service

	mu            sync.Mutex
	caller        session.Caller
	requireErr    error
	project       external.Project
	projectFn     func(context.Context, *gorm.DB, string) (external.Project, error)
	names         map[session.SessionID]string
	namesErr      error
	requireCalls  int
	projectCalls  int
	namesCalls    int
	requireTx     *gorm.DB
	projectTx     *gorm.DB
	namesTx       *gorm.DB
	requireCtx    context.Context
	projectInputs []string
	namesInputs   []session.SessionID
}

func (s *toolsSession) setCaller(caller session.Caller) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.caller = caller
}

func (s *toolsSession) setRequireErr(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requireErr = err
}

func (s *toolsSession) setProject(project external.Project) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.project = project
}

func (s *toolsSession) setProjectFn(fn func(context.Context, *gorm.DB, string) (external.Project, error)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.projectFn = fn
}

func (s *toolsSession) setNames(names map[session.SessionID]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.names = make(map[session.SessionID]string, len(names))
	for id, name := range names {
		s.names[id] = name
	}
}

func (s *toolsSession) setNamesErr(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.namesErr = err
}

func (s *toolsSession) resetCalls() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requireCalls = 0
	s.projectCalls = 0
	s.namesCalls = 0
	s.requireTx = nil
	s.projectTx = nil
	s.namesTx = nil
	s.requireCtx = nil
	s.projectInputs = nil
	s.namesInputs = nil
}

func (s *toolsSession) counts() (require, project, names int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requireCalls, s.projectCalls, s.namesCalls
}

func (s *toolsSession) handles() (require, project, names *gorm.DB) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requireTx, s.projectTx, s.namesTx
}

func (s *toolsSession) lastProjectInput() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.projectInputs) == 0 {
		return ""
	}
	return s.projectInputs[len(s.projectInputs)-1]
}

func (s *toolsSession) lastNamesInputs() []session.SessionID {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]session.SessionID(nil), s.namesInputs...)
}

func (s *toolsSession) Require(ctx context.Context, tx *gorm.DB) (session.Caller, error) {
	s.mu.Lock()
	s.requireCalls++
	s.requireTx = tx
	s.requireCtx = ctx
	caller := s.caller
	err := s.requireErr
	s.mu.Unlock()
	if err != nil {
		return session.Caller{}, err
	}
	return caller, nil
}

func (s *toolsSession) ProjectOf(ctx context.Context, tx *gorm.DB, explicit string) (external.Project, error) {
	s.mu.Lock()
	s.projectCalls++
	s.projectTx = tx
	s.projectInputs = append(s.projectInputs, explicit)
	fn := s.projectFn
	project := s.project
	s.mu.Unlock()
	if fn != nil {
		return fn(ctx, tx, explicit)
	}
	return project, nil
}

func (s *toolsSession) Names(tx *gorm.DB, ids []session.SessionID) (map[session.SessionID]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.namesCalls++
	s.namesTx = tx
	s.namesInputs = append([]session.SessionID(nil), ids...)
	if s.namesErr != nil {
		return nil, s.namesErr
	}
	out := make(map[session.SessionID]string, len(ids))
	for _, id := range ids {
		if name, ok := s.names[id]; ok {
			out[id] = name
		}
	}
	return out, nil
}

func (s *toolsSession) Displaced(context.Context) (<-chan struct{}, func()) {
	ch := make(chan struct{})
	close(ch)
	return ch, func() {}
}

type toolsFixture struct {
	t      *testing.T
	db     *gorm.DB
	clock  *testclock.Clock
	svc    *service
	ext    *toolsExternal
	led    *toolsLedger
	sess   *toolsSession
	cur    *fakeSessions
	tools  *reconcileTools
	engine *gin.Engine

	mu             sync.Mutex
	anomalyQueries int
}

func newToolsFixture(t *testing.T) *toolsFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	clk := testclock.New(time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC))
	opts := Options{Clock: clk, Interval: time.Minute, Grace: 20 * time.Minute}
	module := Module(opts)
	db := dbtest.Open(t, module, standInDecisionTableModule(t))
	ext := newToolsExternal()
	led := newToolsLedger()
	sess := &toolsSession{}
	cur := newFakeSessions()
	svc := newService(db, ext, led, cur, opts)
	tools := &reconcileTools{s: svc, session: sess}
	engine := gin.New()
	engine.GET(reconcileListSpec.ResolvePath(reconcileListOperation.Path),
		reconcileListOperation.Handle(apperr.Handler(tools.list)))
	engine.POST(reconcileDismissSpec.ResolvePath(reconcileDismissOperation.Path),
		reconcileDismissOperation.Handle(apperr.Handler(tools.dismiss)))
	f := &toolsFixture{
		t: t, db: db, clock: clk, svc: svc, ext: ext, led: led, sess: sess, cur: cur, tools: tools, engine: engine,
	}
	if err := db.Callback().Query().After("gorm:query").Register(
		"reconcile_tools_count_anomaly_queries", func(tx *gorm.DB) {
			if strings.Contains(tx.Statement.SQL.String(), "anomalies") {
				f.mu.Lock()
				f.anomalyQueries++
				f.mu.Unlock()
			}
		},
	); err != nil {
		t.Fatalf("register anomaly query counter: %v", err)
	}
	return f
}

func (f *toolsFixture) resetAnomalyQueries() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.anomalyQueries = 0
}

func (f *toolsFixture) anomalyQueryCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.anomalyQueries
}

func (f *toolsFixture) setCaller(id session.SessionID, name string) {
	f.sess.setCaller(session.Caller{
		Session: session.Session{ID: id, Name: name},
		Key:     name,
	})
}

func (f *toolsFixture) request(method, target string, body []byte) *httptest.ResponseRecorder {
	f.t.Helper()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req := httptest.NewRequest(method, target, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	f.engine.ServeHTTP(rec, req)
	return rec
}

func (f *toolsFixture) list(params url.Values) *httptest.ResponseRecorder {
	f.t.Helper()
	target := reconcileListSpec.ResolvePath(reconcileListOperation.Path)
	if len(params) > 0 {
		target += "?" + params.Encode()
	}
	return f.request(http.MethodGet, target, nil)
}

func (f *toolsFixture) dismiss(body any) *httptest.ResponseRecorder {
	f.t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		f.t.Fatalf("marshal dismiss body: %v", err)
	}
	return f.request(http.MethodPost, reconcileDismissSpec.ResolvePath(reconcileDismissOperation.Path), encoded)
}

func (f *toolsFixture) dismissRaw(body string) *httptest.ResponseRecorder {
	f.t.Helper()
	return f.request(http.MethodPost, reconcileDismissSpec.ResolvePath(reconcileDismissOperation.Path), []byte(body))
}

func toolsRow(t *testing.T, project external.ProjectID, kind Kind, key string, item ledger.ItemID, text string, since time.Time, raised *time.Time, tell ...rules.Role) anomalyRow {
	t.Helper()
	row := anomalyRow{
		ProjectID: project,
		Kind:      kind,
		Key:       key,
		ItemID:    itemIDPointer(item),
		Since:     since,
		Text:      text,
		Tell:      listTestTell(t, tell...),
		Basis:     listTestBasis(t, ""),
	}
	if raised != nil {
		row.RaisedAt = raised
	}
	return row
}

type toolsProblem struct {
	Type   string `json:"type"`
	Status int    `json:"status"`
	Detail string `json:"detail"`
}

func requireToolsProblem(t *testing.T, rec *httptest.ResponseRecorder, status int, code apperr.Code, wantDetail string) toolsProblem {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status = %d, want %d; body %s", rec.Code, status, rec.Body.String())
	}
	var problem toolsProblem
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
		t.Fatalf("decode problem document: %v; body %s", err, rec.Body.String())
	}
	if wantType := "urn:devflow:" + string(code); problem.Type != wantType {
		t.Errorf("problem type = %q, want %q", problem.Type, wantType)
	}
	if problem.Status != status {
		t.Errorf("problem status = %d, want %d", problem.Status, status)
	}
	if wantDetail != "" && problem.Detail != wantDetail {
		t.Errorf("problem detail = %q, want %q", problem.Detail, wantDetail)
	}
	return problem
}

func decodeToolsList(t *testing.T, rec *httptest.ResponseRecorder) reconcileListOutput {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("list status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	var out reconcileListOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode list output: %v; body %s", err, rec.Body.String())
	}
	return out
}

func decodeToolsListRaw(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("list status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode list output: %v; body %s", err, rec.Body.String())
	}
	return out
}

func decodeToolsDismiss(t *testing.T, rec *httptest.ResponseRecorder) reconcileDismissOutput {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("dismiss status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	var out reconcileDismissOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode dismiss output: %v; body %s", err, rec.Body.String())
	}
	return out
}

func toolsAssertKeys(t *testing.T, object map[string]any, want ...string) {
	t.Helper()
	got := make([]string, 0, len(object))
	for key := range object {
		got = append(got, key)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("keys = %v, want %v", got, want)
	}
}

// TestToolsListEmptyAndDefaultProject checks an empty list response, default
// project selection and explicit project selection.
func TestToolsListEmptyAndDefaultProject(t *testing.T) {
	t.Parallel()
	f := newToolsFixture(t)
	f.setCaller(9, "engineer-1")
	f.sess.setProject(external.Project{ID: 1, Name: "example/app"})
	f.ext.putProject(external.Project{ID: 1, Name: "example/app"})
	f.ext.putProject(external.Project{ID: 2, Name: "other/repo"})

	raised := f.clock.Now()
	row2 := listTestInsert(t, f.db, toolsRow(t, 2, KindTargetCommitUnrecorded, "commit/abc", 0, "other project anomaly", raised, &raised))
	f.resetAnomalyQueries()

	rec := f.list(nil)
	if got := strings.TrimSpace(rec.Body.String()); rec.Code != http.StatusOK || got != `{"anomalies":[]}` {
		t.Fatalf("empty list = %d %s, want 200 {\"anomalies\":[]}", rec.Code, got)
	}
	requireCalls, projectCalls, namesCalls := f.sess.counts()
	if requireCalls != 1 || projectCalls != 1 || namesCalls != 0 {
		t.Errorf("Require/ProjectOf/Names calls = %d/%d/%d, want 1/1/0", requireCalls, projectCalls, namesCalls)
	}
	if explicit := f.sess.lastProjectInput(); explicit != "" {
		t.Errorf("ProjectOf explicit = %q, want empty", explicit)
	}
	requireHandle, projectHandle, _ := f.sess.handles()
	if requireHandle == nil || projectHandle != requireHandle {
		t.Errorf("Require and ProjectOf handles = %p/%p, want same read transaction", requireHandle, projectHandle)
	}

	f.sess.setProjectFn(func(_ context.Context, _ *gorm.DB, explicit string) (external.Project, error) {
		if explicit == "other/repo" {
			return external.Project{ID: 2, Name: "other/repo"}, nil
		}
		return external.Project{}, apperr.New(apperr.UnknownProject, "project %s is not registered", explicit)
	})
	rec = f.list(url.Values{"project": {"other/repo"}})
	out := decodeToolsList(t, rec)
	if len(out.Anomalies) != 1 || out.Anomalies[0].ID != int64(row2.ID) {
		t.Fatalf("explicit project anomalies = %+v, want row %d", out.Anomalies, row2.ID)
	}
	if out.Anomalies[0].Item != nil || len(out.Anomalies[0].Recipients) != 0 {
		t.Errorf("project-wide anomaly item/recipients = %+v/%v, want nil/[]", out.Anomalies[0].Item, out.Anomalies[0].Recipients)
	}
	if explicit := f.sess.lastProjectInput(); explicit != "other/repo" {
		t.Errorf("ProjectOf explicit = %q, want other/repo", explicit)
	}
}

// TestToolsListAnomaliesAndItems checks sorting, item rendering, recipients
// and the transaction shared by all list reads.
func TestToolsListAnomaliesAndItems(t *testing.T) {
	t.Parallel()
	f := newToolsFixture(t)
	f.setCaller(9, "engineer-1")
	base := time.Date(2026, 1, 2, 15, 0, 0, 0, time.UTC)
	raised := base.Add(30 * time.Minute)
	f.sess.setProject(external.Project{ID: 1, Name: "example/app"})
	f.sess.setNames(map[session.SessionID]string{
		3: "engineer-1",
		7: "architect-a",
	})
	f.led.putItem(ledger.Item{
		ID: 12, Project: 1, Kind: ledger.KindUnit, Title: "Validate new config item",
		Issue: 41, Status: ledger.EventStarted, Owner: 7, Assignee: 3,
	})
	f.led.putItem(ledger.Item{
		ID: 13, Project: 1, Kind: ledger.KindWorkItem, Title: "Work item without issue",
		Status: ledger.EventCreated,
	})
	f.led.putOwners(1, 7)
	f.led.putOwners(2, 8)
	f.ext.putProject(external.Project{ID: 1, Name: "example/app"})
	f.ext.putProject(external.Project{ID: 2, Name: "other/repo"})

	rowA := listTestInsert(t, f.db, toolsRow(t, 1, KindIssueLeftOpen, "item/12", 12, "Unit 12 issue is open", base.Add(2*time.Minute), &raised, rules.RoleOwner, rules.RoleAssignee))
	rowB := listTestInsert(t, f.db, toolsRow(t, 1, KindIssueUnrecorded, "issue/#51", 0, "issue is not recorded: example/app#51", base.Add(time.Minute), &raised, rules.RoleOwner))
	rowC := listTestInsert(t, f.db, toolsRow(t, 1, KindBranchMissing, "branch/12", 13, "branch missing", base, &raised))
	listTestInsert(t, f.db, toolsRow(t, 2, KindTargetCommitUnrecorded, "commit/abc", 0, "other project anomaly", base, &raised, rules.RoleOwner))

	f.sess.resetCalls()
	f.led.resetCalls()
	f.ext.resetCalls()
	rec := f.list(nil)
	out := decodeToolsList(t, rec)
	if len(out.Anomalies) != 3 {
		t.Fatalf("anomalies = %+v, want 3", out.Anomalies)
	}
	if out.Anomalies[0].ID != int64(rowC.ID) || out.Anomalies[1].ID != int64(rowB.ID) || out.Anomalies[2].ID != int64(rowA.ID) {
		t.Fatalf("anomaly IDs = %d/%d/%d, want %d/%d/%d", out.Anomalies[0].ID, out.Anomalies[1].ID, out.Anomalies[2].ID, rowC.ID, rowB.ID, rowA.ID)
	}

	first := out.Anomalies[0]
	if first.Kind != string(KindBranchMissing) || first.Text != "branch missing" || !first.Since.Equal(base) {
		t.Errorf("first anomaly = %+v, want branch-missing at 15:00", first)
	}
	if first.Item == nil || first.Item.ID != 13 || first.Item.Kind != string(ledger.KindWorkItem) || first.Item.Title != "Work item without issue" || first.Item.Issue != nil || first.Item.Status != ledger.EventCreated.Label() {
		t.Errorf("first item = %+v, want item 13 without issue", first.Item)
	}
	if first.Recipients == nil || len(first.Recipients) != 0 {
		t.Errorf("first recipients = %#v, want empty non-nil", first.Recipients)
	}

	second := out.Anomalies[1]
	if second.Kind != string(KindIssueUnrecorded) || second.Item != nil || !slices.Equal(second.Recipients, []string{"architect-a"}) {
		t.Errorf("second anomaly = %+v, want project-wide unrecorded issue to architect-a", second)
	}

	third := out.Anomalies[2]
	if third.Kind != string(KindIssueLeftOpen) || third.Item == nil {
		t.Fatalf("third anomaly = %+v, want issue-left-open with item", third)
	}
	if third.Item.ID != 12 || third.Item.Kind != string(ledger.KindUnit) || third.Item.Title != "Validate new config item" || third.Item.Issue == nil || *third.Item.Issue != "example/app#41" || third.Item.Status != ledger.EventStarted.Label() {
		t.Errorf("third item = %+v, want item 12 with issue example/app#41 and status In progress", third.Item)
	}
	if !slices.Equal(third.Recipients, []string{"engineer-1", "architect-a"}) {
		t.Errorf("third recipients = %v, want [engineer-1 architect-a]", third.Recipients)
	}

	raw := decodeToolsListRaw(t, rec)
	toolsAssertKeys(t, raw, "anomalies")
	rawAnomalies, ok := raw["anomalies"].([]any)
	if !ok || len(rawAnomalies) != 3 {
		t.Fatalf("raw anomalies = %#v, want 3 entries", raw["anomalies"])
	}
	rawFirst := rawAnomalies[0].(map[string]any)
	toolsAssertKeys(t, rawFirst, "id", "since", "kind", "item", "text", "recipients")
	if rawFirst["item"] == nil {
		t.Error("raw first item is absent, want null value present")
	}
	if rawFirst["since"] != clock.Local(base).Format(time.RFC3339) {
		t.Errorf("raw first since = %v, want %s", rawFirst["since"], clock.Local(base).Format(time.RFC3339))
	}
	firstItem := rawFirst["item"].(map[string]any)
	toolsAssertKeys(t, firstItem, "id", "kind", "title", "issue", "status")
	if issue, present := firstItem["issue"]; !present || issue != nil {
		t.Errorf("raw first item issue = %v (present %v), want present null", issue, present)
	}
	if recipients, ok := rawFirst["recipients"].([]any); !ok || len(recipients) != 0 {
		t.Errorf("raw first recipients = %#v, want []", rawFirst["recipients"])
	}
	rawSecond := rawAnomalies[1].(map[string]any)
	if item, present := rawSecond["item"]; !present || item != nil {
		t.Errorf("raw second item = %v (present %v), want present null", item, present)
	}
	rawThird := rawAnomalies[2].(map[string]any)
	thirdItem := rawThird["item"].(map[string]any)
	if issue, ok := thirdItem["issue"].(string); !ok || issue != "example/app#41" {
		t.Errorf("raw third issue = %#v, want example/app#41", thirdItem["issue"])
	}

	requireCalls, projectCalls, namesCalls := f.sess.counts()
	if requireCalls != 1 || projectCalls != 1 || namesCalls != 1 {
		t.Errorf("Require/ProjectOf/Names calls = %d/%d/%d, want 1/1/1", requireCalls, projectCalls, namesCalls)
	}
	if got := f.sess.lastNamesInputs(); !slices.Equal(got, []session.SessionID{3, 7}) {
		t.Errorf("Names inputs = %v, want [3 7]", got)
	}
	requireHandle, projectHandle, namesHandle := f.sess.handles()
	if requireHandle == nil || projectHandle != requireHandle || namesHandle != requireHandle {
		t.Errorf("Require/ProjectOf/Names handles = %p/%p/%p, want same read transaction",
			requireHandle, projectHandle, namesHandle)
	}
	if got := f.led.getItemTx(); got != requireHandle {
		t.Errorf("ledger Get handle = %p, want Require handle %p", got, requireHandle)
	}
	extCalls := f.ext.getCallsSnapshot()
	if len(extCalls) != 1 || extCalls[0].id != 1 || extCalls[0].tx != requireHandle {
		t.Errorf("external Get calls = %+v, want project 1 in the same read transaction", extCalls)
	}
}

// TestToolsListItemQueryForms checks the three item forms, exact-item
// filtering without children, and the read transaction.
func TestToolsListItemQueryForms(t *testing.T) {
	t.Parallel()
	f := newToolsFixture(t)
	f.setCaller(9, "engineer-1")
	f.sess.setProject(external.Project{ID: 1, Name: "example/app"})
	f.sess.setProjectFn(func(context.Context, *gorm.DB, string) (external.Project, error) {
		return external.Project{}, apperr.New(apperr.InvalidArgument, "session has no default project")
	})
	f.led.putItem(ledger.Item{ID: 12, Project: 1, Kind: ledger.KindUnit, Title: "Unit 12", Issue: 41, Status: ledger.EventStarted})
	f.led.putItem(ledger.Item{ID: 13, Project: 1, Kind: ledger.KindWorkItem, Title: "Work item of Unit 12", Status: ledger.EventCreated})
	f.ext.putProject(external.Project{ID: 1, Name: "example/app"})
	base := time.Date(2026, 1, 2, 15, 0, 0, 0, time.UTC)
	raised := base.Add(30 * time.Minute)
	row12 := listTestInsert(t, f.db, toolsRow(t, 1, KindIssueLeftOpen, "item/12", 12, "Unit 12 anomaly", base, &raised))
	listTestInsert(t, f.db, toolsRow(t, 1, KindOverdue, "item/13", 13, "child item anomaly", base.Add(time.Minute), &raised))
	f.led.setResolveFn(func(_ context.Context, _ *gorm.DB, ref, project string) (ledger.Item, error) {
		switch ref {
		case "12", "#41", "example/app#41":
			if ref == "12" && project != "" && project != "example/other" {
				return ledger.Item{}, apperr.New(apperr.InvalidArgument, "item 12 does not belong to project %s", project)
			}
			return ledger.Item{ID: 12, Project: 1}, nil
		default:
			return ledger.Item{}, apperr.New(apperr.NotFound, "item reference %s does not exist", ref)
		}
	})

	cases := []struct {
		name    string
		item    string
		project string
	}{
		{"numeric item id", "12", ""},
		{"issue with explicit project", "#41", "example/app"},
		{"issue with default project", "#41", ""},
		{"issue with full project name", "example/app#41", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f.resetAnomalyQueries()
			f.sess.resetCalls()
			f.led.resetCalls()
			f.ext.resetCalls()
			params := url.Values{"item": {tc.item}}
			if tc.project != "" {
				params.Set("project", tc.project)
			}
			rec := f.list(params)
			out := decodeToolsList(t, rec)
			if len(out.Anomalies) != 1 || out.Anomalies[0].ID != int64(row12.ID) {
				t.Fatalf("item %q anomalies = %+v, want only row %d", tc.item, out.Anomalies, row12.ID)
			}
			if out.Anomalies[0].Item == nil || out.Anomalies[0].Item.ID != 12 {
				t.Errorf("item %q output item = %+v, want item 12", tc.item, out.Anomalies[0].Item)
			}
			calls := f.led.resolveCallsSnapshot()
			if len(calls) != 1 {
				t.Fatalf("ResolveItem calls = %d, want 1", len(calls))
			}
			if calls[0].ref != tc.item || calls[0].project != tc.project {
				t.Errorf("ResolveItem args = (%q, %q), want (%q, %q)", calls[0].ref, calls[0].project, tc.item, tc.project)
			}
			if calls[0].ctx == nil {
				t.Error("ResolveItem context is nil")
			}
			requireCalls, projectCalls, namesCalls := f.sess.counts()
			if requireCalls != 1 || projectCalls != 0 || namesCalls != 0 {
				t.Errorf("Require/ProjectOf/Names calls = %d/%d/%d, want 1/0/0", requireCalls, projectCalls, namesCalls)
			}
			requireHandle, _, _ := f.sess.handles()
			if calls[0].tx != requireHandle {
				t.Errorf("ResolveItem handle = %p, want Require handle %p", calls[0].tx, requireHandle)
			}
			if got := f.led.getItemTx(); got != requireHandle {
				t.Errorf("ledger Get handle = %p, want Require handle %p", got, requireHandle)
			}
			if extCalls := f.ext.getCallsSnapshot(); len(extCalls) != 1 || extCalls[0].tx != requireHandle {
				t.Errorf("external Get calls = %+v, want project 1 in the same read transaction", extCalls)
			}
		})
	}
}

// TestToolsListConflictingProjectError checks that the conflict error from
// ResolveItem is returned unchanged and that nothing further is read.
func TestToolsListConflictingProjectError(t *testing.T) {
	t.Parallel()
	f := newToolsFixture(t)
	f.setCaller(9, "engineer-1")
	f.sess.setProject(external.Project{ID: 1, Name: "example/app"})
	base := time.Date(2026, 1, 2, 15, 0, 0, 0, time.UTC)
	raised := base.Add(time.Minute)
	listTestInsert(t, f.db, toolsRow(t, 1, KindIssueLeftOpen, "item/12", 12, "anomaly", base, &raised))
	detail := "item 12 does not belong to project example/other"
	f.led.setResolveFn(func(context.Context, *gorm.DB, string, string) (ledger.Item, error) {
		return ledger.Item{}, apperr.New(apperr.InvalidArgument, "%s", detail)
	})
	f.sess.resetCalls()
	f.led.resetCalls()
	f.ext.resetCalls()
	f.resetAnomalyQueries()
	rec := f.list(url.Values{"item": {"12"}, "project": {"example/other"}})
	requireToolsProblem(t, rec, http.StatusBadRequest, apperr.InvalidArgument, detail)
	calls := f.led.resolveCallsSnapshot()
	if len(calls) != 1 || calls[0].ref != "12" || calls[0].project != "example/other" {
		t.Fatalf("ResolveItem calls = %+v, want ref 12 and project example/other", calls)
	}
	requireCalls, projectCalls, namesCalls := f.sess.counts()
	if requireCalls != 1 || projectCalls != 0 || namesCalls != 0 {
		t.Errorf("Require/ProjectOf/Names calls = %d/%d/%d, want 1/0/0", requireCalls, projectCalls, namesCalls)
	}
	if f.led.getItemCallCount() != 0 || len(f.ext.getCallsSnapshot()) != 0 || f.anomalyQueryCount() != 0 {
		t.Errorf("after conflict item Gets/external Gets/anomaly queries = %d/%d/%d, want 0/0/0",
			f.led.getItemCallCount(), len(f.ext.getCallsSnapshot()), f.anomalyQueryCount())
	}
}

// TestToolsListErrors checks session, item resolution and project lookup
// errors and that rejected requests do not read the list.
func TestToolsListErrors(t *testing.T) {
	t.Parallel()
	f := newToolsFixture(t)
	f.setCaller(9, "engineer-1")
	f.sess.setProject(external.Project{ID: 1, Name: "example/app"})
	base := time.Date(2026, 1, 2, 15, 0, 0, 0, time.UTC)
	raised := base.Add(time.Minute)
	listTestInsert(t, f.db, toolsRow(t, 1, KindIssueLeftOpen, "item/12", 12, "anomaly", base, &raised))

	t.Run("no session key", func(t *testing.T) {
		f.sess.resetCalls()
		f.sess.setRequireErr(apperr.New(apperr.NoSessionKey, "session has no identifier"))
		f.led.resetCalls()
		f.ext.resetCalls()
		f.resetAnomalyQueries()
		rec := f.list(nil)
		requireToolsProblem(t, rec, http.StatusUnauthorized, apperr.NoSessionKey, "session has no identifier")
		f.toolsAssertNoListReads(t)
	})
	t.Run("not registered", func(t *testing.T) {
		f.sess.resetCalls()
		f.sess.setRequireErr(apperr.New(apperr.NotRegistered, "register first"))
		f.led.resetCalls()
		f.ext.resetCalls()
		f.resetAnomalyQueries()
		rec := f.list(nil)
		requireToolsProblem(t, rec, http.StatusUnauthorized, apperr.NotRegistered, "register first")
		f.toolsAssertNoListReads(t)
	})
	t.Run("taken over", func(t *testing.T) {
		f.sess.resetCalls()
		f.sess.setRequireErr(apperr.New(apperr.TakenOver, "the name was registered by another session"))
		f.led.resetCalls()
		f.ext.resetCalls()
		f.resetAnomalyQueries()
		rec := f.list(nil)
		requireToolsProblem(t, rec, http.StatusGone, apperr.TakenOver, "the name was registered by another session")
		f.toolsAssertNoListReads(t)
	})

	f.sess.setRequireErr(nil)
	resolveCases := []struct {
		name    string
		code    apperr.Code
		status  int
		detail  string
		ref     string
		project string
	}{
		{"item not found", apperr.NotFound, http.StatusNotFound, "item 99 does not exist", "99", ""},
		{"issue not recorded", apperr.NotRecorded, http.StatusNotFound, "issue example/app#99 is not recorded", "#99", ""},
		{"unknown project in item", apperr.UnknownProject, http.StatusNotFound, "project example/missing is not registered", "example/missing#41", ""},
		{"invalid item reference", apperr.InvalidArgument, http.StatusBadRequest, "item reference \"bad\" is malformed", "bad", ""},
		{"item project mismatch", apperr.InvalidArgument, http.StatusBadRequest, "item 12 does not belong to project example/other", "12", "example/other"},
	}
	for _, tc := range resolveCases {
		t.Run(tc.name, func(t *testing.T) {
			f.sess.resetCalls()
			f.led.resetCalls()
			f.ext.resetCalls()
			f.resetAnomalyQueries()
			f.led.setResolveFn(func(context.Context, *gorm.DB, string, string) (ledger.Item, error) {
				return ledger.Item{}, apperr.New(tc.code, "%s", tc.detail)
			})
			params := url.Values{"item": {tc.ref}}
			if tc.project != "" {
				params.Set("project", tc.project)
			}
			rec := f.list(params)
			requireToolsProblem(t, rec, tc.status, tc.code, tc.detail)
			calls := f.led.resolveCallsSnapshot()
			if len(calls) != 1 || calls[0].ref != tc.ref || calls[0].project != tc.project {
				t.Errorf("ResolveItem calls = %+v, want ref %q project %q", calls, tc.ref, tc.project)
			}
			requireCalls, projectCalls, namesCalls := f.sess.counts()
			if requireCalls != 1 || projectCalls != 0 || namesCalls != 0 {
				t.Errorf("Require/ProjectOf/Names calls = %d/%d/%d, want 1/0/0", requireCalls, projectCalls, namesCalls)
			}
			if f.led.getItemCallCount() != 0 || len(f.ext.getCallsSnapshot()) != 0 || f.anomalyQueryCount() != 0 {
				t.Errorf("after ResolveItem error item Gets/external Gets/anomaly queries = %d/%d/%d, want 0/0/0",
					f.led.getItemCallCount(), len(f.ext.getCallsSnapshot()), f.anomalyQueryCount())
			}
		})
	}

	projectCases := []struct {
		name     string
		code     apperr.Code
		status   int
		detail   string
		explicit string
	}{
		{"unknown project", apperr.UnknownProject, http.StatusNotFound, "project example/missing is not registered", "example/missing"},
		{"no default project", apperr.InvalidArgument, http.StatusBadRequest, "session was registered without a project; this call must specify project", ""},
	}
	for _, tc := range projectCases {
		t.Run(tc.name, func(t *testing.T) {
			f.sess.resetCalls()
			f.led.resetCalls()
			f.ext.resetCalls()
			f.resetAnomalyQueries()
			f.sess.setProjectFn(func(context.Context, *gorm.DB, string) (external.Project, error) {
				return external.Project{}, apperr.New(tc.code, "%s", tc.detail)
			})
			var params url.Values
			if tc.explicit != "" {
				params = url.Values{"project": {tc.explicit}}
			}
			rec := f.list(params)
			requireToolsProblem(t, rec, tc.status, tc.code, tc.detail)
			requireCalls, projectCalls, namesCalls := f.sess.counts()
			if requireCalls != 1 || projectCalls != 1 || namesCalls != 0 {
				t.Errorf("Require/ProjectOf/Names calls = %d/%d/%d, want 1/1/0", requireCalls, projectCalls, namesCalls)
			}
			if f.sess.lastProjectInput() != tc.explicit {
				t.Errorf("ProjectOf explicit = %q, want %q", f.sess.lastProjectInput(), tc.explicit)
			}
			if len(f.led.resolveCallsSnapshot()) != 0 || f.led.getItemCallCount() != 0 || f.anomalyQueryCount() != 0 {
				t.Errorf("after ProjectOf error resolve/item/anomaly queries = %d/%d/%d, want 0/0/0",
					len(f.led.resolveCallsSnapshot()), f.led.getItemCallCount(), f.anomalyQueryCount())
			}
		})
	}
	f.sess.setProjectFn(nil)

	t.Run("item lookup error", func(t *testing.T) {
		f.sess.resetCalls()
		f.led.resetCalls()
		f.ext.resetCalls()
		f.resetAnomalyQueries()
		f.led.setResolveFn(func(context.Context, *gorm.DB, string, string) (ledger.Item, error) {
			return ledger.Item{ID: 12, Project: 1}, nil
		})
		f.led.fakeLedger.mu.Lock()
		previous := f.led.getFn
		f.led.getFn = func(*gorm.DB, ledger.ItemID) (ledger.Item, error) {
			return ledger.Item{}, apperr.New(apperr.NotFound, "item 12 does not exist")
		}
		f.led.fakeLedger.mu.Unlock()
		t.Cleanup(func() {
			f.led.fakeLedger.mu.Lock()
			f.led.getFn = previous
			f.led.fakeLedger.mu.Unlock()
		})
		rec := f.list(url.Values{"item": {"12"}})
		requireToolsProblem(t, rec, http.StatusNotFound, apperr.NotFound, "item 12 does not exist")
	})

	t.Run("project lookup error", func(t *testing.T) {
		f.sess.resetCalls()
		f.led.resetCalls()
		f.ext.resetCalls()
		f.resetAnomalyQueries()
		f.led.setResolveFn(func(context.Context, *gorm.DB, string, string) (ledger.Item, error) {
			return ledger.Item{ID: 12, Project: 1}, nil
		})
		f.led.fakeLedger.mu.Lock()
		f.led.items[12] = ledger.Item{ID: 12, Project: 1, Kind: ledger.KindUnit, Title: "Unit 12", Issue: 41}
		f.led.fakeLedger.mu.Unlock()
		f.ext.setGetFn(func(*gorm.DB, external.ProjectID) (external.Project, error) {
			return external.Project{}, apperr.New(apperr.UnknownProject, "project 1 is not registered")
		})
		t.Cleanup(func() { f.ext.setGetFn(nil) })
		rec := f.list(url.Values{"item": {"12"}})
		requireToolsProblem(t, rec, http.StatusNotFound, apperr.UnknownProject, "project 1 is not registered")
	})

	t.Run("names lookup error", func(t *testing.T) {
		f.sess.resetCalls()
		f.led.resetCalls()
		f.ext.resetCalls()
		f.resetAnomalyQueries()
		f.led.putOwners(1, 7)
		listTestInsert(t, f.db, toolsRow(t, 1, KindIssueUnrecorded, "issue/#99", 0, "project anomaly", base.Add(time.Minute), &raised, rules.RoleOwner))
		f.sess.setNamesErr(apperr.New(apperr.Internal, "failed to read session names"))
		t.Cleanup(func() { f.sess.setNamesErr(nil) })
		rec := f.list(nil)
		requireToolsProblem(t, rec, http.StatusInternalServerError, apperr.Internal, "failed to read session names")
	})
}

func (f *toolsFixture) toolsAssertNoListReads(t *testing.T) {
	t.Helper()
	requireCalls, projectCalls, namesCalls := f.sess.counts()
	if requireCalls != 1 || projectCalls != 0 || namesCalls != 0 {
		t.Errorf("Require/ProjectOf/Names calls = %d/%d/%d, want 1/0/0", requireCalls, projectCalls, namesCalls)
	}
	if len(f.led.resolveCallsSnapshot()) != 0 || f.led.getItemCallCount() != 0 ||
		len(f.ext.getCallsSnapshot()) != 0 || f.anomalyQueryCount() != 0 {
		t.Errorf("list read after Require error: resolve=%d get=%d ext=%d queries=%d, want all 0",
			len(f.led.resolveCallsSnapshot()), f.led.getItemCallCount(),
			len(f.ext.getCallsSnapshot()), f.anomalyQueryCount())
	}
}

// TestToolsDismiss checks a successful dismiss, decision recording, the clock
// time, batch classification and that dismissed anomalies leave the list.
func TestToolsDismiss(t *testing.T) {
	t.Parallel()
	f := newToolsFixture(t)
	f.setCaller(7, "architect-a")
	base := time.Date(2026, 1, 2, 15, 0, 0, 0, time.UTC)
	raised := base.Add(2 * time.Minute)
	f.sess.setProject(external.Project{ID: 1, Name: "example/app"})
	f.sess.setNames(map[session.SessionID]string{7: "architect-a"})
	f.led.putItem(ledger.Item{ID: 12, Project: 1, Kind: ledger.KindUnit, Title: "Unit 12", Issue: 41, Status: ledger.EventStarted, Owner: 7, Assignee: 3})
	f.led.putOwners(1, 7)
	f.ext.putProject(external.Project{ID: 1, Name: "example/app"})

	live1 := listTestInsert(t, f.db, toolsRow(t, 1, KindIssueLeftOpen, "item/12/a", 12, "problem one", base, &raised, rules.RoleOwner))
	live2 := listTestInsert(t, f.db, toolsRow(t, 1, KindIssueLeftOpen, "item/12/b", 12, "problem two", base.Add(time.Minute), &raised, rules.RoleOwner))
	cleared := toolsRow(t, 1, KindIssueLeftOpen, "item/12/c", 12, "problem three", base.Add(2*time.Minute), &raised, rules.RoleOwner)
	clearedClearedAt := base.Add(3 * time.Minute)
	cleared.ClearedAt = &clearedClearedAt
	cleared = listTestInsert(t, f.db, cleared)
	dismissedAt := base.Add(4 * time.Minute)
	already := toolsRow(t, 1, KindIssueLeftOpen, "item/12/d", 12, "problem four", base.Add(3*time.Minute), &raised, rules.RoleOwner)
	already.DismissedAt = &dismissedAt
	already = listTestInsert(t, f.db, already)
	remaining := listTestInsert(t, f.db, toolsRow(t, 1, KindIssueLeftOpen, "item/12/e", 12, "not dismissed", base.Add(4*time.Minute), &raised, rules.RoleOwner))

	f.clock.Advance(5 * time.Minute)
	now := f.clock.Now()
	f.sess.resetCalls()
	f.led.resetCalls()
	f.resetAnomalyQueries()

	reason := "known issue, do not handle for now"
	rec := f.dismiss(map[string]any{
		"ids":    []int64{int64(live1.ID), int64(live2.ID), int64(cleared.ID), int64(already.ID)},
		"reason": reason,
	})
	out := decodeToolsDismiss(t, rec)
	if !slices.Equal(out.Dismissed, []int64{int64(live1.ID), int64(live2.ID), int64(already.ID)}) {
		t.Errorf("dismissed = %v, want [%d %d %d]", out.Dismissed, live1.ID, live2.ID, already.ID)
	}
	if !slices.Equal(out.Gone, []int64{int64(cleared.ID)}) {
		t.Errorf("gone = %v, want [%d]", out.Gone, cleared.ID)
	}
	var raw map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode dismiss raw: %v", err)
	}
	toolsAssertKeys(t, raw, "dismissed", "gone")
	for _, field := range []string{"dismissed", "gone"} {
		values, ok := raw[field].([]any)
		if !ok {
			t.Fatalf("raw %s = %#v, want array", field, raw[field])
		}
		for _, value := range values {
			if _, ok := value.(float64); !ok {
				t.Errorf("raw %s element %#v is not a JSON number", field, value)
			}
		}
	}

	rows := loadDismissTestRows(t, f.db, live1.ID, live2.ID, cleared.ID, already.ID)
	for _, id := range []AnomalyID{live1.ID, live2.ID} {
		row := rows[id]
		if row.DismissedAt == nil || !row.DismissedAt.Equal(now) {
			t.Errorf("row %d dismissed_at = %v, want %v", id, row.DismissedAt, now)
		}
	}
	if rows[cleared.ID].DismissedAt != nil || rows[cleared.ID].ClearedAt == nil || !rows[cleared.ID].ClearedAt.Equal(clearedClearedAt) {
		t.Errorf("cleared row = %+v, want cleared_at unchanged and no dismissed_at", rows[cleared.ID])
	}
	if rows[already.ID].DismissedAt == nil || !rows[already.ID].DismissedAt.Equal(dismissedAt) {
		t.Errorf("already dismissed row dismissed_at = %v, want unchanged %v", rows[already.ID].DismissedAt, dismissedAt)
	}

	decisionCalls := f.led.decisionCallsSnapshot()
	if len(decisionCalls) != 1 {
		t.Fatalf("AddDecision calls = %d, want 1", len(decisionCalls))
	}
	decision := decisionCalls[0].decision
	wantQuestion := fmt.Sprintf("anomaly %d: problem one\nanomaly %d: problem two", live1.ID, live2.ID)
	if decision.Project != 1 || decision.Item != 12 || decision.Question != wantQuestion ||
		!slices.Equal(decision.Options, []string{"Handle", "Do not handle"}) || decision.Choice != "Do not handle" ||
		decision.Reason != reason || decision.Undo != "No undo is needed after correcting it" || decision.By != 7 || !decision.At.Equal(now) {
		t.Errorf("decision = %+v, want project 1 item 12 question %q reason %q by 7 at %v", decision, wantQuestion, reason, now)
	}
	requireHandle, _, _ := f.sess.handles()
	if requireHandle == nil || decisionCalls[0].tx != requireHandle {
		t.Errorf("AddDecision handle = %p, Require handle = %p, want the same write transaction", decisionCalls[0].tx, requireHandle)
	}
	decisions := dismissTestDecisions(t, f.db)
	if len(decisions) != 1 {
		t.Fatalf("stored decisions = %d, want 1", len(decisions))
	}
	assertDismissTestDecision(t, decisions[0], 1, 12, wantQuestion, reason, 7, now)

	f.sess.resetCalls()
	f.led.resetCalls()
	f.resetAnomalyQueries()
	rec = f.dismiss(map[string]any{"ids": []int64{int64(already.ID)}, "reason": "state it again"})
	out = decodeToolsDismiss(t, rec)
	if !slices.Equal(out.Dismissed, []int64{int64(already.ID)}) || out.Gone == nil || len(out.Gone) != 0 {
		t.Errorf("repeat dismiss = %+v, want dismissed [%d] and empty gone", out, already.ID)
	}
	var rawRepeat map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &rawRepeat); err != nil {
		t.Fatalf("decode repeat dismiss: %v", err)
	}
	if gone, ok := rawRepeat["gone"].([]any); !ok || len(gone) != 0 {
		t.Errorf("repeat dismiss raw gone = %#v, want []", rawRepeat["gone"])
	}
	if got := len(f.led.decisionCallsSnapshot()); got != 0 {
		t.Errorf("AddDecision calls after repeat dismiss = %d, want 0", got)
	}

	f.led.resetCalls()
	rec = f.dismiss(map[string]any{"ids": []int64{int64(cleared.ID)}, "reason": "known issue"})
	out = decodeToolsDismiss(t, rec)
	if out.Dismissed == nil || len(out.Dismissed) != 0 || !slices.Equal(out.Gone, []int64{int64(cleared.ID)}) {
		t.Errorf("gone-only dismiss = %+v, want empty dismissed and gone [%d]", out, cleared.ID)
	}
	var rawGoneOnly map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &rawGoneOnly); err != nil {
		t.Fatalf("decode gone-only dismiss: %v", err)
	}
	if dismissed, ok := rawGoneOnly["dismissed"].([]any); !ok || len(dismissed) != 0 {
		t.Errorf("gone-only dismiss raw dismissed = %#v, want []", rawGoneOnly["dismissed"])
	}
	if got := len(f.led.decisionCallsSnapshot()); got != 0 {
		t.Errorf("AddDecision calls after gone-only dismiss = %d, want 0", got)
	}

	rec = f.list(nil)
	listOut := decodeToolsList(t, rec)
	if len(listOut.Anomalies) != 1 || listOut.Anomalies[0].ID != int64(remaining.ID) {
		t.Fatalf("list after dismiss = %+v, want only anomaly %d", listOut.Anomalies, remaining.ID)
	}
	if listOut.Anomalies[0].Item == nil || listOut.Anomalies[0].Item.Issue == nil || *listOut.Anomalies[0].Item.Issue != "example/app#41" {
		t.Errorf("list after dismiss item = %+v, want item 12 with issue", listOut.Anomalies[0].Item)
	}
}

// TestToolsDismissErrors checks session errors, invalid arguments, missing
// ids and non-dismissible anomalies, and that rejected batches change nothing.
func TestToolsDismissErrors(t *testing.T) {
	t.Parallel()
	f := newToolsFixture(t)
	f.setCaller(7, "architect-a")
	base := time.Date(2026, 1, 2, 15, 0, 0, 0, time.UTC)
	raised := base.Add(time.Minute)
	normal := listTestInsert(t, f.db, toolsRow(t, 1, KindIssueLeftOpen, "item/12/a", 12, "dismissible", base, &raised, rules.RoleOwner))
	unreadable := listTestInsert(t, f.db, toolsRow(t, 1, KindExternalUnreadable, "github/outage", 0, "cannot read GitHub", base, &raised, rules.RoleOwner))
	invalidRules := listTestInsert(t, f.db, toolsRow(t, 1, KindRulesInvalid, "rules", 0, "invalid rules", base, &raised, rules.RoleOwner))
	shelved := listTestInsert(t, f.db, toolsRow(t, 1, KindNotificationShelved, "project", 0, "notification changes shelved", base, &raised, rules.RoleOwner))
	normal2 := listTestInsert(t, f.db, toolsRow(t, 1, KindIssueLeftOpen, "item/12/b", 12, "also dismissible", base, &raised, rules.RoleOwner))

	t.Run("require errors", func(t *testing.T) {
		cases := []struct {
			code   apperr.Code
			status int
			detail string
		}{
			{apperr.NoSessionKey, http.StatusUnauthorized, "session has no identifier"},
			{apperr.NotRegistered, http.StatusUnauthorized, "register first"},
			{apperr.TakenOver, http.StatusGone, "the name was registered by another session"},
		}
		for _, tc := range cases {
			f.sess.resetCalls()
			f.led.resetCalls()
			f.resetAnomalyQueries()
			f.sess.setRequireErr(apperr.New(tc.code, "%s", tc.detail))
			rec := f.dismiss(map[string]any{"ids": []int64{int64(normal.ID)}, "reason": "known issue"})
			requireToolsProblem(t, rec, tc.status, tc.code, tc.detail)
			requireCalls, projectCalls, namesCalls := f.sess.counts()
			if requireCalls != 1 || projectCalls != 0 || namesCalls != 0 {
				t.Errorf("%s Require/ProjectOf/Names calls = %d/%d/%d, want 1/0/0", tc.code, requireCalls, projectCalls, namesCalls)
			}
			if f.anomalyQueryCount() != 0 || len(f.led.decisionCallsSnapshot()) != 0 {
				t.Errorf("%s anomaly queries/decisions = %d/%d, want 0/0", tc.code, f.anomalyQueryCount(), len(f.led.decisionCallsSnapshot()))
			}
		}
	})
	f.sess.setRequireErr(nil)

	t.Run("invalid arguments", func(t *testing.T) {
		cases := []struct {
			name       string
			body       any
			detailPart []string
		}{
			{"missing ids", map[string]any{"reason": "known issue"}, []string{"ids"}},
			{"empty ids", map[string]any{"ids": []int64{}, "reason": "known issue"}, []string{"ids"}},
			{"missing reason", map[string]any{"ids": []int64{int64(normal.ID)}}, []string{"reason"}},
			{"blank reason", map[string]any{"ids": []int64{int64(normal.ID)}, "reason": "   "}, []string{"reason"}},
			{"missing both", map[string]any{}, []string{"ids", "reason"}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				f.sess.resetCalls()
				f.led.resetCalls()
				f.resetAnomalyQueries()
				rec := f.dismiss(tc.body)
				problem := requireToolsProblem(t, rec, http.StatusBadRequest, apperr.InvalidArgument, "")
				for _, part := range tc.detailPart {
					if !strings.Contains(problem.Detail, part) {
						t.Errorf("problem detail %q does not mention %q", problem.Detail, part)
					}
				}
				requireCalls, projectCalls, namesCalls := f.sess.counts()
				if requireCalls != 1 || projectCalls != 0 || namesCalls != 0 {
					t.Errorf("Require/ProjectOf/Names calls = %d/%d/%d, want 1/0/0", requireCalls, projectCalls, namesCalls)
				}
				if f.anomalyQueryCount() != 0 || len(f.led.decisionCallsSnapshot()) != 0 {
					t.Errorf("invalid argument anomaly queries/decisions = %d/%d, want 0/0",
						f.anomalyQueryCount(), len(f.led.decisionCallsSnapshot()))
				}
			})
		}
	})

	t.Run("reason not inline markdown", func(t *testing.T) {
		cases := []struct {
			name   string
			reason string
			detail string
		}{
			{"over the limit", strings.Repeat("a", 401), "reason: 401 characters, at most 400"},
			{"with a line break", "first line\nsecond line", "reason: must be one line"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				f.sess.resetCalls()
				f.led.resetCalls()
				f.resetAnomalyQueries()
				rec := f.dismiss(map[string]any{"ids": []int64{int64(normal.ID)}, "reason": tc.reason})
				requireToolsProblem(t, rec, http.StatusBadRequest, apperr.InvalidArgument, tc.detail)
				if len(f.led.decisionCallsSnapshot()) != 0 {
					t.Errorf("rejected reason recorded %d decisions, want 0", len(f.led.decisionCallsSnapshot()))
				}
				rows := loadDismissTestRows(t, f.db, normal.ID)
				if rows[normal.ID].DismissedAt != nil {
					t.Errorf("rejected reason dismissed the anomaly: %+v", rows[normal.ID])
				}
			})
		}
	})

	t.Run("reason at the limit", func(t *testing.T) {
		f.sess.resetCalls()
		f.led.resetCalls()
		f.resetAnomalyQueries()
		atLimit := listTestInsert(t, f.db, toolsRow(t, 1, KindIssueLeftOpen, "item/12/limit", 12, "dismissible at the limit", base, &raised, rules.RoleOwner))
		rec := f.dismiss(map[string]any{"ids": []int64{int64(atLimit.ID)}, "reason": strings.Repeat("a", 400)})
		out := decodeToolsDismiss(t, rec)
		if !slices.Equal(out.Dismissed, []int64{int64(atLimit.ID)}) {
			t.Errorf("dismissed = %v, want [%d]", out.Dismissed, atLimit.ID)
		}
	})

	t.Run("require before validation", func(t *testing.T) {
		f.sess.resetCalls()
		f.led.resetCalls()
		f.resetAnomalyQueries()
		f.sess.setRequireErr(apperr.New(apperr.NoSessionKey, "session has no identifier"))
		t.Cleanup(func() { f.sess.setRequireErr(nil) })
		rec := f.dismiss(map[string]any{})
		requireToolsProblem(t, rec, http.StatusUnauthorized, apperr.NoSessionKey, "session has no identifier")
		if f.anomalyQueryCount() != 0 || len(f.led.decisionCallsSnapshot()) != 0 {
			t.Errorf("require error before validation anomaly queries/decisions = %d/%d, want 0/0",
				f.anomalyQueryCount(), len(f.led.decisionCallsSnapshot()))
		}
	})
	f.sess.setRequireErr(nil)

	t.Run("not found", func(t *testing.T) {
		f.sess.resetCalls()
		f.led.resetCalls()
		f.resetAnomalyQueries()
		rec := f.dismiss(map[string]any{"ids": []int64{int64(normal.ID), 999}, "reason": "known issue"})
		requireToolsProblem(t, rec, http.StatusNotFound, apperr.NotFound, "unknown anomaly IDs: 999")
		if len(f.led.decisionCallsSnapshot()) != 0 {
			t.Errorf("not-found batch recorded %d decisions, want 0", len(f.led.decisionCallsSnapshot()))
		}
		rows := loadDismissTestRows(t, f.db, normal.ID, normal2.ID)
		if rows[normal.ID].DismissedAt != nil || rows[normal2.ID].DismissedAt != nil {
			t.Errorf("not-found batch changed rows: %+v", rows)
		}
	})

	t.Run("not dismissible", func(t *testing.T) {
		cases := []struct {
			name string
			row  anomalyRow
		}{
			{"external unreadable", unreadable},
			{"rules invalid", invalidRules},
			{"notification shelved", shelved},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				f.sess.resetCalls()
				f.led.resetCalls()
				f.resetAnomalyQueries()
				rec := f.dismiss(map[string]any{
					"ids":    []int64{int64(tc.row.ID), int64(normal2.ID)},
					"reason": "known issue",
				})
				wantDetail := fmt.Sprintf("anomaly IDs that cannot be dismissed with a reason: %d; they disappear automatically after recovery", tc.row.ID)
				requireToolsProblem(t, rec, http.StatusConflict, apperr.NotDismissible, wantDetail)
				if len(f.led.decisionCallsSnapshot()) != 0 {
					t.Errorf("not-dismissible batch recorded %d decisions, want 0", len(f.led.decisionCallsSnapshot()))
				}
				rows := loadDismissTestRows(t, f.db, tc.row.ID, normal2.ID)
				if rows[tc.row.ID].DismissedAt != nil || rows[normal2.ID].DismissedAt != nil {
					t.Errorf("not-dismissible batch changed rows: %+v", rows)
				}
			})
		}
	})

	t.Run("notification shelved listed as string kind", func(t *testing.T) {
		f.sess.setProject(external.Project{ID: 1, Name: "example/app"})
		f.led.putItem(ledger.Item{ID: 12, Project: 1, Kind: ledger.KindUnit, Title: "unit 12", Status: ledger.EventCreated})
		rec := f.list(nil)
		out := decodeToolsList(t, rec)
		found := false
		for _, anomaly := range out.Anomalies {
			if anomaly.ID == int64(shelved.ID) {
				found = true
				if anomaly.Kind != "notification-shelved" || anomaly.Item != nil {
					t.Errorf("notification-shelved anomaly = %+v, want kind notification-shelved without item", anomaly)
				}
			}
		}
		if !found {
			t.Errorf("list did not include notification-shelved anomaly %d: %+v", shelved.ID, out.Anomalies)
		}
	})

	t.Run("invalid json", func(t *testing.T) {
		f.sess.resetCalls()
		f.led.resetCalls()
		f.resetAnomalyQueries()
		rec := f.dismissRaw(`{"ids":"not-a-list","reason":"known issue"}`)
		requireToolsProblem(t, rec, http.StatusBadRequest, apperr.InvalidArgument, "")
		if f.anomalyQueryCount() != 0 || len(f.led.decisionCallsSnapshot()) != 0 {
			t.Errorf("invalid json anomaly queries/decisions = %d/%d, want 0/0",
				f.anomalyQueryCount(), len(f.led.decisionCallsSnapshot()))
		}
	})
}

type toolsFakeRoute struct {
	method   string
	path     string
	handlers []gin.HandlerFunc
}

type toolsFakeEndpoint struct {
	mu     sync.Mutex
	routes []toolsFakeRoute
	used   []speedhttp.Middleware
}

func (e *toolsFakeEndpoint) Route(method, path string, handlers ...gin.HandlerFunc) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.routes = append(e.routes, toolsFakeRoute{method: method, path: path, handlers: append([]gin.HandlerFunc(nil), handlers...)})
}

func (e *toolsFakeEndpoint) Use(mw speedhttp.Middleware) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.used = append(e.used, mw)
}

func (e *toolsFakeEndpoint) Accepting() bool { return true }

func (e *toolsFakeEndpoint) routesSnapshot() []toolsFakeRoute {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]toolsFakeRoute(nil), e.routes...)
}

type toolsFakeRouter struct {
	endpoint *toolsFakeEndpoint
}

func (r *toolsFakeRouter) Endpoint(name string) (speedhttp.Endpoint, error) {
	if name != "api" {
		return nil, fmt.Errorf("unknown endpoint %q", name)
	}
	return r.endpoint, nil
}

func (r *toolsFakeRouter) Endpoints() []string { return []string{"api"} }

// TestToolsModuleDeclarationAndInit checks the added requirements and that
// Init registers both tool routes on the api endpoint.
func TestToolsModuleDeclarationAndInit(t *testing.T) {
	t.Parallel()
	mod := Module(Options{})
	wantTokens := []any{
		(*db.Database)(nil),
		(*speedhttp.Router)(nil),
		(*external.Service)(nil),
		(*session.Service)(nil),
		(*ledger.Service)(nil),
		(*notify.Service)(nil),
		(*train.TargetUnavailableReader)(nil),
		(*speedlog.Logger)(nil),
	}
	var gotTokens []any
	for _, requirement := range mod.Requires {
		gotTokens = append(gotTokens, requirement.Token)
	}
	if !reflect.DeepEqual(gotTokens, wantTokens) {
		t.Errorf("Requires tokens = %#v, want %#v", gotTokens, wantTokens)
	}

	endpoint := &toolsFakeEndpoint{}
	router := &toolsFakeRouter{endpoint: endpoint}
	sess := &toolsSession{}
	reg := core.New()
	reg.Register(core.Module{
		Name:     "test-router",
		Provides: []core.Provision{{Token: (*speedhttp.Router)(nil)}},
	})
	reg.Register(core.Module{
		Name:     "test-session",
		Provides: []core.Provision{{Token: (*session.Service)(nil)}},
	})
	reg.Supply(router, "test-router")
	reg.Supply(sess, "test-session")
	if mod.Init == nil {
		t.Fatal("Module.Init is nil")
	}
	svc := newService(nil, nil, nil, newFakeSessions(), Options{})
	if err := mod.Init(t.Context(), reg, svc); err != nil {
		t.Fatalf("Module.Init: %v", err)
	}
	routes := endpoint.routesSnapshot()
	if len(routes) != 2 {
		t.Fatalf("registered %d routes, want 2", len(routes))
	}
	if routes[0].method != http.MethodGet || routes[0].path != "/api/v1/reconcile/list" || len(routes[0].handlers) != 1 || routes[0].handlers[0] == nil {
		t.Errorf("route 0 = %s %s with %d handlers, want GET /api/v1/reconcile/list", routes[0].method, routes[0].path, len(routes[0].handlers))
	}
	if routes[1].method != http.MethodPost || routes[1].path != "/api/v1/reconcile/dismiss" || len(routes[1].handlers) != 1 || routes[1].handlers[0] == nil {
		t.Errorf("route 1 = %s %s with %d handlers, want POST /api/v1/reconcile/dismiss", routes[1].method, routes[1].path, len(routes[1].handlers))
	}
}

// TestToolsListItemGetAtMostOnce checks reconcile.list calls ledger.Get at most once per item.
func TestToolsListItemGetAtMostOnce(t *testing.T) {
	t.Parallel()

	f := newToolsFixture(t)
	f.setCaller(9, "engineer-1")
	f.sess.setProject(external.Project{ID: 1, Name: "example/app"})
	f.sess.setNames(map[session.SessionID]string{1: "engineer-1", 2: "architect-a"})
	f.led.putItem(ledger.Item{
		ID: 12, Project: 1, Kind: ledger.KindUnit, Title: "unit twelve",
		Issue: 41, Status: ledger.EventStarted, Owner: 1, Assignee: 2,
	})
	f.led.putItem(ledger.Item{
		ID: 13, Project: 1, Kind: ledger.KindWorkItem, Title: "work thirteen",
		Status: ledger.EventCreated, Owner: 1,
	})
	f.ext.putProject(external.Project{ID: 1, Name: "example/app"})
	base := time.Date(2026, 1, 2, 15, 0, 0, 0, time.UTC)
	raised := base.Add(30 * time.Minute)
	listTestInsert(t, f.db, toolsRow(t, 1, KindIssueLeftOpen, "item/12", 12, "issue open", base, &raised, rules.RoleOwner))
	listTestInsert(t, f.db, toolsRow(t, 1, KindIssueStateMismatch, "item/12:rules", 12, "state mismatch", base.Add(time.Minute), &raised, rules.RoleOwner, rules.RoleAssignee))
	listTestInsert(t, f.db, toolsRow(t, 1, KindBranchMissing, "branch/13", 13, "branch missing", base.Add(2*time.Minute), &raised, rules.RoleOwner))

	f.led.resetCalls()
	f.ext.resetCalls()
	rec := f.list(nil)
	out := decodeToolsList(t, rec)
	if len(out.Anomalies) != 3 {
		t.Fatalf("anomalies = %+v, want 3", out.Anomalies)
	}
	for _, anomaly := range out.Anomalies {
		if anomaly.Item == nil {
			t.Errorf("anomaly %d item = nil, want item", anomaly.ID)
		}
	}
	if got := f.led.getItemCallCount(); got != 2 {
		t.Fatalf("ledger.Get calls = %d, want 2 (one per distinct item)", got)
	}
}
