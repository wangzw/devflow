package train

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	github "github.com/wangzw/devflow/internal/external/github/rest"
)

const submitTestHang = 5 * time.Second

var submitTestTime = time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)

func submitTestSHA(c byte) string {
	return strings.Repeat(string(c), 40)
}

func submitTestTimePtr(t time.Time) *time.Time {
	return &t
}

func submitTestConfig() Config {
	cfg := DefaultConfig()
	cfg.DefaultTarget = "main"
	cfg.AllowedTargets = []string{"main", "integ/*"}
	return cfg
}

func submitTestProject() external.Project {
	return external.Project{ID: 7, Name: "acme/app", Target: "main"}
}

type submitTestClock struct {
	mu  sync.Mutex
	now time.Time
}

func newSubmitTestClock(now time.Time) *submitTestClock {
	return &submitTestClock{now: now}
}

func (c *submitTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now.UTC()
}

func (c *submitTestClock) After(time.Duration) <-chan time.Time {
	return make(chan time.Time)
}

func (c *submitTestClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

type submitTestLogRecord struct {
	level slog.Level
	msg   string
	attrs map[string]any
}

type submitTestLogHandler struct {
	mu      sync.Mutex
	records []submitTestLogRecord
}

func (*submitTestLogHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *submitTestLogHandler) Handle(_ context.Context, r slog.Record) error {
	attrs := make(map[string]any)
	r.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.Any()
		return true
	})
	h.mu.Lock()
	h.records = append(h.records, submitTestLogRecord{level: r.Level, msg: r.Message, attrs: attrs})
	h.mu.Unlock()
	return nil
}

func (h *submitTestLogHandler) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h *submitTestLogHandler) WithGroup(string) slog.Handler { return h }

func (h *submitTestLogHandler) snapshot() []submitTestLogRecord {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]submitTestLogRecord(nil), h.records...)
}

type submitTestLinearCall struct {
	ID   external.ProjectID
	Base string
	Head string
}

type submitTestExternal struct {
	external.Service

	mu         sync.Mutex
	validateFn func(ctx context.Context, id external.ProjectID, base, head string) (external.LinearState, error)
	calls      []submitTestLinearCall
	tokenCalls int
}

func (e *submitTestExternal) Token(context.Context) (string, error) {
	e.mu.Lock()
	e.tokenCalls++
	e.mu.Unlock()
	return "", errors.New("submit_test: unexpected token access")
}

func (e *submitTestExternal) ValidateSegmentLinear(ctx context.Context, id external.ProjectID, base, head string) (external.LinearState, error) {
	e.mu.Lock()
	e.calls = append(e.calls, submitTestLinearCall{ID: id, Base: base, Head: head})
	fn := e.validateFn
	e.mu.Unlock()
	if fn != nil {
		return fn(ctx, id, base, head)
	}
	return external.LinearOK, nil
}

func (e *submitTestExternal) records() []submitTestLinearCall {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]submitTestLinearCall(nil), e.calls...)
}

func (e *submitTestExternal) tokenCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.tokenCalls
}

type submitTestGitHub struct {
	github.Client

	mu       sync.Mutex
	branches map[string]string
	errs     map[string]error
	calls    map[string]int
	hook     func(ctx context.Context, branch string) (string, error, bool)
}

func newSubmitTestGitHub(branches map[string]string) *submitTestGitHub {
	g := &submitTestGitHub{
		branches: make(map[string]string, len(branches)),
		errs:     make(map[string]error),
		calls:    make(map[string]int),
	}
	for branch, sha := range branches {
		g.branches[branch] = sha
	}
	return g
}

func (g *submitTestGitHub) setBranch(branch, sha string) {
	g.mu.Lock()
	g.branches[branch] = sha
	delete(g.errs, branch)
	g.mu.Unlock()
}

func (g *submitTestGitHub) setBranchError(branch string, err error) {
	g.mu.Lock()
	g.errs[branch] = err
	g.mu.Unlock()
}

func (g *submitTestGitHub) removeBranch(branch string) {
	g.mu.Lock()
	delete(g.branches, branch)
	g.mu.Unlock()
}

func (g *submitTestGitHub) setBranchHook(hook func(ctx context.Context, branch string) (string, error, bool)) {
	g.mu.Lock()
	g.hook = hook
	g.mu.Unlock()
}

func (g *submitTestGitHub) callCount(branch string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.calls[branch]
}

func (g *submitTestGitHub) totalCalls() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	total := 0
	for _, count := range g.calls {
		total += count
	}
	return total
}

func (g *submitTestGitHub) BranchHead(ctx context.Context, branch string) (string, error) {
	g.mu.Lock()
	g.calls[branch]++
	hook := g.hook
	err := g.errs[branch]
	sha, ok := g.branches[branch]
	g.mu.Unlock()
	if hook != nil {
		if got, hookErr, handled := hook(ctx, branch); handled {
			return got, hookErr
		}
	}
	if err != nil {
		return "", err
	}
	if ok {
		return sha, nil
	}
	return "", &github.Error{Kind: github.NotFound, Message: "branch not found"}
}

type submitTestWatcher struct {
	mu     sync.Mutex
	events []Event
	closed bool
}

func (w *submitTestWatcher) enqueue(event Event) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return false
	}
	w.events = append(w.events, event)
	return true
}

func (w *submitTestWatcher) close() {
	w.mu.Lock()
	w.closed = true
	w.mu.Unlock()
}

func (w *submitTestWatcher) snapshot() []Event {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]Event(nil), w.events...)
}

type submitTestVoidCall struct {
	kind       string
	target     string
	segmentIDs []int64
	actionIDs  []int64
}

type submitTestVoidHooks struct {
	mu         sync.Mutex
	calls      []submitTestVoidCall
	segmentErr error
	actionErr  error
}

func (h *submitTestVoidHooks) SegmentsVoided(_ context.Context, target string, segmentIDs []int64) error {
	h.mu.Lock()
	h.calls = append(h.calls, submitTestVoidCall{kind: "segments", target: target, segmentIDs: append([]int64(nil), segmentIDs...)})
	err := h.segmentErr
	h.mu.Unlock()
	return err
}

func (h *submitTestVoidHooks) PendingActions(_ context.Context, target string, actionIDs []int64) error {
	h.mu.Lock()
	h.calls = append(h.calls, submitTestVoidCall{kind: "actions", target: target, actionIDs: append([]int64(nil), actionIDs...)})
	err := h.actionErr
	h.mu.Unlock()
	return err
}

func (h *submitTestVoidHooks) snapshot() []submitTestVoidCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]submitTestVoidCall(nil), h.calls...)
}

func submitTestDefaultSeams(stages tickStages) runtimeHooks {
	if stages == nil {
		stages = noopTickStages{}
	}
	return runtimeHooks{
		stages:           stages,
		newTickExtension: func(*Service, failureArbiterRuntime, actionRuntime) tickExtension { return noopTickExtension{} },
		runTick:          func(*targetActor, context.Context) error { return nil },
		tryTick:          func(*targetActor, context.Context) (bool, error) { return false, nil },
		bootstrapRuntime: func(*Service, context.Context) {},
	}
}

func submitTestUseSeams(t *testing.T, stages tickStages) {
	t.Helper()
	saved := runtimeSeams
	runtimeSeams = submitTestDefaultSeams(stages)
	t.Cleanup(func() { runtimeSeams = saved })
}

type submitTestServiceOptions struct {
	project     external.Project
	cfg         Config
	db          *gorm.DB
	gh          *submitTestGitHub
	ext         *submitTestExternal
	clk         *submitTestClock
	stages      tickStages
	start       bool
	nilExternal bool
}

type submitTestEnv struct {
	svc     *Service
	db      *gorm.DB
	gh      *submitTestGitHub
	ext     *submitTestExternal
	clk     *submitTestClock
	logs    *submitTestLogHandler
	project external.Project
}

func newSubmitTestService(t *testing.T, opts submitTestServiceOptions) *submitTestEnv {
	t.Helper()
	project := opts.project
	if project.ID == 0 {
		project = submitTestProject()
	}
	cfg := opts.cfg
	if cfg.DefaultTarget == "" {
		cfg = submitTestConfig()
	}
	db := opts.db
	if db == nil {
		db = newStoreTestDB(t)
	}
	gh := opts.gh
	if gh == nil {
		gh = newSubmitTestGitHub(nil)
	}
	ext := opts.ext
	if ext == nil && !opts.nilExternal {
		ext = &submitTestExternal{}
	}
	clk := opts.clk
	if clk == nil {
		clk = newSubmitTestClock(submitTestTime)
	}
	logs := &submitTestLogHandler{}
	submitTestUseSeams(t, opts.stages)
	var extService external.Service
	if ext != nil {
		extService = ext
	}
	svc, err := New(Options{
		Project:  project,
		Config:   cfg,
		DB:       db,
		External: extService,
		Logger:   slog.New(logs),
		Clock:    clk,
		GitHub:   gh,
	})
	if err != nil {
		t.Fatalf("creating submit test service: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), submitTestHang)
		defer cancel()
		if err := svc.Stop(ctx); err != nil {
			t.Errorf("stopping submit test service: %v", err)
		}
	})
	if opts.start {
		if err := svc.Start(context.Background()); err != nil {
			t.Fatalf("starting submit test service: %v", err)
		}
	}
	return &submitTestEnv{svc: svc, db: db, gh: gh, ext: ext, clk: clk, logs: logs, project: project}
}

func submitRegisterTarget(t *testing.T, env *submitTestEnv, target, head string) *targetActor {
	t.Helper()
	if head != "" {
		env.gh.setBranch(target, head)
	}
	actor, perr := env.svc.actorFor(context.Background(), target, targetAutoRegister)
	if perr != nil {
		t.Fatalf("registering target %s: %v", target, perr)
	}
	return actor
}

func submitWaitIdle(t *testing.T, env *submitTestEnv) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), submitTestHang)
	defer cancel()
	if err := env.svc.WaitIdle(ctx); err != nil {
		t.Fatalf("WaitIdle: %v", err)
	}
}

func submitCheckProblem(t *testing.T, err error, status int, code apperr.Code) *apperr.Error {
	t.Helper()
	if err == nil {
		t.Fatalf("expected problem %s (%d), got nil error", code, status)
	}
	var perr *apperr.Error
	if !errors.As(err, &perr) || perr == nil {
		t.Fatalf("error %v is not *apperr.Error", err)
	}
	wantCode := code
	p := apperr.Problem(perr)
	if p.Status != status {
		t.Errorf("problem status = %d, want %d (%+v)", p.Status, status, perr)
	}
	if perr.Code != wantCode || p.Type != apperr.ProblemType(wantCode) {
		t.Errorf("problem code/type = %q/%q, want %q/%q", perr.Code, p.Type, wantCode, apperr.ProblemType(wantCode))
	}
	return perr
}

func submitCheckBaseProblem(t *testing.T, err error) *apperr.Error {
	t.Helper()
	if err == nil {
		t.Fatal("expected base internal problem, got nil error")
	}
	var perr *apperr.Error
	if !errors.As(err, &perr) || perr == nil {
		t.Fatalf("error %v is not *apperr.Error", err)
	}
	p := apperr.Problem(perr)
	if perr.Code != apperr.Internal || p.Status != http.StatusInternalServerError ||
		p.Type != apperr.ProblemType(apperr.Internal) ||
		p.Title != http.StatusText(http.StatusInternalServerError) ||
		perr.Detail != "internal server error" || perr.Extensions != nil || perr.Headers != nil {
		t.Errorf("problem = %+v (wire %+v), want base internal server problem", perr, p)
	}
	return perr
}

func submitExtString(t *testing.T, ext apperr.Extensions, key string) string {
	t.Helper()
	value, ok := ext[key]
	if !ok {
		t.Fatalf("problem extensions lack %q: %v", key, ext)
	}
	text, ok := value.(string)
	if !ok {
		t.Fatalf("problem extension %q = %#v (%T), want string", key, value, value)
	}
	return text
}

func submitExtInt(t *testing.T, ext apperr.Extensions, key string) int {
	t.Helper()
	value, ok := ext[key]
	if !ok {
		t.Fatalf("problem extensions lack %q: %v", key, ext)
	}
	number, ok := value.(int)
	if !ok {
		t.Fatalf("problem extension %q = %#v (%T), want int", key, value, value)
	}
	return number
}

func submitExtInt64(t *testing.T, ext apperr.Extensions, key string) int64 {
	t.Helper()
	value, ok := ext[key]
	if !ok {
		t.Fatalf("problem extensions lack %q: %v", key, ext)
	}
	number, ok := value.(int64)
	if !ok {
		t.Fatalf("problem extension %q = %#v (%T), want int64", key, value, value)
	}
	return number
}

func submitExtStrings(t *testing.T, ext apperr.Extensions, key string) []string {
	t.Helper()
	value, ok := ext[key]
	if !ok {
		t.Fatalf("problem extensions lack %q: %v", key, ext)
	}
	list, ok := value.([]string)
	if !ok {
		t.Fatalf("problem extension %q = %#v (%T), want []string", key, value, value)
	}
	return list
}

func submitTestCount(t *testing.T, db *gorm.DB, table string) int64 {
	t.Helper()
	var count int64
	if err := db.Table(table).Count(&count).Error; err != nil {
		t.Fatalf("counting %s: %v", table, err)
	}
	return count
}

func submitAssertNoRows(t *testing.T, db *gorm.DB) {
	t.Helper()
	for _, table := range []string{"train_targets", "train_segments", "train_events", "train_actions"} {
		if count := submitTestCount(t, db, table); count != 0 {
			t.Errorf("%s has %d rows, want 0", table, count)
		}
	}
}

func submitCountRows(t *testing.T, db *gorm.DB, table, query string, args ...any) int64 {
	t.Helper()
	handle := db.Table(table)
	if query != "" {
		handle = handle.Where(query, args...)
	}
	var count int64
	if err := handle.Count(&count).Error; err != nil {
		t.Fatalf("counting %s: %v", table, err)
	}
	return count
}

func submitStoredEvents(t *testing.T, db *gorm.DB, repo, target string) []eventRow {
	t.Helper()
	var rows []eventRow
	if err := db.Table("train_events").
		Where("repo = ? AND target = ?", repo, target).
		Order("id ASC").
		Find(&rows).Error; err != nil {
		t.Fatalf("loading events for %s/%s: %v", repo, target, err)
	}
	return rows
}

func submitStoredPayload(t *testing.T, row eventRow) map[string]any {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal([]byte(row.Payload), &payload); err != nil {
		t.Fatalf("decoding event %d payload: %v", row.ID, err)
	}
	return payload
}

func submitPayloadInt64Slice(t *testing.T, payload map[string]any, key string) []int64 {
	t.Helper()
	value, ok := payload[key]
	if !ok {
		t.Fatalf("payload lacks %q: %v", key, payload)
	}
	items, ok := value.([]any)
	if !ok {
		t.Fatalf("payload %q = %#v (%T), want array", key, value, value)
	}
	out := make([]int64, 0, len(items))
	for _, item := range items {
		number, ok := item.(float64)
		if !ok {
			t.Fatalf("payload %q item = %#v (%T), want number", key, item, item)
		}
		out = append(out, int64(number))
	}
	return out
}

func submitInt64Equal(left, right []int64) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

func submitStringsEqual(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

func submitTestWaitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(submitTestHang)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// TestSubmitRequestValidation checks missing or malformed submit fields and mode values are rejected with invalid-argument.
func TestSubmitRequestValidation(t *testing.T) {
	validHead := submitTestSHA('a')
	validBase := submitTestSHA('b')
	baseReq := SubmitRequest{
		Target:      "main",
		Branch:      "train/main/seg",
		Head:        validHead,
		Base:        validBase,
		Tag:         "issue-1",
		RequestedBy: "dev",
	}
	cases := []struct {
		name   string
		mutate func(*SubmitRequest)
	}{
		{"missing target", func(r *SubmitRequest) { r.Target = "" }},
		{"missing branch", func(r *SubmitRequest) { r.Branch = "" }},
		{"missing head", func(r *SubmitRequest) { r.Head = "" }},
		{"missing base", func(r *SubmitRequest) { r.Base = "" }},
		{"missing requested_by", func(r *SubmitRequest) { r.RequestedBy = "" }},
		{"blank requested_by", func(r *SubmitRequest) { r.RequestedBy = "   " }},
		{"invalid mode", func(r *SubmitRequest) { r.Mode = "fast" }},
		{"short head", func(r *SubmitRequest) { r.Head = "abc123" }},
		{"non-hex head", func(r *SubmitRequest) { r.Head = strings.Repeat("g", 40) }},
		{"long base", func(r *SubmitRequest) { r.Base = strings.Repeat("b", 41) }},
		{"non-hex base", func(r *SubmitRequest) { r.Base = strings.Repeat("A", 40) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newSubmitTestService(t, submitTestServiceOptions{})
			req := baseReq
			tc.mutate(&req)
			resp, err := env.svc.Submit(context.Background(), req)
			if resp.SegmentID != 0 || resp.State != "" || resp.Position != 0 || resp.Cursor != 0 {
				t.Errorf("response = %+v, want zero value", resp)
			}
			submitCheckProblem(t, err, http.StatusBadRequest, "invalid-argument")
			if calls := env.gh.totalCalls(); calls != 0 {
				t.Errorf("BranchHead calls = %d, want 0 for invalid fields", calls)
			}
			if calls := len(env.ext.records()); calls != 0 {
				t.Errorf("ValidateSegmentLinear calls = %d, want 0 for invalid fields", calls)
			}
			submitAssertNoRows(t, env.db)
		})
	}

	t.Run("nil service", func(t *testing.T) {
		var svc *Service
		_, err := svc.Submit(context.Background(), baseReq)
		submitCheckBaseProblem(t, err)
	})
}

// TestSubmitTargetAndBranchValidation checks target, branch, head and GitHub error handling without state changes.
func TestSubmitTargetAndBranchValidation(t *testing.T) {
	validHead := submitTestSHA('a')
	validBase := submitTestSHA('b')
	request := func(target string) SubmitRequest {
		return SubmitRequest{
			Target:      target,
			Branch:      "train/" + target + "/seg",
			Head:        validHead,
			Base:        validBase,
			RequestedBy: "dev",
		}
	}

	t.Run("disallowed target returns extensions", func(t *testing.T) {
		cfg := submitTestConfig()
		cfg.AllowedTargets = []string{"main"}
		env := newSubmitTestService(t, submitTestServiceOptions{cfg: cfg})
		_, err := env.svc.Submit(context.Background(), request("other"))
		perr := submitCheckProblem(t, err, 400, "invalid-argument")
		if got := submitExtString(t, perr.Extensions, "target"); got != "other" {
			t.Errorf("extension target = %q, want other", got)
		}
		allowed := submitExtStrings(t, perr.Extensions, "allowed_targets")
		if len(allowed) != 1 || allowed[0] != "main" {
			t.Errorf("extension allowed_targets = %v, want [main]", allowed)
		}
		if calls := env.gh.totalCalls(); calls != 0 {
			t.Errorf("BranchHead calls = %d, want 0", calls)
		}
		submitAssertNoRows(t, env.db)
	})

	t.Run("train prefix target rejected before registration", func(t *testing.T) {
		cfg := submitTestConfig()
		cfg.AllowedTargets = []string{"main", "train/*"}
		env := newSubmitTestService(t, submitTestServiceOptions{cfg: cfg})
		req := request("train/foo")
		req.Branch = "train/train/foo/seg"
		_, err := env.svc.Submit(context.Background(), req)
		submitCheckProblem(t, err, 400, "invalid-argument")
		if calls := env.gh.totalCalls(); calls != 0 {
			t.Errorf("BranchHead calls = %d, want 0", calls)
		}
		submitAssertNoRows(t, env.db)
	})

	t.Run("allowed new target auto-registers and accepts", func(t *testing.T) {
		base := submitTestSHA('1')
		seg := submitTestSHA('2')
		env := newSubmitTestService(t, submitTestServiceOptions{})
		env.gh.setBranch("integ/release-1", base)
		env.gh.setBranch("train/integ/release-1/1", seg)
		resp, err := env.svc.Submit(context.Background(), SubmitRequest{
			Target:      "integ/release-1",
			Branch:      "train/integ/release-1/1",
			Head:        seg,
			Base:        base,
			RequestedBy: "dev",
		})
		if err != nil {
			t.Fatalf("submit for new target: %v", err)
		}
		if resp.SegmentID != 1 || resp.Position != 1 || resp.State != "accepted" {
			t.Errorf("response = %+v, want accepted at position 1", resp)
		}
		row, found, err := env.svc.store.targetByKey(env.db, env.svc.repoKey(), "integ/release-1")
		if err != nil || !found {
			t.Fatalf("loading auto-registered target: found=%v err=%v", found, err)
		}
		if row.TargetHead != base || row.NextBase != seg || row.LastLandedHead != base {
			t.Errorf("target row = %+v, want baseline %s and next_base %s", row, base, seg)
		}
		if row.ObservedAt == nil || !row.ObservedAt.Equal(env.clk.Now()) {
			t.Errorf("observed_at = %v, want %v", row.ObservedAt, env.clk.Now())
		}
		if calls := env.gh.callCount("integ/release-1"); calls != 2 {
			t.Errorf("target BranchHead calls = %d, want 2 (registration and submit validation)", calls)
		}
		if count := submitTestCount(t, env.db, "train_segments"); count != 1 {
			t.Errorf("segments = %d, want 1", count)
		}
	})

	t.Run("missing new target branch returns not-found without rows", func(t *testing.T) {
		env := newSubmitTestService(t, submitTestServiceOptions{})
		_, err := env.svc.Submit(context.Background(), request("main"))
		submitCheckProblem(t, err, 404, "not-found")
		submitAssertNoRows(t, env.db)
	})

	t.Run("missing existing target branch leaves state unchanged", func(t *testing.T) {
		env := newSubmitTestService(t, submitTestServiceOptions{})
		submitRegisterTarget(t, env, "main", validBase)
		before, found, err := env.svc.store.targetByKey(env.db, env.svc.repoKey(), "main")
		if err != nil || !found {
			t.Fatalf("loading target before submit: found=%v err=%v", found, err)
		}
		env.gh.removeBranch("main")
		_, err = env.svc.Submit(context.Background(), request("main"))
		submitCheckProblem(t, err, 404, "not-found")
		after, found, loadErr := env.svc.store.targetByKey(env.db, env.svc.repoKey(), "main")
		if loadErr != nil || !found {
			t.Fatalf("loading target after submit: found=%v err=%v", found, loadErr)
		}
		if after.InvalidAt != nil {
			t.Errorf("invalid_at = %v, want nil; tick decides invalidation", after.InvalidAt)
		}
		if after.TargetHead != before.TargetHead || after.NextBase != before.NextBase || after.LastCursor != before.LastCursor {
			t.Errorf("target changed after missing branch: before=%+v after=%+v", before, after)
		}
		if count := submitTestCount(t, env.db, "train_segments"); count != 0 {
			t.Errorf("segments = %d, want 0", count)
		}
		if count := submitTestCount(t, env.db, "train_events"); count != 0 {
			t.Errorf("events = %d, want 0", count)
		}
	})

	t.Run("target GitHub error maps without rows", func(t *testing.T) {
		env := newSubmitTestService(t, submitTestServiceOptions{})
		env.gh.setBranchError("main", &github.Error{Kind: github.RateLimited, Status: 429, Message: "slow down", RetryAfter: 2 * time.Second})
		_, err := env.svc.Submit(context.Background(), request("main"))
		perr := submitCheckProblem(t, err, 503, "rate-limited")
		if got := perr.Headers["Retry-After"]; got != "2" {
			t.Errorf("Retry-After header = %q, want 2", got)
		}
		submitAssertNoRows(t, env.db)
	})

	t.Run("head mismatch normal returns actual_head only", func(t *testing.T) {
		targetHead := submitTestSHA('1')
		requestedHead := submitTestSHA('2')
		actualHead := submitTestSHA('3')
		env := newSubmitTestService(t, submitTestServiceOptions{})
		submitRegisterTarget(t, env, "main", targetHead)
		env.gh.setBranch("train/main/seg", actualHead)
		_, err := env.svc.Submit(context.Background(), SubmitRequest{
			Target: "main", Branch: "train/main/seg", Head: requestedHead, Base: targetHead, RequestedBy: "dev",
		})
		perr := submitCheckProblem(t, err, 409, "conflict")
		if got := submitExtString(t, perr.Extensions, "actual_head"); got != actualHead {
			t.Errorf("actual_head = %q, want %q", got, actualHead)
		}
		if _, ok := perr.Extensions["next_base"]; ok {
			t.Errorf("normal conflict unexpectedly carries next_base: %v", perr.Extensions)
		}
		if _, ok := perr.Extensions["insert_points"]; ok {
			t.Errorf("normal conflict unexpectedly carries insert_points: %v", perr.Extensions)
		}
		if count := submitTestCount(t, env.db, "train_segments"); count != 0 {
			t.Errorf("segments = %d, want 0", count)
		}
		if count := submitTestCount(t, env.db, "train_events"); count != 0 {
			t.Errorf("events = %d, want 0", count)
		}
	})

	t.Run("head mismatch urgent adds next_base and insert_points", func(t *testing.T) {
		targetHead := submitTestSHA('1')
		requestedHead := submitTestSHA('2')
		actualHead := submitTestSHA('3')
		env := newSubmitTestService(t, submitTestServiceOptions{})
		submitRegisterTarget(t, env, "main", targetHead)
		env.gh.setBranch("train/main/seg", actualHead)
		_, err := env.svc.Submit(context.Background(), SubmitRequest{
			Target: "main", Branch: "train/main/seg", Head: requestedHead, Base: targetHead,
			RequestedBy: "dev", Mode: "urgent", Reason: "hotfix",
		})
		perr := submitCheckProblem(t, err, 409, "conflict")
		if got := submitExtString(t, perr.Extensions, "actual_head"); got != actualHead {
			t.Errorf("actual_head = %q, want %q", got, actualHead)
		}
		if got := submitExtString(t, perr.Extensions, "next_base"); got != targetHead {
			t.Errorf("next_base = %q, want %q", got, targetHead)
		}
		points := submitExtStrings(t, perr.Extensions, "insert_points")
		if len(points) != 1 || points[0] != targetHead {
			t.Errorf("insert_points = %v, want [%s]", points, targetHead)
		}
		if count := submitTestCount(t, env.db, "train_segments"); count != 0 {
			t.Errorf("segments = %d, want 0", count)
		}
		if count := submitTestCount(t, env.db, "train_events"); count != 0 {
			t.Errorf("events = %d, want 0", count)
		}
	})

	t.Run("head mismatch carries branch_in_flight for open segment", func(t *testing.T) {
		targetHead := submitTestSHA('1')
		requestedHead := submitTestSHA('2')
		actualHead := submitTestSHA('3')
		env := newSubmitTestService(t, submitTestServiceOptions{})
		submitRegisterTarget(t, env, "main", targetHead)
		open := segmentRow{
			Repo: env.svc.repoKey(), Target: "main", Branch: "train/main/seg",
			Kind: "segment", Base: targetHead, Head: requestedHead, State: "accepted",
			RequestedBy: "dev", AcceptedAt: submitTestTime,
		}
		if err := env.svc.store.insertSegment(env.db, &open); err != nil {
			t.Fatalf("seeding open segment: %v", err)
		}
		env.gh.setBranch("train/main/seg", actualHead)
		_, err := env.svc.Submit(context.Background(), SubmitRequest{
			Target: "main", Branch: "train/main/seg", Head: requestedHead, Base: targetHead, RequestedBy: "dev",
		})
		perr := submitCheckProblem(t, err, 409, "conflict")
		if got := submitExtString(t, perr.Extensions, "actual_head"); got != actualHead {
			t.Errorf("actual_head = %q, want %q", got, actualHead)
		}
		if got := submitExtInt64(t, perr.Extensions, "branch_in_flight"); got != open.ID {
			t.Errorf("branch_in_flight = %d, want %d", got, open.ID)
		}
	})

	t.Run("missing branch carries branch_in_flight for open segment", func(t *testing.T) {
		targetHead := submitTestSHA('1')
		requestedHead := submitTestSHA('2')
		env := newSubmitTestService(t, submitTestServiceOptions{})
		submitRegisterTarget(t, env, "main", targetHead)
		open := segmentRow{
			Repo: env.svc.repoKey(), Target: "main", Branch: "train/main/missing",
			Kind: "segment", Base: targetHead, Head: requestedHead, State: "accepted",
			RequestedBy: "dev", AcceptedAt: submitTestTime,
		}
		if err := env.svc.store.insertSegment(env.db, &open); err != nil {
			t.Fatalf("seeding open segment: %v", err)
		}
		_, err := env.svc.Submit(context.Background(), SubmitRequest{
			Target: "main", Branch: "train/main/missing", Head: requestedHead, Base: targetHead, RequestedBy: "dev",
		})
		perr := submitCheckProblem(t, err, 404, "not-found")
		if got := submitExtInt64(t, perr.Extensions, "branch_in_flight"); got != open.ID {
			t.Errorf("branch_in_flight = %d, want %d", got, open.ID)
		}
	})

	t.Run("prefix rejection carries branch_in_flight for open segment", func(t *testing.T) {
		targetHead := submitTestSHA('1')
		requestedHead := submitTestSHA('2')
		env := newSubmitTestService(t, submitTestServiceOptions{})
		submitRegisterTarget(t, env, "main", targetHead)
		open := segmentRow{
			Repo: env.svc.repoKey(), Target: "main", Branch: "feature/whatever",
			Kind: "segment", Base: targetHead, Head: requestedHead, State: "accepted",
			RequestedBy: "dev", AcceptedAt: submitTestTime,
		}
		if err := env.svc.store.insertSegment(env.db, &open); err != nil {
			t.Fatalf("seeding open segment: %v", err)
		}
		env.gh.setBranch("feature/whatever", requestedHead)
		_, err := env.svc.Submit(context.Background(), SubmitRequest{
			Target: "main", Branch: "feature/whatever", Head: requestedHead, Base: targetHead, RequestedBy: "dev",
		})
		perr := submitCheckProblem(t, err, 400, "invalid-argument")
		if got := submitExtInt64(t, perr.Extensions, "branch_in_flight"); got != open.ID {
			t.Errorf("branch_in_flight = %d, want %d", got, open.ID)
		}
	})

	prefixCases := []struct {
		name   string
		branch string
		head   string
		base   string
	}{
		{"wrong root prefix", "feature/x", submitTestSHA('2'), submitTestSHA('1')},
		{"wrong target prefix", "train/other/x", submitTestSHA('2'), submitTestSHA('1')},
		{"missing trailing slash", "train/main", submitTestSHA('2'), submitTestSHA('1')},
		{"branch equals target", "main", submitTestSHA('1'), submitTestSHA('1')},
	}
	for _, tc := range prefixCases {
		t.Run("prefix "+tc.name, func(t *testing.T) {
			env := newSubmitTestService(t, submitTestServiceOptions{})
			submitRegisterTarget(t, env, "main", submitTestSHA('1'))
			env.gh.setBranch(tc.branch, tc.head)
			_, err := env.svc.Submit(context.Background(), SubmitRequest{
				Target: "main", Branch: tc.branch, Head: tc.head, Base: tc.base, RequestedBy: "dev",
			})
			submitCheckProblem(t, err, 400, "invalid-argument")
			if count := submitTestCount(t, env.db, "train_segments"); count != 0 {
				t.Errorf("segments = %d, want 0", count)
			}
			if count := submitTestCount(t, env.db, "train_events"); count != 0 {
				t.Errorf("events = %d, want 0", count)
			}
		})
	}

	t.Run("github errors leave state unchanged", func(t *testing.T) {
		targetHead := submitTestSHA('1')
		head := submitTestSHA('2')
		cases := []struct {
			name       string
			err        error
			wantStatus int
			wantCode   apperr.Code
		}{
			{"github error", &github.Error{Kind: github.GitHub, Status: 500, Message: "boom"}, 502, "github-error"},
			{"auth error", &github.Error{Kind: github.Auth, Status: 401, Message: "bad token"}, 502, "auth-error"},
			{"rate limited", &github.Error{Kind: github.RateLimited, Status: 429, Message: "slow", RetryAfter: 3 * time.Second}, 503, "rate-limited"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				env := newSubmitTestService(t, submitTestServiceOptions{})
				submitRegisterTarget(t, env, "main", targetHead)
				before, _, _ := env.svc.store.targetByKey(env.db, env.svc.repoKey(), "main")
				env.gh.setBranch("train/main/seg", head)
				env.gh.setBranchError("train/main/seg", tc.err)
				_, err := env.svc.Submit(context.Background(), SubmitRequest{
					Target: "main", Branch: "train/main/seg", Head: head, Base: targetHead, RequestedBy: "dev",
				})
				perr := submitCheckProblem(t, err, tc.wantStatus, tc.wantCode)
				if tc.wantCode == "rate-limited" && perr.Headers["Retry-After"] != "3" {
					t.Errorf("Retry-After = %q, want 3", perr.Headers["Retry-After"])
				}
				after, _, _ := env.svc.store.targetByKey(env.db, env.svc.repoKey(), "main")
				if after.NextBase != before.NextBase || after.LastCursor != before.LastCursor || after.TargetHead != before.TargetHead {
					t.Errorf("target changed after %s: before=%+v after=%+v", tc.name, before, after)
				}
				if got := submitTestCount(t, env.db, "train_segments"); got != 0 {
					t.Errorf("segments = %d, want 0", got)
				}
				if got := submitTestCount(t, env.db, "train_events"); got != 0 {
					t.Errorf("events = %d, want 0", got)
				}
			})
		}
	})
}

// TestSubmitContextEnded checks canceled or expired contexts and GitHub read deadlines map to the expected problems.
func TestSubmitContextEnded(t *testing.T) {
	targetHead := submitTestSHA('1')
	head := submitTestSHA('2')
	req := SubmitRequest{
		Target: "main", Branch: "train/main/seg", Head: head, Base: targetHead, RequestedBy: "dev",
	}

	t.Run("github deadline maps to github-error 502", func(t *testing.T) {
		env := newSubmitTestService(t, submitTestServiceOptions{})
		submitRegisterTarget(t, env, "main", targetHead)
		env.gh.setBranchError("main", context.DeadlineExceeded)
		env.gh.setBranch("train/main/seg", head)
		_, err := env.svc.Submit(context.Background(), req)
		perr := submitCheckProblem(t, err, http.StatusBadGateway, "github-error")
		if perr.Title != "GitHub request failed" || perr.Detail != "GitHub request timed out" {
			t.Errorf("problem title/detail = %q/%q, want GitHub request failed/timed out", perr.Title, perr.Detail)
		}
	})

	for _, tc := range []struct {
		name string
		ctx  func() (context.Context, context.CancelFunc)
	}{
		{
			name: "canceled context returns base 500",
			ctx: func() (context.Context, context.CancelFunc) {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				return ctx, cancel
			},
		},
		{
			name: "deadline context returns base 500",
			ctx: func() (context.Context, context.CancelFunc) {
				ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
				return ctx, cancel
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newSubmitTestService(t, submitTestServiceOptions{})
			submitRegisterTarget(t, env, "main", targetHead)
			env.gh.setBranch("train/main/seg", head)
			ctx, cancel := tc.ctx()
			defer cancel()
			_, err := env.svc.Submit(ctx, req)
			submitCheckBaseProblem(t, err)
		})
	}
}

// TestSubmitNormalAcceptAndIdempotency checks a normal submit writes the segment, event and target state, and replay is idempotent.
func TestSubmitNormalAcceptAndIdempotency(t *testing.T) {
	base := submitTestSHA('1')
	seg1 := submitTestSHA('2')
	seg2 := submitTestSHA('3')
	env := newSubmitTestService(t, submitTestServiceOptions{})
	env.gh.setBranch("main", base)
	env.gh.setBranch("train/main/1", seg1)
	env.gh.setBranch("train/main/2", seg2)
	actor := submitRegisterTarget(t, env, "main", base)
	watcher := &submitTestWatcher{}
	if _, ok := actor.subscribeWatch(context.Background(), watcher); !ok {
		t.Fatal("subscribeWatch returned false")
	}

	req1 := SubmitRequest{
		Target:      "main",
		Branch:      "train/main/1",
		Head:        seg1,
		Base:        base,
		Tag:         "issue-1",
		RequestedBy: "dev-a",
		Reason:      strings.Repeat("r", 1500),
	}
	resp1, err := env.svc.Submit(context.Background(), req1)
	if err != nil {
		t.Fatalf("submitting first segment: %v", err)
	}
	if resp1.SegmentID != 1 || resp1.State != "accepted" || resp1.Position != 1 || resp1.Cursor == 0 {
		t.Fatalf("first response = %+v, want accepted id 1 position 1 cursor", resp1)
	}
	if resp1.VoidedSegments == nil || len(resp1.VoidedSegments) != 0 {
		t.Errorf("first voided_segments = %#v, want empty array", resp1.VoidedSegments)
	}
	if !resp1.AcceptedAt.Equal(submitTestTime) {
		t.Errorf("accepted_at = %v, want %v", resp1.AcceptedAt, submitTestTime)
	}

	seg, found, err := env.svc.store.segmentByID(env.db, env.svc.repoKey(), resp1.SegmentID)
	if err != nil || !found {
		t.Fatalf("loading segment after submit: found=%v err=%v", found, err)
	}
	if seg.Kind != "segment" || seg.State != "accepted" || seg.Repo != env.svc.repoKey() || seg.Target != "main" {
		t.Errorf("segment row = %+v", seg)
	}
	if seg.Branch != req1.Branch || seg.Base != req1.Base || seg.Head != req1.Head || seg.Tag != "issue-1" || seg.RequestedBy != "dev-a" {
		t.Errorf("segment fields = %+v", seg)
	}
	if !seg.AcceptedAt.Equal(submitTestTime) || seg.Ended != nil || seg.CheckPR != nil || seg.Why != "" {
		t.Errorf("segment lifecycle fields = %+v", seg)
	}
	target, found, err := env.svc.store.targetByKey(env.db, env.svc.repoKey(), "main")
	if err != nil || !found {
		t.Fatalf("loading target after submit: found=%v err=%v", found, err)
	}
	if target.NextBase != seg1 || target.TargetHead != base || target.LastCursor != resp1.Cursor {
		t.Errorf("target after submit = %+v", target)
	}
	if target.ObservedAt == nil || !target.ObservedAt.Equal(submitTestTime) {
		t.Errorf("observed_at = %v, want %v", target.ObservedAt, submitTestTime)
	}

	events := submitStoredEvents(t, env.db, env.svc.repoKey(), "main")
	if len(events) != 1 {
		t.Fatalf("stored events = %d, want 1", len(events))
	}
	event := events[0]
	if event.Type != "segment_accepted" || event.Target != "main" || event.Repo != env.svc.repoKey() || !event.At.UTC().Equal(submitTestTime) {
		t.Errorf("segment_accepted event row = %+v", event)
	}
	if event.ID != resp1.Cursor {
		t.Errorf("event id = %d, want response cursor %d", event.ID, resp1.Cursor)
	}
	payload := submitStoredPayload(t, event)
	if payload["target"] != "main" || payload["schema_version"] != float64(1) {
		t.Errorf("event payload identity = %v", payload)
	}
	if payload["segment_id"] != float64(resp1.SegmentID) || payload["kind"] != "segment" {
		t.Errorf("event payload segment = %v", payload)
	}
	if payload["branch"] != req1.Branch || payload["base"] != req1.Base || payload["head"] != req1.Head {
		t.Errorf("event payload commits = %v", payload)
	}
	if payload["tag"] != "issue-1" || payload["requested_by"] != "dev-a" {
		t.Errorf("event payload metadata = %v", payload)
	}
	if reason, ok := payload["reason"]; ok && reason != "" {
		t.Errorf("normal accepted payload unexpectedly has reason %v", reason)
	}
	if got := watcher.snapshot(); len(got) != 1 || got[0].ID != event.ID || got[0].Type != "segment_accepted" {
		t.Errorf("watcher events = %+v, want one segment_accepted", got)
	}

	replay, err := env.svc.Submit(context.Background(), req1)
	if err != nil {
		t.Fatalf("idempotent resubmit: %v", err)
	}
	if replay.SegmentID != resp1.SegmentID || replay.State != "accepted" || replay.Position != 1 || replay.Cursor != resp1.Cursor || len(replay.VoidedSegments) != 0 {
		t.Errorf("idempotent response = %+v, want segment %d accepted at position 1", replay, resp1.SegmentID)
	}
	if !replay.AcceptedAt.Equal(resp1.AcceptedAt) {
		t.Errorf("idempotent accepted_at = %v, want %v", replay.AcceptedAt, resp1.AcceptedAt)
	}
	if got := len(submitStoredEvents(t, env.db, env.svc.repoKey(), "main")); got != 1 {
		t.Errorf("events after idempotent resubmit = %d, want 1", got)
	}
	if got := len(watcher.snapshot()); got != 1 {
		t.Errorf("watcher events after idempotent resubmit = %d, want 1", got)
	}

	seg.State = "checking"
	if err = env.svc.store.updateSegment(env.db, seg); err != nil {
		t.Fatalf("updating segment state: %v", err)
	}
	replay, err = env.svc.Submit(context.Background(), req1)
	if err != nil {
		t.Fatalf("idempotent resubmit after state change: %v", err)
	}
	if replay.State != "checking" || replay.Position != 1 || replay.SegmentID != resp1.SegmentID || replay.Cursor != resp1.Cursor {
		t.Errorf("idempotent response with checking segment = %+v", replay)
	}
	if got := len(submitStoredEvents(t, env.db, env.svc.repoKey(), "main")); got != 1 {
		t.Errorf("events after checking replay = %d, want 1", got)
	}

	mismatch := req1
	mismatch.Mode = "urgent"
	mismatch.Reason = "urgent replay"
	mismatch.Base = base
	_, err = env.svc.Submit(context.Background(), mismatch)
	perr := submitCheckProblem(t, err, 409, "conflict")
	if got := submitExtInt64(t, perr.Extensions, "branch_in_flight"); got != resp1.SegmentID {
		t.Errorf("branch_in_flight = %d, want %d", got, resp1.SegmentID)
	}
	if got := submitExtString(t, perr.Extensions, "next_base"); got != seg1 {
		t.Errorf("urgent mode mismatch next_base = %q, want %q", got, seg1)
	}
	points := submitExtStrings(t, perr.Extensions, "insert_points")
	if len(points) != 2 || points[0] != base || points[1] != seg1 {
		t.Errorf("urgent mode mismatch insert_points = %v, want [%s %s]", points, base, seg1)
	}
	if got := len(submitStoredEvents(t, env.db, env.svc.repoKey(), "main")); got != 1 {
		t.Errorf("events after mode mismatch = %d, want 1", got)
	}

	req2 := SubmitRequest{
		Target:      "main",
		Branch:      "train/main/2",
		Head:        seg2,
		Base:        seg1,
		Tag:         "issue-2",
		RequestedBy: "dev-b",
	}
	resp2, err := env.svc.Submit(context.Background(), req2)
	if err != nil {
		t.Fatalf("submitting second segment: %v", err)
	}
	if resp2.SegmentID != 2 || resp2.State != "accepted" || resp2.Position != 2 || len(resp2.VoidedSegments) != 0 {
		t.Errorf("second response = %+v, want accepted id 2 position 2", resp2)
	}
	if resp2.Cursor <= resp1.Cursor {
		t.Errorf("second cursor = %d, want greater than %d", resp2.Cursor, resp1.Cursor)
	}
	target, found, err = env.svc.store.targetByKey(env.db, env.svc.repoKey(), "main")
	if err != nil || !found {
		t.Fatalf("reloading target: found=%v err=%v", found, err)
	}
	if target.NextBase != seg2 {
		t.Errorf("next_base after second segment = %q, want %q", target.NextBase, seg2)
	}

	movedHead := submitTestSHA('9')
	env.gh.setBranch("train/main/2", movedHead)
	moved := SubmitRequest{
		Target:      "main",
		Branch:      "train/main/2",
		Head:        movedHead,
		Base:        seg2,
		RequestedBy: "dev-c",
	}
	_, err = env.svc.Submit(context.Background(), moved)
	perr = submitCheckProblem(t, err, 409, "conflict")
	if got := submitExtInt64(t, perr.Extensions, "branch_in_flight"); got != resp2.SegmentID {
		t.Errorf("moved branch_in_flight = %d, want %d", got, resp2.SegmentID)
	}
	if _, ok := perr.Extensions["next_base"]; ok {
		t.Errorf("normal moved-branch conflict unexpectedly carries next_base: %v", perr.Extensions)
	}
	if got := len(submitStoredEvents(t, env.db, env.svc.repoKey(), "main")); got != 2 {
		t.Errorf("events after moved branch conflict = %d, want 2", got)
	}
	if got := submitTestCount(t, env.db, "train_segments"); got != 2 {
		t.Errorf("segments after moved branch conflict = %d, want 2", got)
	}
}

// TestSubmitCrossTargetBranchInFlight checks that an open branch in another target conflicts with branch_in_flight.
func TestSubmitCrossTargetBranchInFlight(t *testing.T) {
	base := submitTestSHA('1')
	seg1 := submitTestSHA('2')
	seg2 := submitTestSHA('3')
	seg3 := submitTestSHA('4')
	cfg := submitTestConfig()
	cfg.AllowedTargets = []string{"main", "main/sub"}
	env := newSubmitTestService(t, submitTestServiceOptions{cfg: cfg})
	env.gh.setBranch("main", base)
	env.gh.setBranch("main/sub", base)
	env.gh.setBranch("train/main/1", seg1)
	env.gh.setBranch("train/main/2", seg2)
	env.gh.setBranch("train/main/sub/cross", seg3)
	submitRegisterTarget(t, env, "main", base)
	submitRegisterTarget(t, env, "main/sub", base)

	if _, err := env.svc.Submit(context.Background(), SubmitRequest{
		Target: "main", Branch: "train/main/1", Head: seg1, Base: base, RequestedBy: "dev",
	}); err != nil {
		t.Fatalf("submitting first segment: %v", err)
	}
	if _, err := env.svc.Submit(context.Background(), SubmitRequest{
		Target: "main", Branch: "train/main/2", Head: seg2, Base: seg1, RequestedBy: "dev",
	}); err != nil {
		t.Fatalf("submitting second segment: %v", err)
	}
	resp, err := env.svc.Submit(context.Background(), SubmitRequest{
		Target: "main", Branch: "train/main/sub/cross", Head: seg3, Base: seg2, RequestedBy: "dev",
	})
	if err != nil {
		t.Fatalf("submitting cross-prefix branch: %v", err)
	}
	if resp.SegmentID != 3 || resp.Position != 3 {
		t.Fatalf("cross segment response = %+v, want id 3 position 3", resp)
	}
	beforeSub, found, err := env.svc.store.targetByKey(env.db, env.svc.repoKey(), "main/sub")
	if err != nil || !found {
		t.Fatalf("loading main/sub target: found=%v err=%v", found, err)
	}
	eventsBefore := len(submitStoredEvents(t, env.db, env.svc.repoKey(), "main/sub"))

	_, err = env.svc.Submit(context.Background(), SubmitRequest{
		Target: "main/sub", Branch: "train/main/sub/cross", Head: seg3, Base: base, RequestedBy: "dev",
	})
	perr := submitCheckProblem(t, err, 409, "conflict")
	if got := submitExtInt64(t, perr.Extensions, "branch_in_flight"); got != resp.SegmentID {
		t.Errorf("cross-target branch_in_flight = %d, want %d", got, resp.SegmentID)
	}
	if _, ok := perr.Extensions["next_base"]; ok {
		t.Errorf("normal cross-target conflict unexpectedly carries next_base: %v", perr.Extensions)
	}
	afterSub, found, err := env.svc.store.targetByKey(env.db, env.svc.repoKey(), "main/sub")
	if err != nil || !found {
		t.Fatalf("reloading main/sub target: found=%v err=%v", found, err)
	}
	if afterSub.NextBase != beforeSub.NextBase || afterSub.LastCursor != beforeSub.LastCursor {
		t.Errorf("main/sub target changed: before=%+v after=%+v", beforeSub, afterSub)
	}
	if got := len(submitStoredEvents(t, env.db, env.svc.repoKey(), "main/sub")); got != eventsBefore {
		t.Errorf("main/sub events changed = %d, want %d", got, eventsBefore)
	}
	if got := submitTestCount(t, env.db, "train_segments"); got != 3 {
		t.Errorf("segments = %d, want 3", got)
	}
}

// TestSubmitUrgentValidation checks urgent reason, pause and insert-point validation.
func TestSubmitUrgentValidation(t *testing.T) {
	base := submitTestSHA('1')
	seg1 := submitTestSHA('2')
	seg2 := submitTestSHA('3')
	urgentHead := submitTestSHA('4')

	t.Run("missing and oversized reason", func(t *testing.T) {
		env := newSubmitTestService(t, submitTestServiceOptions{})
		submitRegisterTarget(t, env, "main", base)
		env.gh.setBranch("train/main/urgent", urgentHead)
		before, _, _ := env.svc.store.targetByKey(env.db, env.svc.repoKey(), "main")
		baseReq := SubmitRequest{
			Target: "main", Branch: "train/main/urgent", Head: urgentHead, Base: base,
			RequestedBy: "dev", Mode: "urgent",
		}
		missing := baseReq
		missing.Reason = "   "
		_, err := env.svc.Submit(context.Background(), missing)
		submitCheckProblem(t, err, 400, "invalid-argument")
		tooLong := baseReq
		tooLong.Reason = strings.Repeat("r", 1025)
		_, err = env.svc.Submit(context.Background(), tooLong)
		submitCheckProblem(t, err, 400, "invalid-argument")
		after, _, _ := env.svc.store.targetByKey(env.db, env.svc.repoKey(), "main")
		if after.NextBase != before.NextBase || after.LastCursor != before.LastCursor {
			t.Errorf("target changed after reason validation: before=%+v after=%+v", before, after)
		}
		if got := submitTestCount(t, env.db, "train_segments"); got != 0 {
			t.Errorf("segments = %d, want 0", got)
		}
		if got := submitTestCount(t, env.db, "train_events"); got != 0 {
			t.Errorf("events = %d, want 0", got)
		}
	})

	t.Run("paused target rejects urgent", func(t *testing.T) {
		env := newSubmitTestService(t, submitTestServiceOptions{})
		submitRegisterTarget(t, env, "main", base)
		env.gh.setBranch("train/main/urgent", urgentHead)
		row, found, err := env.svc.store.targetByKey(env.db, env.svc.repoKey(), "main")
		if err != nil || !found {
			t.Fatalf("loading target: found=%v err=%v", found, err)
		}
		row.Paused = true
		row.PausedReason = "maintenance"
		if err = env.svc.store.updateTarget(env.db, row); err != nil {
			t.Fatalf("seeding paused target: %v", err)
		}
		_, err = env.svc.Submit(context.Background(), SubmitRequest{
			Target: "main", Branch: "train/main/urgent", Head: urgentHead, Base: base,
			RequestedBy: "dev", Mode: "urgent", Reason: "hotfix",
		})
		perr := submitCheckProblem(t, err, 409, "invalid-state")
		if len(perr.Extensions) != 0 {
			t.Errorf("urgent paused extensions = %v, want none", perr.Extensions)
		}
		if got := submitTestCount(t, env.db, "train_segments"); got != 0 {
			t.Errorf("segments = %d, want 0", got)
		}
		if got := submitTestCount(t, env.db, "train_events"); got != 0 {
			t.Errorf("events = %d, want 0", got)
		}
	})

	t.Run("non-insert point returns next_base and insert_points", func(t *testing.T) {
		env := newSubmitTestService(t, submitTestServiceOptions{})
		submitRegisterTarget(t, env, "main", base)
		env.gh.setBranch("train/main/1", seg1)
		env.gh.setBranch("train/main/urgent", urgentHead)
		if _, err := env.svc.Submit(context.Background(), SubmitRequest{
			Target: "main", Branch: "train/main/1", Head: seg1, Base: base, RequestedBy: "dev",
		}); err != nil {
			t.Fatalf("submitting first segment: %v", err)
		}
		badBase := submitTestSHA('8')
		_, err := env.svc.Submit(context.Background(), SubmitRequest{
			Target: "main", Branch: "train/main/urgent", Head: urgentHead, Base: badBase,
			RequestedBy: "dev", Mode: "urgent", Reason: "hotfix",
		})
		perr := submitCheckProblem(t, err, 409, "conflict")
		if perr.Title != "base is not an insert point" {
			t.Errorf("title = %q, want base is not an insert point", perr.Title)
		}
		if got := submitExtString(t, perr.Extensions, "next_base"); got != seg1 {
			t.Errorf("next_base = %q, want %q", got, seg1)
		}
		points := submitExtStrings(t, perr.Extensions, "insert_points")
		if len(points) != 2 || points[0] != base || points[1] != seg1 {
			t.Errorf("insert_points = %v, want [%s %s]", points, base, seg1)
		}
		if got := submitTestCount(t, env.db, "train_segments"); got != 1 {
			t.Errorf("segments = %d, want 1", got)
		}
		if got := len(submitStoredEvents(t, env.db, env.svc.repoKey(), "main")); got != 1 {
			t.Errorf("events = %d, want 1", got)
		}
	})

	t.Run("capacity conflict at tail", func(t *testing.T) {
		cfg := submitTestConfig()
		cfg.TrainCapacity = 2
		env := newSubmitTestService(t, submitTestServiceOptions{cfg: cfg})
		env.gh.setBranch("main", base)
		env.gh.setBranch("train/main/1", seg1)
		env.gh.setBranch("train/main/2", seg2)
		env.gh.setBranch("train/main/urgent", urgentHead)
		submitRegisterTarget(t, env, "main", base)
		for _, req := range []SubmitRequest{
			{Target: "main", Branch: "train/main/1", Head: seg1, Base: base, RequestedBy: "dev"},
			{Target: "main", Branch: "train/main/2", Head: seg2, Base: seg1, RequestedBy: "dev"},
		} {
			if _, err := env.svc.Submit(context.Background(), req); err != nil {
				t.Fatalf("seeding segment %s: %v", req.Branch, err)
			}
		}
		_, err := env.svc.Submit(context.Background(), SubmitRequest{
			Target: "main", Branch: "train/main/urgent", Head: urgentHead, Base: seg2,
			RequestedBy: "dev", Mode: "urgent", Reason: "hotfix",
		})
		perr := submitCheckProblem(t, err, 409, "conflict")
		if got := submitExtInt(t, perr.Extensions, "capacity"); got != 2 {
			t.Errorf("capacity = %d, want 2", got)
		}
		if got := submitExtString(t, perr.Extensions, "next_base"); got != seg2 {
			t.Errorf("tail conflict next_base = %q, want %q", got, seg2)
		}
		points := submitExtStrings(t, perr.Extensions, "insert_points")
		wantPoints := []string{base, seg1, seg2}
		if !submitStringsEqual(points, wantPoints) {
			t.Errorf("insert_points = %v, want %v", points, wantPoints)
		}
		if got := submitTestCount(t, env.db, "train_segments"); got != 2 {
			t.Errorf("segments after tail capacity conflict = %d, want 2", got)
		}
	})
}

// TestSubmitUrgentInsertReplacesOpenHead checks urgent insertion voids later segments, emits ordered events/actions and replays idempotently.
func TestSubmitUrgentInsertReplacesOpenHead(t *testing.T) {
	base := submitTestSHA('1')
	seg1 := submitTestSHA('2')
	seg2 := submitTestSHA('3')
	seg3 := submitTestSHA('4')
	urgentHead := submitTestSHA('5')
	env := newSubmitTestService(t, submitTestServiceOptions{})
	env.gh.setBranch("main", base)
	env.gh.setBranch("train/main/1", seg1)
	env.gh.setBranch("train/main/2", seg2)
	env.gh.setBranch("train/main/3", seg3)
	env.gh.setBranch("train/main/urgent", urgentHead)
	submitRegisterTarget(t, env, "main", base)
	actor, ok := env.svc.actorByTarget("main")
	if !ok {
		t.Fatal("registered target actor is missing")
	}

	var initial []SubmitResponse
	for _, req := range []SubmitRequest{
		{Target: "main", Branch: "train/main/1", Head: seg1, Base: base, RequestedBy: "dev"},
		{Target: "main", Branch: "train/main/2", Head: seg2, Base: seg1, RequestedBy: "dev"},
		{Target: "main", Branch: "train/main/3", Head: seg3, Base: seg2, RequestedBy: "dev"},
	} {
		resp, err := env.svc.Submit(context.Background(), req)
		if err != nil {
			t.Fatalf("seeding segment %s: %v", req.Branch, err)
		}
		initial = append(initial, resp)
	}
	beforeEvents := len(submitStoredEvents(t, env.db, env.svc.repoKey(), "main"))

	second, found, err := env.svc.store.segmentByID(env.db, env.svc.repoKey(), initial[1].SegmentID)
	if err != nil || !found {
		t.Fatalf("loading second segment: found=%v err=%v", found, err)
	}
	checkPR := 77
	second.CheckPR = &checkPR
	if err = env.svc.store.updateSegment(env.db, second); err != nil {
		t.Fatalf("setting check_pr on second segment: %v", err)
	}
	run := runRow{Repo: env.svc.repoKey(), SegmentID: second.ID, GitHubRunID: 901, RunAttempt: 1}
	if err = env.svc.store.insertRun(env.db, &run); err != nil {
		t.Fatalf("inserting run: %v", err)
	}

	hooks := &submitTestVoidHooks{}
	env.svc.voidSegmentHook = hooks
	env.svc.pendingActionHook = hooks
	watcher := &submitTestWatcher{}
	if _, ok := actor.subscribeWatch(context.Background(), watcher); !ok {
		t.Fatal("subscribeWatch returned false")
	}

	req := SubmitRequest{
		Target: "main", Branch: "train/main/urgent", Head: urgentHead, Base: seg1,
		Tag: "hotfix-1", RequestedBy: "alice", Mode: "urgent", Reason: "security fix must land first",
	}
	resp, err := env.svc.Submit(context.Background(), req)
	if err != nil {
		t.Fatalf("urgent submit: %v", err)
	}
	if resp.SegmentID != 4 || resp.State != "accepted" || resp.Position != 2 {
		t.Errorf("urgent response = %+v, want accepted id 4 position 2", resp)
	}
	if !submitInt64Equal(resp.VoidedSegments, []int64{second.ID, initial[2].SegmentID}) {
		t.Errorf("urgent voided_segments = %v, want [%d %d]", resp.VoidedSegments, second.ID, initial[2].SegmentID)
	}

	events := submitStoredEvents(t, env.db, env.svc.repoKey(), "main")
	if len(events) != beforeEvents+3 {
		t.Fatalf("events = %d, want %d", len(events), beforeEvents+3)
	}
	newEvents := events[beforeEvents:]
	if newEvents[0].Type != "segment_voided" || newEvents[1].Type != "segment_voided" || newEvents[2].Type != "segment_accepted" {
		t.Fatalf("new event types = [%s %s %s], want [segment_voided segment_voided segment_accepted]", newEvents[0].Type, newEvents[1].Type, newEvents[2].Type)
	}
	if newEvents[2].ID != resp.Cursor {
		t.Errorf("urgent accepted event id = %d, want response cursor %d", newEvents[2].ID, resp.Cursor)
	}
	for i, wantID := range []int64{second.ID, initial[2].SegmentID} {
		event := newEvents[i]
		payload := submitStoredPayload(t, event)
		if payload["segment_id"] != float64(wantID) {
			t.Errorf("voided event %d segment_id = %v, want %d", i, payload["segment_id"], wantID)
		}
		if payload["reason"] != "urgent_insert" || payload["reason_detail"] != req.Reason || payload["by"] != "alice" {
			t.Errorf("voided event %d fields = %v", i, payload)
		}
		if payload["next_base"] != urgentHead {
			t.Errorf("voided event %d next_base = %v, want %q", i, payload["next_base"], urgentHead)
		}
		if payload["target"] != "main" || payload["schema_version"] != float64(1) {
			t.Errorf("voided event %d identity = %v", i, payload)
		}
	}
	accepted := submitStoredPayload(t, newEvents[2])
	if accepted["kind"] != "urgent" || accepted["reason"] != req.Reason || accepted["tag"] != "hotfix-1" || accepted["requested_by"] != "alice" {
		t.Errorf("urgent accepted payload = %v", accepted)
	}
	if accepted["schema_version"] != float64(1) || accepted["target"] != "main" {
		t.Errorf("urgent accepted identity = %v", accepted)
	}
	if got := submitPayloadInt64Slice(t, accepted, "voided_segments"); !submitInt64Equal(got, []int64{second.ID, initial[2].SegmentID}) {
		t.Errorf("urgent accepted voided_segments = %v", got)
	}
	calls := hooks.snapshot()
	if len(calls) != 2 || calls[0].kind != "segments" || calls[1].kind != "actions" {
		t.Fatalf("void hook calls = %+v, want segments then actions", calls)
	}
	if calls[0].target != "main" || !submitInt64Equal(calls[0].segmentIDs, []int64{second.ID, initial[2].SegmentID}) {
		t.Errorf("segments hook call = %+v", calls[0])
	}
	if calls[1].target != "main" || len(calls[1].actionIDs) != 2 {
		t.Errorf("actions hook call = %+v", calls[1])
	}

	for _, wantID := range []int64{second.ID, initial[2].SegmentID} {
		seg, segFound, loadErr := env.svc.store.segmentByID(env.db, env.svc.repoKey(), wantID)
		if loadErr != nil || !segFound {
			t.Fatalf("loading voided segment %d: found=%v err=%v", wantID, segFound, loadErr)
		}
		if seg.State != "voided" || seg.Ended == nil || !seg.Ended.UTC().Equal(submitTestTime) {
			t.Errorf("voided segment %d row = %+v", wantID, seg)
		}
		if seg.Why != req.Reason {
			t.Errorf("voided segment %d why = %q, want %q", wantID, seg.Why, req.Reason)
		}
	}
	firstSeg, _, _ := env.svc.store.segmentByID(env.db, env.svc.repoKey(), initial[0].SegmentID)
	if firstSeg.State != "accepted" || firstSeg.Ended != nil {
		t.Errorf("first segment changed by urgent insert = %+v", firstSeg)
	}
	urgentSeg, found, err := env.svc.store.segmentByID(env.db, env.svc.repoKey(), resp.SegmentID)
	if err != nil || !found {
		t.Fatalf("loading urgent segment: found=%v err=%v", found, err)
	}
	if urgentSeg.Kind != "urgent" || urgentSeg.State != "accepted" || urgentSeg.Base != seg1 || urgentSeg.Head != urgentHead {
		t.Errorf("urgent segment row = %+v", urgentSeg)
	}
	if urgentSeg.Tag != "hotfix-1" || urgentSeg.RequestedBy != "alice" || !urgentSeg.AcceptedAt.Equal(submitTestTime) || urgentSeg.Ended != nil {
		t.Errorf("urgent segment metadata = %+v", urgentSeg)
	}
	target, _, _ := env.svc.store.targetByKey(env.db, env.svc.repoKey(), "main")
	if target.NextBase != urgentHead {
		t.Errorf("target next_base = %q, want %q", target.NextBase, urgentHead)
	}

	actions := submitStoredActions(t, env.db, env.svc.repoKey())
	if len(actions) != 2 {
		t.Fatalf("actions = %+v, want close_check_request and cancel_run", actions)
	}
	var closeIntent map[string]any
	if err = json.Unmarshal([]byte(actions[0].Intent), &closeIntent); err != nil {
		t.Fatalf("decoding close intent: %v", err)
	}
	if actions[0].Kind != actionKindCloseCheckRequest || actions[0].Status != string(actionPending) ||
		closeIntent["number"] != float64(checkPR) || closeIntent["branch"] != "train/main/2" || closeIntent["head"] != seg2 {
		t.Errorf("close action = %+v intent=%v", actions[0], closeIntent)
	}
	var cancelIntent cancelRunIntent
	if err = json.Unmarshal([]byte(actions[1].Intent), &cancelIntent); err != nil {
		t.Fatalf("decoding cancel intent: %v", err)
	}
	if actions[1].Kind != actionKindCancelRun || actions[1].Status != string(actionPending) ||
		cancelIntent.RunID != 901 || cancelIntent.SegmentID != second.ID {
		t.Errorf("cancel action = %+v intent=%+v", actions[1], cancelIntent)
	}

	delivered := watcher.snapshot()
	if len(delivered) != 3 || delivered[0].Type != "segment_voided" || delivered[1].Type != "segment_voided" || delivered[2].Type != "segment_accepted" {
		t.Errorf("watcher delivered = %+v, want two segment_voided then segment_accepted", delivered)
	}

	replay, err := env.svc.Submit(context.Background(), req)
	if err != nil {
		t.Fatalf("urgent idempotent replay: %v", err)
	}
	if replay.SegmentID != resp.SegmentID || replay.State != "accepted" || replay.Position != 2 || replay.Cursor != resp.Cursor || len(replay.VoidedSegments) != 0 {
		t.Errorf("urgent replay response = %+v, want id %d position 2 cursor %d", replay, resp.SegmentID, resp.Cursor)
	}
	if got := len(submitStoredEvents(t, env.db, env.svc.repoKey(), "main")); got != len(events) {
		t.Errorf("events after urgent replay = %d, want %d", got, len(events))
	}
	if got := submitTestCount(t, env.db, "train_actions"); got != 2 {
		t.Errorf("actions after urgent replay = %d, want 2", got)
	}
	if got := len(watcher.snapshot()); got != 3 {
		t.Errorf("watcher events after urgent replay = %d, want 3", got)
	}
}

func submitStoredActions(t *testing.T, db *gorm.DB, repo string) []actionRow {
	t.Helper()
	var rows []actionRow
	if err := db.Table("train_actions").Where("repo = ?", repo).Order("id ASC").Find(&rows).Error; err != nil {
		t.Fatalf("loading actions: %v", err)
	}
	return rows
}

// TestSubmitUrgentAtTailPreservesBrokenTarget checks urgent tail insertion accepts with empty voided segments and preserves breakage.
func TestSubmitUrgentAtTailPreservesBrokenTarget(t *testing.T) {
	base := submitTestSHA('1')
	seg1 := submitTestSHA('2')
	tailHead := submitTestSHA('3')
	env := newSubmitTestService(t, submitTestServiceOptions{})
	env.gh.setBranch("main", base)
	env.gh.setBranch("train/main/1", seg1)
	env.gh.setBranch("train/main/tail", tailHead)
	submitRegisterTarget(t, env, "main", base)
	if _, err := env.svc.Submit(context.Background(), SubmitRequest{
		Target: "main", Branch: "train/main/1", Head: seg1, Base: base, RequestedBy: "dev",
	}); err != nil {
		t.Fatalf("submitting first segment: %v", err)
	}
	row, found, err := env.svc.store.targetByKey(env.db, env.svc.repoKey(), "main")
	if err != nil || !found {
		t.Fatalf("loading target: found=%v err=%v", found, err)
	}
	brokenAt := submitTestTime.Add(-time.Minute)
	row.BrokenAt = &brokenAt
	row.BrokenHead = base
	row.BrokenDetail = "target checks failed"
	if err = env.svc.store.updateTarget(env.db, row); err != nil {
		t.Fatalf("seeding broken target: %v", err)
	}
	reason := strings.Repeat("r", 1024)
	resp, err := env.svc.Submit(context.Background(), SubmitRequest{
		Target: "main", Branch: "train/main/tail", Head: tailHead, Base: seg1,
		Tag: "broken-fix", RequestedBy: "alice", Mode: "urgent", Reason: reason,
	})
	if err != nil {
		t.Fatalf("urgent submit on broken target: %v", err)
	}
	if resp.SegmentID != 2 || resp.State != "accepted" || resp.Position != 2 || len(resp.VoidedSegments) != 0 {
		t.Errorf("tail urgent response = %+v, want accepted id 2 position 2 with empty voided", resp)
	}
	if resp.VoidedSegments == nil {
		t.Errorf("voided_segments is nil, want empty array")
	}
	events := submitStoredEvents(t, env.db, env.svc.repoKey(), "main")
	if len(events) != 2 || events[1].Type != "segment_accepted" {
		t.Fatalf("events = %+v, want two segment_accepted events", events)
	}
	payload := submitStoredPayload(t, events[1])
	if payload["kind"] != "urgent" || payload["reason"] != reason || payload["tag"] != "broken-fix" || payload["requested_by"] != "alice" {
		t.Errorf("tail urgent payload = %v", payload)
	}
	if got := submitPayloadInt64Slice(t, payload, "voided_segments"); len(got) != 0 {
		t.Errorf("tail urgent voided_segments = %v, want empty array", got)
	}
	firstSeg, _, _ := env.svc.store.segmentByID(env.db, env.svc.repoKey(), 1)
	if firstSeg.State != "accepted" || firstSeg.Ended != nil {
		t.Errorf("first segment changed by tail urgent insert = %+v", firstSeg)
	}
	target, _, _ := env.svc.store.targetByKey(env.db, env.svc.repoKey(), "main")
	if target.NextBase != tailHead {
		t.Errorf("next_base = %q, want %q", target.NextBase, tailHead)
	}
	if target.BrokenAt == nil || target.BrokenHead != base || target.BrokenDetail != "target checks failed" {
		t.Errorf("urgent submit cleared target breakage fields: %+v", target)
	}
}

// TestSubmitUrgentHookErrorsDoNotRollback checks post-commit hook failures do not undo the committed urgent insert.
func TestSubmitUrgentHookErrorsDoNotRollback(t *testing.T) {
	base := submitTestSHA('1')
	seg1 := submitTestSHA('2')
	seg2 := submitTestSHA('3')
	urgentHead := submitTestSHA('4')
	env := newSubmitTestService(t, submitTestServiceOptions{})
	env.gh.setBranch("main", base)
	env.gh.setBranch("train/main/1", seg1)
	env.gh.setBranch("train/main/2", seg2)
	env.gh.setBranch("train/main/urgent", urgentHead)
	submitRegisterTarget(t, env, "main", base)
	for _, req := range []SubmitRequest{
		{Target: "main", Branch: "train/main/1", Head: seg1, Base: base, RequestedBy: "dev"},
		{Target: "main", Branch: "train/main/2", Head: seg2, Base: seg1, RequestedBy: "dev"},
	} {
		if _, err := env.svc.Submit(context.Background(), req); err != nil {
			t.Fatalf("seeding %s: %v", req.Branch, err)
		}
	}
	second, found, err := env.svc.store.segmentByID(env.db, env.svc.repoKey(), 2)
	if err != nil || !found {
		t.Fatalf("loading second segment: found=%v err=%v", found, err)
	}
	checkPR := 78
	second.CheckPR = &checkPR
	if err = env.svc.store.updateSegment(env.db, second); err != nil {
		t.Fatalf("setting check_pr: %v", err)
	}
	run := runRow{Repo: env.svc.repoKey(), SegmentID: second.ID, GitHubRunID: 932, RunAttempt: 1}
	if err = env.svc.store.insertRun(env.db, &run); err != nil {
		t.Fatalf("inserting run: %v", err)
	}
	hooks := &submitTestVoidHooks{
		segmentErr: errors.New("segment hook failed"),
		actionErr:  errors.New("action hook failed"),
	}
	env.svc.voidSegmentHook = hooks
	env.svc.pendingActionHook = hooks
	resp, err := env.svc.Submit(context.Background(), SubmitRequest{
		Target: "main", Branch: "train/main/urgent", Head: urgentHead, Base: seg1,
		Mode: "urgent", Reason: "urgent fix", RequestedBy: "alice",
	})
	if err != nil {
		t.Fatalf("urgent submit returned error after hook failure: %v", err)
	}
	if resp.SegmentID != 3 || resp.Position != 2 || !submitInt64Equal(resp.VoidedSegments, []int64{2}) {
		t.Errorf("urgent response = %+v, want id 3 position 2 voiding [2]", resp)
	}
	seg, found, err := env.svc.store.segmentByID(env.db, env.svc.repoKey(), 2)
	if err != nil || !found || seg.State != "voided" || seg.Ended == nil {
		t.Errorf("committed voided segment = %+v found=%v err=%v", seg, found, err)
	}
	if events := submitStoredEvents(t, env.db, env.svc.repoKey(), "main"); len(events) != 4 || events[2].Type != "segment_voided" || events[3].Type != "segment_accepted" {
		t.Errorf("committed events = %+v, want seeded accepts followed by segment_voided then segment_accepted", events)
	}
	calls := hooks.snapshot()
	if len(calls) != 2 || calls[0].kind != "segments" || calls[1].kind != "actions" {
		t.Errorf("hook calls = %+v, want both segments and actions", calls)
	}
}

// TestSubmitValidateSegmentLinearStates maps External.ValidateSegmentLinear outcomes and errors to exact problems.
func TestSubmitValidateSegmentLinearStates(t *testing.T) {
	base := submitTestSHA('1')
	head := submitTestSHA('2')
	request := func(urgent bool) SubmitRequest {
		req := SubmitRequest{
			Target: "main", Branch: "train/main/seg", Head: head, Base: base, RequestedBy: "dev",
		}
		if urgent {
			req.Mode = "urgent"
			req.Reason = "hotfix"
		}
		return req
	}
	setup := func(t *testing.T, fn func(context.Context, external.ProjectID, string, string) (external.LinearState, error)) *submitTestEnv {
		t.Helper()
		ext := &submitTestExternal{validateFn: fn}
		env := newSubmitTestService(t, submitTestServiceOptions{ext: ext})
		env.gh.setBranch("main", base)
		env.gh.setBranch("train/main/seg", head)
		submitRegisterTarget(t, env, "main", base)
		return env
	}

	t.Run("linear accepted calls external with project base head", func(t *testing.T) {
		env := setup(t, func(context.Context, external.ProjectID, string, string) (external.LinearState, error) {
			return external.LinearOK, nil
		})
		resp, err := env.svc.Submit(context.Background(), request(false))
		if err != nil {
			t.Fatalf("Submit: %v", err)
		}
		if resp.State != "accepted" || resp.SegmentID == 0 {
			t.Errorf("response = %+v, want accepted segment", resp)
		}
		records := env.ext.records()
		if len(records) != 1 || records[0].ID != env.project.ID || records[0].Base != base || records[0].Head != head {
			t.Errorf("ValidateSegmentLinear calls = %+v, want project %d base %s head %s", records, env.project.ID, base, head)
		}
		if got := env.ext.tokenCount(); got != 0 {
			t.Errorf("Token calls = %d, want 0", got)
		}
	})

	t.Run("identical base and head accepted", func(t *testing.T) {
		env := setup(t, func(context.Context, external.ProjectID, string, string) (external.LinearState, error) {
			return external.LinearOK, nil
		})
		env.gh.setBranch("train/main/seg", base)
		resp, err := env.svc.Submit(context.Background(), SubmitRequest{
			Target: "main", Branch: "train/main/seg", Head: base, Base: base, RequestedBy: "dev",
		})
		if err != nil {
			t.Fatalf("Submit with identical base and head: %v", err)
		}
		if resp.State != "accepted" || resp.SegmentID == 0 {
			t.Errorf("response = %+v, want accepted segment", resp)
		}
	})

	t.Run("not descendant", func(t *testing.T) {
		env := setup(t, func(context.Context, external.ProjectID, string, string) (external.LinearState, error) {
			return external.LinearNotDescendant, nil
		})
		_, err := env.svc.Submit(context.Background(), request(false))
		perr := submitCheckProblem(t, err, 409, "conflict")
		if perr.Title != "head is not a linear descendant of base" || perr.Detail != "base must be an ancestor of head" {
			t.Errorf("problem = %q/%q", perr.Title, perr.Detail)
		}
		if len(perr.Extensions) != 0 {
			t.Errorf("normal not-descendant extensions = %v, want none", perr.Extensions)
		}
		if got := submitTestCount(t, env.db, "train_segments"); got != 0 {
			t.Errorf("segments = %d, want 0", got)
		}
		if got := submitTestCount(t, env.db, "train_events"); got != 0 {
			t.Errorf("events = %d, want 0", got)
		}
	})

	t.Run("not descendant urgent extensions", func(t *testing.T) {
		env := setup(t, func(context.Context, external.ProjectID, string, string) (external.LinearState, error) {
			return external.LinearNotDescendant, nil
		})
		_, err := env.svc.Submit(context.Background(), request(true))
		perr := submitCheckProblem(t, err, 409, "conflict")
		if got := submitExtString(t, perr.Extensions, "next_base"); got != base {
			t.Errorf("next_base = %q, want %q", got, base)
		}
		if points := submitExtStrings(t, perr.Extensions, "insert_points"); !submitStringsEqual(points, []string{base}) {
			t.Errorf("insert_points = %v, want [%s]", points, base)
		}
	})

	t.Run("merge commit", func(t *testing.T) {
		env := setup(t, func(context.Context, external.ProjectID, string, string) (external.LinearState, error) {
			return external.LinearMergeCommit, nil
		})
		_, err := env.svc.Submit(context.Background(), request(false))
		perr := submitCheckProblem(t, err, 409, "conflict")
		if perr.Title != "history contains a merge commit" || perr.Detail != "base..head must not contain merge commits" {
			t.Errorf("problem = %q/%q", perr.Title, perr.Detail)
		}
		if len(perr.Extensions) != 0 {
			t.Errorf("normal merge-commit extensions = %v, want none", perr.Extensions)
		}
		if got := submitTestCount(t, env.db, "train_segments"); got != 0 {
			t.Errorf("segments = %d, want 0", got)
		}
	})

	t.Run("merge commit urgent extensions", func(t *testing.T) {
		env := setup(t, func(context.Context, external.ProjectID, string, string) (external.LinearState, error) {
			return external.LinearMergeCommit, nil
		})
		_, err := env.svc.Submit(context.Background(), request(true))
		perr := submitCheckProblem(t, err, 409, "conflict")
		if got := submitExtString(t, perr.Extensions, "next_base"); got != base {
			t.Errorf("next_base = %q, want %q", got, base)
		}
		if points := submitExtStrings(t, perr.Extensions, "insert_points"); !submitStringsEqual(points, []string{base}) {
			t.Errorf("insert_points = %v, want [%s]", points, base)
		}
	})

	t.Run("external unavailable maps to github-error", func(t *testing.T) {
		env := setup(t, func(context.Context, external.ProjectID, string, string) (external.LinearState, error) {
			return "", apperr.New(apperr.ExternalUnavailable, "registered clone is missing")
		})
		_, err := env.svc.Submit(context.Background(), request(false))
		perr := submitCheckProblem(t, err, http.StatusBadGateway, "github-error")
		if perr.Title != "linear validation failed" || perr.Detail != "could not validate linear history" {
			t.Errorf("problem = %q/%q", perr.Title, perr.Detail)
		}
		if len(perr.Extensions) != 0 {
			t.Errorf("extensions = %v, want none", perr.Extensions)
		}
		if got := submitTestCount(t, env.db, "train_segments"); got != 0 {
			t.Errorf("segments = %d, want 0", got)
		}
		if got := submitTestCount(t, env.db, "train_events"); got != 0 {
			t.Errorf("events = %d, want 0", got)
		}
		var warned bool
		for _, record := range env.logs.snapshot() {
			if record.level == slog.LevelWarn && record.msg == "train linear validation failed" && record.attrs["target"] == "main" {
				warned = true
			}
		}
		if !warned {
			t.Errorf("logs = %+v, want warning train linear validation failed", env.logs.snapshot())
		}
	})

	t.Run("empty state maps to github-error", func(t *testing.T) {
		env := setup(t, func(context.Context, external.ProjectID, string, string) (external.LinearState, error) {
			return "", nil
		})
		_, err := env.svc.Submit(context.Background(), request(true))
		perr := submitCheckProblem(t, err, http.StatusBadGateway, "github-error")
		if perr.Title != "linear validation failed" || perr.Detail != "could not validate linear history" {
			t.Errorf("problem = %q/%q", perr.Title, perr.Detail)
		}
		if len(perr.Extensions) != 0 {
			t.Errorf("urgent empty state extensions = %v, want none", perr.Extensions)
		}
		if got := submitTestCount(t, env.db, "train_segments"); got != 0 {
			t.Errorf("segments = %d, want 0", got)
		}
	})

	t.Run("canceled validation maps to base 500", func(t *testing.T) {
		env := setup(t, func(context.Context, external.ProjectID, string, string) (external.LinearState, error) {
			return "", context.Canceled
		})
		_, err := env.svc.Submit(context.Background(), request(false))
		submitCheckBaseProblem(t, err)
	})

	t.Run("nil external maps to github-error", func(t *testing.T) {
		env := newSubmitTestService(t, submitTestServiceOptions{nilExternal: true})
		env.gh.setBranch("main", base)
		env.gh.setBranch("train/main/seg", head)
		submitRegisterTarget(t, env, "main", base)
		_, err := env.svc.Submit(context.Background(), request(false))
		perr := submitCheckProblem(t, err, http.StatusBadGateway, "github-error")
		if perr.Title != "linear validation failed" || perr.Detail != "could not validate linear history" {
			t.Errorf("problem = %q/%q", perr.Title, perr.Detail)
		}
		if got := submitTestCount(t, env.db, "train_segments"); got != 0 {
			t.Errorf("segments = %d, want 0", got)
		}
	})
}

// TestSubmitTimeoutExceeded checks a submission whose time limit expires returns the unified timeout problem.
func TestSubmitTimeoutExceeded(t *testing.T) {
	const wantDetail = "the submission did not finish within 60 seconds; the segment was not accepted. Repeat the same request."

	t.Run("github read timeout", func(t *testing.T) {
		base := submitTestSHA('1')
		head := submitTestSHA('2')
		env := newSubmitTestService(t, submitTestServiceOptions{})
		env.gh.setBranch("main", base)
		submitRegisterTarget(t, env, "main", base)
		env.svc.submitTimeout = 30 * time.Millisecond
		env.gh.setBranchHook(func(ctx context.Context, branch string) (string, error, bool) {
			if branch != "train/main/seg" {
				return "", nil, false
			}
			<-ctx.Done()
			return "", ctx.Err(), true
		})
		_, err := env.svc.Submit(context.Background(), SubmitRequest{
			Target: "main", Branch: "train/main/seg", Head: head, Base: base, RequestedBy: "dev",
		})
		perr := submitCheckProblem(t, err, http.StatusBadGateway, "github-error")
		if perr.Title != "submission timed out" || perr.Detail != wantDetail || len(perr.Extensions) != 0 {
			t.Errorf("problem = %+v, want submission timed out", perr)
		}
		if got := submitTestCount(t, env.db, "train_segments"); got != 0 {
			t.Errorf("segments = %d, want 0", got)
		}
		if got := submitTestCount(t, env.db, "train_events"); got != 0 {
			t.Errorf("events = %d, want 0", got)
		}
		var timedOut bool
		for _, record := range env.logs.snapshot() {
			if record.msg == "train submission timed out" && record.level == slog.LevelError {
				timedOut = true
			}
		}
		if !timedOut {
			t.Errorf("logs = %+v, want timeout error log", env.logs.snapshot())
		}
	})

	t.Run("linear validation timeout", func(t *testing.T) {
		base := submitTestSHA('1')
		head := submitTestSHA('2')
		ext := &submitTestExternal{
			validateFn: func(ctx context.Context, _ external.ProjectID, _, _ string) (external.LinearState, error) {
				<-ctx.Done()
				return "", ctx.Err()
			},
		}
		env := newSubmitTestService(t, submitTestServiceOptions{ext: ext})
		env.gh.setBranch("main", base)
		env.gh.setBranch("train/main/seg", head)
		submitRegisterTarget(t, env, "main", base)
		env.svc.submitTimeout = 30 * time.Millisecond
		_, err := env.svc.Submit(context.Background(), SubmitRequest{
			Target: "main", Branch: "train/main/seg", Head: head, Base: base, RequestedBy: "dev",
		})
		perr := submitCheckProblem(t, err, http.StatusBadGateway, "github-error")
		if perr.Title != "submission timed out" || perr.Detail != wantDetail || len(perr.Extensions) != 0 {
			t.Errorf("problem = %+v, want submission timed out", perr)
		}
		if got := submitTestCount(t, env.db, "train_segments"); got != 0 {
			t.Errorf("segments = %d, want 0", got)
		}
	})
}

// TestSubmitProjectIsolationAndIdempotency checks two projects sharing one DB keep rows and idempotency separate.
func TestSubmitProjectIsolationAndIdempotency(t *testing.T) {
	base := submitTestSHA('1')
	seg1 := submitTestSHA('2')
	urgentHead := submitTestSHA('3')
	db := newStoreTestDB(t)
	gh := newSubmitTestGitHub(map[string]string{
		"main":              base,
		"train/main/1":      seg1,
		"train/main/urgent": urgentHead,
	})
	envA := newSubmitTestService(t, submitTestServiceOptions{
		project: external.Project{ID: 7, Name: "acme/app", Target: "main"},
		db:      db,
		gh:      gh,
	})
	envB := newSubmitTestService(t, submitTestServiceOptions{
		project: external.Project{ID: 8, Name: "acme/app", Target: "main"},
		db:      db,
		gh:      gh,
	})
	submitRegisterTarget(t, envA, "main", base)
	submitRegisterTarget(t, envB, "main", base)

	req := SubmitRequest{
		Target: "main", Branch: "train/main/1", Head: seg1, Base: base,
		Tag: "shared", RequestedBy: "dev",
	}
	respA, err := envA.svc.Submit(context.Background(), req)
	if err != nil {
		t.Fatalf("project A submit: %v", err)
	}
	respB, err := envB.svc.Submit(context.Background(), req)
	if err != nil {
		t.Fatalf("project B submit after project A: %v", err)
	}
	if respA.SegmentID == respB.SegmentID {
		t.Fatalf("segment ids collided across projects: %d", respA.SegmentID)
	}
	for _, tc := range []struct {
		env  *submitTestEnv
		resp SubmitResponse
		repo string
	}{
		{envA, respA, envA.svc.repoKey()},
		{envB, respB, envB.svc.repoKey()},
	} {
		if got := submitCountRows(t, db, "train_segments", "repo = ? AND id = ?", tc.repo, tc.resp.SegmentID); got != 1 {
			t.Errorf("%s segment row count = %d, want 1", tc.repo, got)
		}
		if got := submitCountRows(t, db, "train_events", "repo = ? AND target = ?", tc.repo, "main"); got != 1 {
			t.Errorf("%s event rows = %d, want 1", tc.repo, got)
		}
		if got := submitCountRows(t, db, "train_targets", "repo = ? AND target = ?", tc.repo, "main"); got != 1 {
			t.Errorf("%s target rows = %d, want 1", tc.repo, got)
		}
		replay, err := tc.env.svc.Submit(context.Background(), req)
		if err != nil {
			t.Fatalf("%s replay: %v", tc.repo, err)
		}
		if replay.SegmentID != tc.resp.SegmentID || replay.State != "accepted" {
			t.Errorf("%s replay = %+v, want own segment %d", tc.repo, replay, tc.resp.SegmentID)
		}
		if got := submitCountRows(t, db, "train_segments", "repo = ?", tc.repo); got != 1 {
			t.Errorf("%s segments = %d, want 1", tc.repo, got)
		}
		if got := submitCountRows(t, db, "train_events", "repo = ?", tc.repo); got != 1 {
			t.Errorf("%s events = %d, want 1", tc.repo, got)
		}
	}

	urgentReq := SubmitRequest{
		Target: "main", Branch: "train/main/urgent", Head: urgentHead, Base: base,
		Mode: "urgent", Reason: "urgent A only", RequestedBy: "alice",
	}
	if _, err := envA.svc.Submit(context.Background(), urgentReq); err != nil {
		t.Fatalf("project A urgent submit: %v", err)
	}
	segA, _, _ := envA.svc.store.segmentByID(db, envA.svc.repoKey(), respA.SegmentID)
	if segA.State != "voided" {
		t.Errorf("project A segment state = %q, want voided", segA.State)
	}
	segB, _, _ := envB.svc.store.segmentByID(db, envB.svc.repoKey(), respB.SegmentID)
	if segB.State != "accepted" || segB.Ended != nil {
		t.Errorf("project B segment changed by project A urgent insert: %+v", segB)
	}
	if got := submitCountRows(t, db, "train_events", "repo = ?", envB.svc.repoKey()); got != 1 {
		t.Errorf("project B events after project A urgent insert = %d, want 1", got)
	}
	if got := submitCountRows(t, db, "train_actions", "repo = ?", envA.svc.repoKey()); got != 0 {
		t.Errorf("project A actions without checks or runs = %d, want 0", got)
	}
}

// TestSubmitDecisionTable checks submit decision outcomes for normal and urgent modes.
func TestSubmitDecisionTable(t *testing.T) {
	sha := submitTestSHA
	base := sha('1')
	head1 := sha('2')
	head2 := sha('3')
	head3 := sha('4')
	other := sha('9')

	target := targetRow{
		Repo:           "project:7",
		Target:         "main",
		TargetHead:     base,
		NextBase:       base,
		LastLandedHead: base,
		Updated:        submitTestTime,
	}
	seg1 := segmentRow{
		ID: 11, Repo: "project:7", Target: "main", Branch: "train/main/1", Kind: "segment",
		Base: base, Head: head1, State: "accepted", AcceptedAt: submitTestTime,
	}
	seg2 := segmentRow{
		ID: 12, Repo: "project:7", Target: "main", Branch: "train/main/2", Kind: "segment",
		Base: head1, Head: head2, State: "accepted", AcceptedAt: submitTestTime,
	}
	seg3 := segmentRow{
		ID: 13, Repo: "project:7", Target: "main", Branch: "train/main/3", Kind: "segment",
		Base: head2, Head: head3, State: "accepted", AcceptedAt: submitTestTime,
	}
	open12 := []segmentRow{seg1, seg2}
	open123 := []segmentRow{seg1, seg2, seg3}
	brokenTarget := target
	brokenTarget.BrokenAt = submitTestTimePtr(submitTestTime)
	brokenTarget.BrokenHead = base
	pausedTarget := target
	pausedTarget.Paused = true
	pausedTarget.PausedSince = submitTestTimePtr(submitTestTime)
	brokenPausedTarget := brokenTarget
	brokenPausedTarget.Paused = true

	normalReq := func(baseRef, head string) SubmitRequest {
		return SubmitRequest{
			Target: "main", Branch: "train/main/new", Head: head, Base: baseRef,
			RequestedBy: "dev", Mode: submitModeNormal,
		}
	}
	urgentReq := func(baseRef, head, reason string) SubmitRequest {
		return SubmitRequest{
			Target: "main", Branch: "train/main/urgent", Head: head, Base: baseRef,
			RequestedBy: "dev", Mode: submitModeUrgent, Reason: reason,
		}
	}
	sameBranchSegment := func(seg segmentRow) *segmentRow { return &seg }
	urgentSeg := seg1
	urgentSeg.Kind = "urgent"
	sameTargetDifferentMode := seg1
	sameTargetDifferentMode.Kind = "urgent"
	otherTargetBranch := seg1
	otherTargetBranch.Target = "other"
	sameTargetDifferentHead := seg1
	sameTargetDifferentHead.Head = head2
	otherTargetUrgent := seg1
	otherTargetUrgent.Target = "other"

	type testCase struct {
		name           string
		target         targetRow
		open           []segmentRow
		sameBranch     *segmentRow
		undecided      *segmentRow
		req            SubmitRequest
		mode           string
		capacity       int
		wantReplayID   int64
		wantVoidFromID int64
		wantStatus     int
		wantCode       string
		wantTitle      string
		wantDetail     string
		wantExt        apperr.Extensions
		wantUnknownID  int64
	}

	cases := []testCase{
		{
			name:         "normal replay",
			target:       target,
			sameBranch:   sameBranchSegment(seg1),
			req:          SubmitRequest{Target: "main", Branch: seg1.Branch, Head: head1, Base: other, RequestedBy: "dev", Mode: submitModeNormal},
			mode:         submitModeNormal,
			capacity:     4,
			wantReplayID: seg1.ID,
		},
		{
			name:         "urgent replay precedes reason validation",
			target:       target,
			sameBranch:   sameBranchSegment(urgentSeg),
			req:          SubmitRequest{Target: "main", Branch: seg1.Branch, Head: head1, Base: base, RequestedBy: "dev", Mode: submitModeUrgent},
			mode:         submitModeUrgent,
			capacity:     4,
			wantReplayID: seg1.ID,
		},
		{
			name:       "same branch in same target with a different mode",
			target:     target,
			open:       []segmentRow{sameTargetDifferentMode},
			sameBranch: sameBranchSegment(sameTargetDifferentMode),
			req:        SubmitRequest{Target: "main", Branch: seg1.Branch, Head: head1, Base: other, RequestedBy: "dev", Mode: submitModeNormal},
			mode:       submitModeNormal,
			capacity:   4,
			wantStatus: 409,
			wantCode:   "conflict",
			wantTitle:  "branch is already in flight",
			wantDetail: "branch already has an open segment with a different mode",
			wantExt:    apperr.Extensions{"branch_in_flight": seg1.ID},
		},
		{
			name:       "same branch in same target with a different head precedes stale base",
			target:     pausedTarget,
			open:       []segmentRow{sameTargetDifferentHead},
			sameBranch: sameBranchSegment(sameTargetDifferentHead),
			req:        SubmitRequest{Target: "main", Branch: seg1.Branch, Head: head1, Base: other, RequestedBy: "dev", Mode: submitModeNormal},
			mode:       submitModeNormal,
			capacity:   4,
			wantStatus: 409,
			wantCode:   "conflict",
			wantTitle:  "branch is already in flight",
			wantDetail: "branch already has an open segment",
			wantExt:    apperr.Extensions{"branch_in_flight": sameTargetDifferentHead.ID},
		},
		{
			name:       "same branch in another target normal",
			target:     target,
			sameBranch: sameBranchSegment(otherTargetBranch),
			req:        SubmitRequest{Target: "main", Branch: seg1.Branch, Head: head1, Base: other, RequestedBy: "dev", Mode: submitModeNormal},
			mode:       submitModeNormal,
			capacity:   4,
			wantStatus: 409,
			wantCode:   "conflict",
			wantTitle:  "branch is already in flight",
			wantDetail: "branch already has an open segment",
			wantExt:    apperr.Extensions{"branch_in_flight": otherTargetBranch.ID},
		},
		{
			name:       "same branch in another target urgent carries extensions from passed target and open segments",
			target:     target,
			open:       []segmentRow{seg1, seg2},
			sameBranch: sameBranchSegment(otherTargetUrgent),
			req:        urgentReq(head1, head1, ""),
			mode:       submitModeUrgent,
			capacity:   4,
			wantStatus: 409,
			wantCode:   "conflict",
			wantTitle:  "branch is already in flight",
			wantDetail: "branch already has an open segment",
			wantExt: apperr.Extensions{
				"next_base":        head2,
				"insert_points":    []string{base, head1, head2},
				"branch_in_flight": otherTargetUrgent.ID,
			},
		},
		{
			name:       "normal base is stale",
			target:     target,
			open:       []segmentRow{seg1},
			req:        normalReq(other, head2),
			mode:       submitModeNormal,
			capacity:   4,
			wantStatus: 409,
			wantCode:   "conflict",
			wantTitle:  "base is stale",
			wantDetail: "base must equal next_base",
			wantExt: apperr.Extensions{
				"next_base":           head1,
				"current_target_head": base,
			},
		},
		{
			name:       "normal broken target",
			target:     brokenTarget,
			req:        normalReq(base, head1),
			mode:       submitModeNormal,
			capacity:   4,
			wantStatus: 409,
			wantCode:   "invalid-state",
			wantTitle:  "target is broken",
			wantDetail: "target is broken and does not accept normal submissions",
		},
		{
			name:       "normal broken precedes paused",
			target:     brokenPausedTarget,
			req:        normalReq(base, head1),
			mode:       submitModeNormal,
			capacity:   4,
			wantStatus: 409,
			wantCode:   "invalid-state",
			wantTitle:  "target is broken",
			wantDetail: "target is broken and does not accept normal submissions",
		},
		{
			name:       "normal paused target",
			target:     pausedTarget,
			open:       []segmentRow{seg1},
			req:        normalReq(head1, head2),
			mode:       submitModeNormal,
			capacity:   4,
			wantStatus: 409,
			wantCode:   "invalid-state",
			wantTitle:  "target is paused",
			wantDetail: "target is paused",
		},
		{
			name:       "normal capacity reached",
			target:     target,
			open:       open12,
			req:        normalReq(head2, head3),
			mode:       submitModeNormal,
			capacity:   2,
			wantStatus: 409,
			wantCode:   "conflict",
			wantTitle:  "train capacity reached",
			wantDetail: "open segments have reached train_capacity",
			wantExt:    apperr.Extensions{"capacity": 2},
		},
		{
			name:           "normal accepts and ignores undecided segment",
			target:         target,
			open:           []segmentRow{seg1},
			undecided:      sameBranchSegment(seg1),
			req:            normalReq(head1, head2),
			mode:           submitModeNormal,
			capacity:       4,
			wantVoidFromID: 0,
		},
		{
			name:       "urgent reason required",
			target:     pausedTarget,
			open:       []segmentRow{seg1},
			req:        urgentReq(other, head2, "   "),
			mode:       submitModeUrgent,
			capacity:   4,
			wantStatus: 400,
			wantCode:   "invalid-argument",
			wantTitle:  "Bad Request",
			wantDetail: "reason is required for urgent mode",
		},
		{
			name:       "urgent reason length limit",
			target:     target,
			req:        urgentReq(other, head1, strings.Repeat("x", failureActionMaxTextBytes+1)),
			mode:       submitModeUrgent,
			capacity:   4,
			wantStatus: 400,
			wantCode:   "invalid-argument",
			wantTitle:  "Bad Request",
			wantDetail: "reason must be at most 1024 bytes",
		},
		{
			name:       "urgent paused target",
			target:     pausedTarget,
			open:       []segmentRow{seg1},
			req:        urgentReq(base, head2, "hotfix"),
			mode:       submitModeUrgent,
			capacity:   4,
			wantStatus: 409,
			wantCode:   "invalid-state",
			wantTitle:  "target is paused",
			wantDetail: "target is paused",
		},
		{
			name:       "urgent base is not an insert point",
			target:     target,
			open:       []segmentRow{seg1, seg2},
			req:        urgentReq(other, head3, "hotfix"),
			mode:       submitModeUrgent,
			capacity:   4,
			wantStatus: 409,
			wantCode:   "conflict",
			wantTitle:  "base is not an insert point",
			wantDetail: "urgent base must be the target head or the head of an open segment",
			wantExt: apperr.Extensions{
				"next_base":     head2,
				"insert_points": []string{base, head1, head2},
			},
		},
		{
			name:       "urgent base check precedes capacity and undecided",
			target:     target,
			open:       []segmentRow{seg1},
			undecided:  sameBranchSegment(seg1),
			req:        urgentReq(other, head2, "hotfix"),
			mode:       submitModeUrgent,
			capacity:   0,
			wantStatus: 409,
			wantCode:   "conflict",
			wantTitle:  "base is not an insert point",
			wantDetail: "urgent base must be the target head or the head of an open segment",
			wantExt: apperr.Extensions{
				"next_base":     head1,
				"insert_points": []string{base, head1},
			},
		},
		{
			name:       "urgent capacity precedes undecided",
			target:     target,
			open:       open12,
			undecided:  sameBranchSegment(seg2),
			req:        urgentReq(head1, head3, "hotfix"),
			mode:       submitModeUrgent,
			capacity:   1,
			wantStatus: 409,
			wantCode:   "conflict",
			wantTitle:  "train capacity reached",
			wantDetail: "urgent insert would exceed train_capacity",
			wantExt: apperr.Extensions{
				"next_base":     head2,
				"insert_points": []string{base, head1, head2},
				"capacity":      1,
			},
		},
		{
			name:          "urgent undecided segment starts the void range",
			target:        target,
			open:          open123,
			undecided:     sameBranchSegment(seg1),
			req:           urgentReq(base, head3, "hotfix"),
			mode:          submitModeUrgent,
			capacity:      4,
			wantStatus:    409,
			wantCode:      "invalid-state",
			wantTitle:     "landing result is unknown",
			wantUnknownID: seg1.ID,
		},
		{
			name:          "urgent undecided segment immediately after insertion point",
			target:        target,
			open:          open123,
			undecided:     sameBranchSegment(seg2),
			req:           urgentReq(head1, head3, "hotfix"),
			mode:          submitModeUrgent,
			capacity:      4,
			wantStatus:    409,
			wantCode:      "invalid-state",
			wantTitle:     "landing result is unknown",
			wantUnknownID: seg2.ID,
		},
		{
			name:           "urgent undecided segment at insertion point survives",
			target:         target,
			open:           open12,
			undecided:      sameBranchSegment(seg1),
			req:            urgentReq(head1, head3, "hotfix"),
			mode:           submitModeUrgent,
			capacity:       4,
			wantVoidFromID: seg2.ID,
		},
		{
			name:           "urgent insert at target head voids all open segments",
			target:         target,
			open:           open12,
			req:            urgentReq(base, head3, "hotfix"),
			mode:           submitModeUrgent,
			capacity:       4,
			wantVoidFromID: seg1.ID,
		},
		{
			name:           "urgent insert in the middle voids later segments",
			target:         target,
			open:           open123,
			req:            urgentReq(head1, other, "hotfix"),
			mode:           submitModeUrgent,
			capacity:       4,
			wantVoidFromID: seg2.ID,
		},
		{
			name:           "urgent insert at last segment head voids none",
			target:         target,
			open:           open12,
			req:            urgentReq(head2, head3, "hotfix"),
			mode:           submitModeUrgent,
			capacity:       4,
			wantVoidFromID: 0,
		},
		{
			name:           "urgent insert into empty queue",
			target:         target,
			req:            urgentReq(base, head1, "hotfix"),
			mode:           submitModeUrgent,
			capacity:       4,
			wantVoidFromID: 0,
		},
		{
			name:           "urgent capacity counts only remaining segments",
			target:         target,
			open:           open12,
			req:            urgentReq(head1, head3, "hotfix"),
			mode:           submitModeUrgent,
			capacity:       2,
			wantVoidFromID: seg2.ID,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan, perr := decideSubmit(tc.target, tc.open, tc.sameBranch, tc.undecided, tc.req, tc.mode, tc.capacity)
			if tc.wantStatus == 0 {
				if perr != nil {
					t.Fatalf("decideSubmit() error = %+v, want no error", perr)
				}
				if tc.wantReplayID != 0 {
					if plan.Replay == nil || plan.Replay.ID != tc.wantReplayID {
						t.Fatalf("decideSubmit() replay = %+v, want segment %d", plan.Replay, tc.wantReplayID)
					}
				} else if plan.Replay != nil {
					t.Fatalf("decideSubmit() replay = %+v, want nil", plan.Replay)
				}
				if plan.VoidFromID != tc.wantVoidFromID {
					t.Errorf("decideSubmit() VoidFromID = %d, want %d", plan.VoidFromID, tc.wantVoidFromID)
				}
				return
			}
			if perr == nil {
				t.Fatalf("decideSubmit() succeeded with plan %+v, want %d %s", plan, tc.wantStatus, tc.wantCode)
			}
			p := apperr.Problem(perr)
			if p.Status != tc.wantStatus || perr.Code != apperr.Code(tc.wantCode) || p.Type != apperr.ProblemType(apperr.Code(tc.wantCode)) {
				t.Errorf("problem = %d %q (%+v), want %d %s", p.Status, p.Type, perr, tc.wantStatus, tc.wantCode)
			}
			if p.Title != tc.wantTitle {
				t.Errorf("problem title = %q, want %q", p.Title, tc.wantTitle)
			}
			if tc.wantUnknownID != 0 {
				want := urgentLandingUnknownProblem(tc.wantUnknownID)
				if perr.Detail != want.Detail || p.Title != want.Title || perr.Extensions == nil || want.Extensions == nil || fmt.Sprint(perr.Extensions) != fmt.Sprint(want.Extensions) {
					t.Errorf("problem = %q %q %+v, want %q %q %+v", p.Title, perr.Detail, perr.Extensions, want.Title, want.Detail, want.Extensions)
				}
				return
			}
			if perr.Detail != tc.wantDetail {
				t.Errorf("problem detail = %q, want %q", perr.Detail, tc.wantDetail)
			}
			if !submitExtensionsEqual(perr.Extensions, tc.wantExt) {
				t.Errorf("problem extensions = %#v, want %#v", perr.Extensions, tc.wantExt)
			}
		})
	}
}

func submitExtensionsEqual(left, right apperr.Extensions) bool {
	if len(left) == 0 && len(right) == 0 {
		return true
	}
	if len(left) != len(right) {
		return false
	}
	for key, value := range left {
		other, ok := right[key]
		if !ok {
			return false
		}
		switch v := value.(type) {
		case []string:
			o, ok := other.([]string)
			if !ok || !submitStringsEqual(v, o) {
				return false
			}
		default:
			if fmt.Sprint(value) != fmt.Sprint(other) {
				return false
			}
		}
	}
	return true
}

// TestSubmitFactsLoad checks submit facts are loaded through the passed transaction and report target, branch and landing state.
func TestSubmitFactsLoad(t *testing.T) {
	env := newSubmitTestService(t, submitTestServiceOptions{})
	repo := env.svc.repoKey()
	base := submitTestSHA('1')
	head1 := submitTestSHA('2')
	head2 := submitTestSHA('3')
	head3 := submitTestSHA('4')

	createTarget := func(target, head string) {
		t.Helper()
		row := targetRow{
			Repo: repo, Target: target, TargetHead: head, NextBase: head, LastLandedHead: head,
			ObservedAt: submitTestTimePtr(submitTestTime), Updated: submitTestTime,
		}
		if err := env.svc.store.createTarget(env.db, row); err != nil {
			t.Fatalf("creating target %s: %v", target, err)
		}
	}
	createTarget("main", base)
	createTarget("other", base)

	insertSegment := func(row *segmentRow) {
		t.Helper()
		if err := env.svc.store.insertSegment(env.db, row); err != nil {
			t.Fatalf("inserting segment %s: %v", row.Branch, err)
		}
	}
	segA := segmentRow{
		Repo: repo, Target: "main", Branch: "train/main/a", Kind: "segment",
		Base: base, Head: head1, RequestedBy: "dev", State: "accepted", AcceptedAt: submitTestTime,
	}
	insertSegment(&segA)
	segB := segmentRow{
		Repo: repo, Target: "main", Branch: "train/main/b", Kind: "segment",
		Base: head1, Head: head2, RequestedBy: "dev", State: "accepted", AcceptedAt: submitTestTime,
	}
	insertSegment(&segB)
	segOther := segmentRow{
		Repo: repo, Target: "other", Branch: "train/main/shared", Kind: "segment",
		Base: base, Head: head3, RequestedBy: "dev", State: "accepted", AcceptedAt: submitTestTime,
	}
	insertSegment(&segOther)

	missing, err := env.svc.loadSubmitFacts(env.db, "absent", "train/absent/a")
	if err != nil {
		t.Fatalf("loadSubmitFacts() for absent target: %v", err)
	}
	if missing.Found || missing.SameBranch != nil || missing.Undecided != nil || len(missing.Open) != 0 {
		t.Errorf("facts for absent target = %+v, want empty not found", missing)
	}

	facts, err := env.svc.loadSubmitFacts(env.db, "main", "train/main/a")
	if err != nil {
		t.Fatalf("loadSubmitFacts() for main: %v", err)
	}
	if !facts.Found || facts.Target.Target != "main" || facts.Target.TargetHead != base {
		t.Errorf("facts target = %+v found=%v, want main at %s", facts.Target, facts.Found, base)
	}
	if len(facts.Open) != 2 || facts.Open[0].ID != segA.ID || facts.Open[1].ID != segB.ID {
		t.Errorf("facts open = %+v, want segments %d and %d in order", facts.Open, segA.ID, segB.ID)
	}
	if facts.SameBranch == nil || facts.SameBranch.ID != segA.ID {
		t.Errorf("facts same branch = %+v, want segment %d", facts.SameBranch, segA.ID)
	}
	if facts.Undecided != nil {
		t.Errorf("facts undecided = %+v, want nil without pending land action", facts.Undecided)
	}

	otherFacts, err := env.svc.loadSubmitFacts(env.db, "main", "train/main/shared")
	if err != nil {
		t.Fatalf("loadSubmitFacts() for cross-target branch: %v", err)
	}
	if otherFacts.SameBranch == nil || otherFacts.SameBranch.ID != segOther.ID || otherFacts.SameBranch.Target != "other" {
		t.Errorf("cross-target same branch = %+v, want segment %d in other target", otherFacts.SameBranch, segOther.ID)
	}

	invalidAt := submitTestTime
	if err = env.svc.store.updateTargetColumns(env.db, repo, "main", map[string]any{"invalid_at": invalidAt}); err != nil {
		t.Fatalf("invalidating main: %v", err)
	}
	invalidFacts, err := env.svc.loadSubmitFacts(env.db, "main", "train/main/a")
	if err != nil {
		t.Fatalf("loadSubmitFacts() for invalid target: %v", err)
	}
	if invalidFacts.Found {
		t.Errorf("facts found = true for invalid target, want false")
	}
	if err = env.svc.store.updateTargetColumns(env.db, repo, "main", map[string]any{"invalid_at": nil}); err != nil {
		t.Fatalf("clearing main invalid_at: %v", err)
	}

	segA.State = "passed"
	if err = env.svc.store.updateSegment(env.db, segA); err != nil {
		t.Fatalf("marking first segment passed: %v", err)
	}
	rawIntent, err := json.Marshal(actionIntent{
		Kind: actionKindLand, Target: "main", SegmentID: segA.ID,
		Branch: segA.Branch, Base: segA.Base, Head: segA.Head, SHA: segA.Head,
	})
	if err != nil {
		t.Fatalf("encoding land intent: %v", err)
	}
	if _, err = env.svc.store.insertAction(env.db, actionRow{
		Repo: repo, Target: "main", Kind: actionKindLand, Intent: string(rawIntent),
		Status: string(actionPending), Created: submitTestTime,
	}); err != nil {
		t.Fatalf("seeding pending land action: %v", err)
	}

	var readOnlyFacts submitFacts
	err = env.db.Transaction(func(tx *gorm.DB) error {
		var loadErr error
		readOnlyFacts, loadErr = env.svc.loadSubmitFacts(tx, "main", "train/main/a")
		return loadErr
	}, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatalf("loadSubmitFacts() in read-only transaction: %v", err)
	}
	if readOnlyFacts.Undecided == nil || readOnlyFacts.Undecided.ID != segA.ID {
		t.Errorf("read-only facts undecided = %+v, want segment %d", readOnlyFacts.Undecided, segA.ID)
	}

	err = env.db.Transaction(func(tx *gorm.DB) error {
		row := targetRow{
			Repo: repo, Target: "tx-only", TargetHead: base, NextBase: base, LastLandedHead: base,
			ObservedAt: submitTestTimePtr(submitTestTime), Updated: submitTestTime,
		}
		if txErr := env.svc.store.createTarget(tx, row); txErr != nil {
			return txErr
		}
		passed := segmentRow{
			Repo: repo, Target: "tx-only", Branch: "train/tx-only/passed",
			Kind: "segment", Base: base, Head: base, State: "passed",
			RequestedBy: "dev", AcceptedAt: submitTestTime,
		}
		if txErr := env.svc.store.insertSegment(tx, &passed); txErr != nil {
			return txErr
		}
		open := segmentRow{
			Repo: repo, Target: "tx-only", Branch: "train/tx-only/open",
			Kind: "segment", Base: base, Head: base, State: "accepted",
			RequestedBy: "dev", AcceptedAt: submitTestTime,
		}
		if txErr := env.svc.store.insertSegment(tx, &open); txErr != nil {
			return txErr
		}
		txIntent, txErr := json.Marshal(actionIntent{
			Kind: actionKindLand, Target: "tx-only", SegmentID: passed.ID,
			Branch: passed.Branch, Base: passed.Base, Head: passed.Head, SHA: passed.Head,
		})
		if txErr != nil {
			return txErr
		}
		if _, txErr = env.svc.store.insertAction(tx, actionRow{
			Repo: repo, Target: "tx-only", Kind: actionKindLand, Intent: string(txIntent),
			Status: string(actionPending), Created: submitTestTime,
		}); txErr != nil {
			return txErr
		}
		txOnly, txErr := env.svc.loadSubmitFacts(tx, "tx-only", open.Branch)
		if txErr != nil {
			return txErr
		}
		if !txOnly.Found || txOnly.Target.Target != "tx-only" {
			t.Errorf("loadSubmitFacts() did not read target through the passed transaction: %+v", txOnly)
		}
		if len(txOnly.Open) != 2 || txOnly.Open[0].ID != passed.ID || txOnly.Open[1].ID != open.ID {
			t.Errorf("open segments through passed transaction = %+v, want [%d %d]", txOnly.Open, passed.ID, open.ID)
		}
		if txOnly.SameBranch == nil || txOnly.SameBranch.ID != open.ID {
			t.Errorf("same-branch segment through passed transaction = %+v, want segment %d", txOnly.SameBranch, open.ID)
		}
		if txOnly.Undecided == nil || txOnly.Undecided.ID != passed.ID {
			t.Errorf("undecided segment through passed transaction = %+v, want segment %d", txOnly.Undecided, passed.ID)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("loadSubmitFacts() with uncommitted transaction row: %v", err)
	}
}

// TestSubmitReplayMiddleSegmentDoesNotChangeLaterRows checks replaying an existing segment leaves later segments and actions untouched.
func TestSubmitReplayMiddleSegmentDoesNotChangeLaterRows(t *testing.T) {
	base := submitTestSHA('1')
	seg1 := submitTestSHA('2')
	seg2 := submitTestSHA('3')
	seg3 := submitTestSHA('4')
	env := newSubmitTestService(t, submitTestServiceOptions{})
	env.gh.setBranch("main", base)
	env.gh.setBranch("train/main/1", seg1)
	env.gh.setBranch("train/main/2", seg2)
	env.gh.setBranch("train/main/3", seg3)
	submitRegisterTarget(t, env, "main", base)
	for _, req := range []SubmitRequest{
		{Target: "main", Branch: "train/main/1", Head: seg1, Base: base, RequestedBy: "dev"},
		{Target: "main", Branch: "train/main/2", Head: seg2, Base: seg1, RequestedBy: "dev"},
		{Target: "main", Branch: "train/main/3", Head: seg3, Base: seg2, RequestedBy: "dev"},
	} {
		if _, err := env.svc.Submit(context.Background(), req); err != nil {
			t.Fatalf("seeding segment %s: %v", req.Branch, err)
		}
	}
	second, _, _ := env.svc.store.segmentByID(env.db, env.svc.repoKey(), 2)
	second.State = "checking"
	if err := env.svc.store.updateSegment(env.db, second); err != nil {
		t.Fatalf("updating second segment state: %v", err)
	}
	third, _, _ := env.svc.store.segmentByID(env.db, env.svc.repoKey(), 3)
	checkPR := 404
	third.CheckPR = &checkPR
	if err := env.svc.store.updateSegment(env.db, third); err != nil {
		t.Fatalf("setting third segment check_pr: %v", err)
	}
	targetBefore, _, _ := env.svc.store.targetByKey(env.db, env.svc.repoKey(), "main")
	eventsBefore := len(submitStoredEvents(t, env.db, env.svc.repoKey(), "main"))
	actionsBefore := submitTestCount(t, env.db, "train_actions")

	replay, err := env.svc.Submit(context.Background(), SubmitRequest{
		Target: "main", Branch: "train/main/2", Head: seg2, Base: seg1, RequestedBy: "dev",
	})
	if err != nil {
		t.Fatalf("replaying middle segment: %v", err)
	}
	if replay.SegmentID != second.ID || replay.State != "checking" || replay.Position != 2 || replay.Cursor != targetBefore.LastCursor || len(replay.VoidedSegments) != 0 {
		t.Errorf("middle replay response = %+v, want id %d state checking position 2 cursor %d", replay, second.ID, targetBefore.LastCursor)
	}
	if got := len(submitStoredEvents(t, env.db, env.svc.repoKey(), "main")); got != eventsBefore {
		t.Errorf("events after middle replay = %d, want %d", got, eventsBefore)
	}
	if got := submitTestCount(t, env.db, "train_actions"); got != actionsBefore {
		t.Errorf("actions after middle replay = %d, want %d", got, actionsBefore)
	}
	open, err := env.svc.store.openSegments(env.db, env.svc.repoKey(), "main")
	if err != nil {
		t.Fatalf("listing open segments: %v", err)
	}
	if len(open) != 3 || open[0].ID != 1 || open[1].ID != 2 || open[2].ID != 3 || open[2].State != "accepted" || open[2].CheckPR == nil || *open[2].CheckPR != checkPR {
		t.Errorf("open segments after middle replay = %+v, want all three with later segment untouched", open)
	}
	targetAfter, _, _ := env.svc.store.targetByKey(env.db, env.svc.repoKey(), "main")
	if targetAfter.NextBase != targetBefore.NextBase || targetAfter.LastCursor != targetBefore.LastCursor {
		t.Errorf("target changed after middle replay: before=%+v after=%+v", targetBefore, targetAfter)
	}
}

// TestSubmitConcurrencySameNextBase checks concurrent submissions from the same next_base accept only one.
func TestSubmitConcurrencySameNextBase(t *testing.T) {
	base := submitTestSHA('1')
	branchA := submitTestSHA('2')
	branchB := submitTestSHA('3')
	env := newSubmitTestService(t, submitTestServiceOptions{})
	env.gh.setBranch("main", base)
	env.gh.setBranch("train/main/a", branchA)
	env.gh.setBranch("train/main/b", branchB)
	submitRegisterTarget(t, env, "main", base)

	reqA := SubmitRequest{Target: "main", Branch: "train/main/a", Head: branchA, Base: base, RequestedBy: "alice"}
	reqB := SubmitRequest{Target: "main", Branch: "train/main/b", Head: branchB, Base: base, RequestedBy: "bob"}
	type outcome struct {
		resp SubmitResponse
		err  error
	}
	results := make([]outcome, 2)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, req := range []SubmitRequest{reqA, reqB} {
		wg.Add(1)
		go func(idx int, request SubmitRequest) {
			defer wg.Done()
			<-start
			resp, err := env.svc.Submit(context.Background(), request)
			results[idx] = outcome{resp: resp, err: err}
		}(i, req)
	}
	close(start)
	wg.Wait()

	successes := 0
	conflicts := 0
	var winnerHead string
	for _, result := range results {
		if result.err == nil {
			successes++
			if result.resp.SegmentID == 0 || result.resp.State != "accepted" || result.resp.Position != 1 {
				t.Errorf("successful concurrent response = %+v", result.resp)
			}
			seg, found, err := env.svc.store.segmentByID(env.db, env.svc.repoKey(), result.resp.SegmentID)
			if err != nil || !found {
				t.Fatalf("loading winning segment: found=%v err=%v", found, err)
			}
			winnerHead = seg.Head
			continue
		}
		conflicts++
		submitCheckProblem(t, result.err, 409, "conflict")
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("concurrent results: successes=%d conflicts=%d", successes, conflicts)
	}
	for _, result := range results {
		if result.err == nil {
			continue
		}
		perr := submitCheckProblem(t, result.err, 409, "conflict")
		if got := submitExtString(t, perr.Extensions, "next_base"); got != winnerHead {
			t.Errorf("conflict next_base = %q, want winner head %q", got, winnerHead)
		}
		if got := submitExtString(t, perr.Extensions, "current_target_head"); got != base {
			t.Errorf("conflict current_target_head = %q, want %q", got, base)
		}
	}
	if got := submitTestCount(t, env.db, "train_segments"); got != 1 {
		t.Errorf("segments = %d, want 1", got)
	}
	if got := len(submitStoredEvents(t, env.db, env.svc.repoKey(), "main")); got != 1 {
		t.Errorf("events = %d, want 1", got)
	}
}

// TestSubmitUniqueInsertConflictMapsToBranchInFlight checks a unique-constraint race maps to branch_in_flight.
func TestSubmitUniqueInsertConflictMapsToBranchInFlight(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	repo := "project:7"
	target := targetRow{
		Repo:           repo,
		Target:         "main",
		TargetHead:     submitTestSHA('1'),
		NextBase:       submitTestSHA('1'),
		LastLandedHead: submitTestSHA('1'),
		Updated:        submitTestTime,
	}
	if err := st.createTarget(db, target); err != nil {
		t.Fatalf("creating target: %v", err)
	}
	other := target
	other.Target = "main/sub"
	if err := st.createTarget(db, other); err != nil {
		t.Fatalf("creating second target: %v", err)
	}
	branch := "train/main/conflict"
	existing := segmentRow{
		Repo:        repo,
		Target:      "main",
		Branch:      branch,
		Kind:        "segment",
		Base:        target.TargetHead,
		Head:        submitTestSHA('2'),
		RequestedBy: "dev",
		State:       "accepted",
		AcceptedAt:  submitTestTime,
	}
	if err := st.insertSegment(db, &existing); err != nil {
		t.Fatalf("seeding open segment: %v", err)
	}
	var returned error
	err := db.Transaction(func(tx *gorm.DB) error {
		duplicate := existing
		duplicate.ID = 0
		duplicate.Target = "main/sub"
		if err := st.insertSegment(tx, &duplicate); err != nil {
			returned = submitInsertError(tx, repo, branch, err)
			return returned
		}
		return errors.New("duplicate open branch insert succeeded")
	})
	if err == nil {
		t.Fatal("expected transaction to return the branch-in-flight sentinel")
	}
	var inFlight submitBranchInFlight
	if !errors.As(returned, &inFlight) {
		t.Fatalf("submitInsertError returned %v, want submitBranchInFlight", returned)
	}
	if inFlight.ID != existing.ID {
		t.Errorf("branch in flight id = %d, want existing segment id %d", inFlight.ID, existing.ID)
	}
	svc := &Service{}
	problemErr := submitCommitProblem(svc, repo, "normal", target, nil, SubmitRequest{Target: "main", Branch: branch}, returned)
	perr := submitCheckProblem(t, problemErr, 409, "conflict")
	if got := submitExtInt64(t, perr.Extensions, "branch_in_flight"); got != existing.ID {
		t.Errorf("mapped branch_in_flight = %d, want %d", got, existing.ID)
	}
	if got := submitTestCount(t, db, "train_segments"); got != 1 {
		t.Errorf("segments after rollback = %d, want 1", got)
	}
}

// TestSubmitValidateSegmentLinearNoGitOrToken keeps the external boundary check explicit: Submit uses only ValidateSegmentLinear and never reads tokens.
func TestSubmitValidateSegmentLinearNoGitOrToken(t *testing.T) {
	base := submitTestSHA('1')
	head := submitTestSHA('2')
	ext := &submitTestExternal{}
	env := newSubmitTestService(t, submitTestServiceOptions{ext: ext})
	env.gh.setBranch("main", base)
	env.gh.setBranch("train/main/seg", head)
	submitRegisterTarget(t, env, "main", base)
	if _, err := env.svc.Submit(context.Background(), SubmitRequest{
		Target: "main", Branch: "train/main/seg", Head: head, Base: base, RequestedBy: "dev",
	}); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if got := env.ext.tokenCount(); got != 0 {
		t.Errorf("Token calls = %d, want 0", got)
	}
	if got := len(env.ext.records()); got != 1 {
		t.Errorf("ValidateSegmentLinear calls = %d, want 1", got)
	}
	env.gh.mu.Lock()
	defer env.gh.mu.Unlock()
	branchCalls := 0
	for branch, count := range env.gh.calls {
		switch branch {
		case "main", "train/main/seg":
			branchCalls += count
		default:
			t.Errorf("unexpected BranchHead call for branch %q", branch)
		}
	}
	if branchCalls == 0 {
		t.Error("expected BranchHead calls during submit validation")
	}
}

// TestL0SubmitSHAValidation checks commit SHA shape validation for length, case, and hex alphabet.
func TestL0SubmitSHAValidation(t *testing.T) {
	base := "0123456789abcdef0123456789abcdef01234567"
	cases := []struct {
		name  string
		value string
		want  bool
	}{
		{name: "lowercase hex", value: base, want: true},
		{name: "all zero boundary", value: "0000000000000000000000000000000000000000", want: true},
		{name: "all f boundary", value: "ffffffffffffffffffffffffffffffffffffffff", want: true},
		{name: "uppercase within forty chars", value: "0123456789abcdef0123456789abcdeF01234567", want: false},
		{name: "all letters lowercase", value: "abcdefabcdefabcdefabcdefabcdefabcdefabcd", want: true},
		{name: "short by one", value: "0123456789abcdef0123456789abcdef0123456", want: false},
		{name: "long by one", value: "0123456789abcdef0123456789abcdef012345678", want: false},
		{name: "uppercase letter", value: "0123456789ABCDEF0123456789abcdef01234567", want: false},
		{name: "non hex letter", value: "g123456789abcdef0123456789abcdef01234567", want: false},
		{name: "space inside", value: "0123456789abcdef 123456789abcdef01234567", want: false},
		{name: "empty", value: "", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := submitIsSHA(tc.value); got != tc.want {
				t.Fatalf("submitIsSHA(%q) = %v, want %v", tc.value, got, tc.want)
			}
		})
	}
}

// TestL0SubmitRequestNormalization checks submit field validation, mode defaulting, and mode parsing.
func TestL0SubmitRequestNormalization(t *testing.T) {
	base := "0123456789abcdef0123456789abcdef01234567"
	head := "fedcba9876543210fedcba9876543210fedcba98"
	valid := func() SubmitRequest {
		return SubmitRequest{Target: "main", Branch: "train/main/seg", Base: base, Head: head, RequestedBy: "dev"}
	}
	cases := []struct {
		name       string
		mutate     func(*SubmitRequest)
		wantMode   string
		wantDetail string
	}{
		{name: "explicit normal", mutate: func(r *SubmitRequest) { r.Mode = "normal" }, wantMode: submitModeNormal},
		{name: "empty mode defaults normal", mutate: func(r *SubmitRequest) {}, wantMode: submitModeNormal},
		{name: "urgent", mutate: func(r *SubmitRequest) { r.Mode = "urgent" }, wantMode: submitModeUrgent},
		{name: "boundary zero base", mutate: func(r *SubmitRequest) {
			r.Base = "0000000000000000000000000000000000000000"
			r.Mode = "urgent"
		}, wantMode: submitModeUrgent},
		{name: "padded requested by", mutate: func(r *SubmitRequest) { r.RequestedBy = " dev " }, wantMode: submitModeNormal},
		{name: "missing target", mutate: func(r *SubmitRequest) { r.Target = "" }, wantDetail: "target is required"},
		{name: "missing target precedes branch", mutate: func(r *SubmitRequest) { r.Target = ""; r.Branch = "" }, wantDetail: "target is required"},
		{name: "missing branch", mutate: func(r *SubmitRequest) { r.Branch = "" }, wantDetail: "branch is required"},
		{name: "missing head", mutate: func(r *SubmitRequest) { r.Head = "" }, wantDetail: "head is required"},
		{name: "invalid head case", mutate: func(r *SubmitRequest) {
			r.Head = "FEDCBA9876543210fedcba9876543210fedcba98"
		}, wantDetail: "head must be a 40-character lowercase hex commit SHA"},
		{name: "missing base", mutate: func(r *SubmitRequest) { r.Base = "" }, wantDetail: "base is required"},
		{name: "short base", mutate: func(r *SubmitRequest) { r.Base = "abc" }, wantDetail: "base must be a 40-character lowercase hex commit SHA"},
		{name: "whitespace requested by", mutate: func(r *SubmitRequest) { r.RequestedBy = " \t\n" }, wantDetail: "requested_by is required"},
		{name: "unknown mode", mutate: func(r *SubmitRequest) { r.Mode = "fast" }, wantDetail: "mode must be normal or urgent"},
		{name: "uppercase mode", mutate: func(r *SubmitRequest) { r.Mode = "URGENT" }, wantDetail: "mode must be normal or urgent"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := valid()
			tc.mutate(&req)
			mode, err := submitNormalizeRequest(&req)
			if tc.wantDetail != "" {
				perr := submitCheckProblem(t, err, http.StatusBadRequest, errorCodeInvalidRequest)
				wire := apperr.Problem(perr)
				if wire.Title != "Bad Request" || perr.Detail != tc.wantDetail {
					t.Fatalf("problem = {title:%q detail:%q}, want {title:%q detail:%q}", wire.Title, perr.Detail, "Bad Request", tc.wantDetail)
				}
				if mode != "" {
					t.Fatalf("submitNormalizeRequest() mode = %q on error, want empty", mode)
				}
				return
			}
			if err != nil {
				t.Fatalf("submitNormalizeRequest() error = %v, want nil", err)
			}
			if mode != tc.wantMode || req.Mode != tc.wantMode {
				t.Fatalf("submitNormalizeRequest() mode = %q req.Mode = %q, want %q", mode, req.Mode, tc.wantMode)
			}
		})
	}
}

// TestL0NextBaseAndInsertPoints checks the missing next-base and urgent insert-point boundaries.
func TestL0NextBaseAndInsertPoints(t *testing.T) {
	target := targetRow{TargetHead: "T0", LastLandedHead: "T-1"}
	if got := nextBaseFor(targetRow{}, nil); got != "" {
		t.Fatalf("nextBaseFor(empty target, nil) = %q, want empty", got)
	}

	openOutOfOrder := []segmentRow{{ID: 3, Head: "H3"}, {ID: 1, Head: "H1"}}
	insertCases := []struct {
		name   string
		target targetRow
		open   []segmentRow
		want   []string
	}{
		{name: "empty queue only target head", target: target, open: nil, want: []string{"T0"}},
		{name: "queue preserves slice order", target: target, open: openOutOfOrder, want: []string{"T0", "H3", "H1"}},
		{name: "empty target head boundary", target: targetRow{}, open: []segmentRow{{ID: 1, Head: "H1"}}, want: []string{"", "H1"}},
	}
	for _, tc := range insertCases {
		t.Run("insert points "+tc.name, func(t *testing.T) {
			got := submitInsertPoints(tc.target, tc.open)
			if !submitStringsEqual(got, tc.want) {
				t.Fatalf("submitInsertPoints() = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestL0QueuePositionAndKind checks missing queue position boundaries, kind mapping, and broken-target detection.
func TestL0QueuePositionAndKind(t *testing.T) {
	positionCases := []struct {
		name string
		open []segmentRow
		id   int64
		want int
	}{
		{name: "first by id in unsorted queue", open: []segmentRow{{ID: 3}, {ID: 1}}, id: 1, want: 1},
		{name: "second by id in unsorted queue", open: []segmentRow{{ID: 3}, {ID: 1}}, id: 3, want: 2},
		{name: "missing lower id", open: []segmentRow{{ID: 5}, {ID: 7}}, id: 6, want: 0},
	}
	for _, tc := range positionCases {
		t.Run("position "+tc.name, func(t *testing.T) {
			if got := openPosition(tc.open, tc.id); got != tc.want {
				t.Fatalf("openPosition() = %d, want %d", got, tc.want)
			}
		})
	}

	kindCases := []struct {
		mode string
		want string
	}{
		{mode: submitModeNormal, want: "segment"},
		{mode: submitModeUrgent, want: "urgent"},
		{mode: "", want: "segment"},
		{mode: "URGENT", want: "segment"},
		{mode: "other", want: "segment"},
	}
	for _, tc := range kindCases {
		if got := submitKindForMode(tc.mode); got != tc.want {
			t.Errorf("submitKindForMode(%q) = %q, want %q", tc.mode, got, tc.want)
		}
	}

	brokenAt := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	brokenCases := []struct {
		name   string
		target targetRow
		want   bool
	}{
		{name: "healthy", target: targetRow{}, want: false},
		{name: "timestamp set", target: targetRow{BrokenAt: &brokenAt}, want: true},
		{name: "head set", target: targetRow{BrokenHead: "abc123"}, want: true},
		{name: "both set", target: targetRow{BrokenAt: &brokenAt, BrokenHead: "abc123"}, want: true},
		{name: "whitespace head still broken", target: targetRow{BrokenHead: " "}, want: true},
	}
	for _, tc := range brokenCases {
		t.Run("broken "+tc.name, func(t *testing.T) {
			if got := submitTargetBroken(tc.target); got != tc.want {
				t.Fatalf("submitTargetBroken() = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestL0SubmitConflictFields checks normal and urgent conflict extension construction without input mutation.
func TestL0SubmitConflictFields(t *testing.T) {
	target := targetRow{TargetHead: "T0"}
	open := []segmentRow{{ID: 1, Head: "H1"}, {ID: 2, Head: "H2"}}
	cases := []struct {
		name   string
		mode   string
		target targetRow
		open   []segmentRow
		fields apperr.Extensions
		want   apperr.Extensions
	}{
		{name: "normal no fields", mode: submitModeNormal, target: target, open: open, fields: nil, want: nil},
		{name: "normal keeps only supplied fields", mode: submitModeNormal, target: target, open: open, fields: apperr.Extensions{"actual_head": "H9"}, want: apperr.Extensions{"actual_head": "H9"}},
		{name: "urgent adds next base and insert points", mode: submitModeUrgent, target: target, open: open, fields: nil, want: apperr.Extensions{"next_base": "H2", "insert_points": []string{"T0", "H1", "H2"}}},
		{name: "urgent merges supplied fields", mode: submitModeUrgent, target: target, open: open, fields: apperr.Extensions{"actual_head": "H9"}, want: apperr.Extensions{"next_base": "H2", "insert_points": []string{"T0", "H1", "H2"}, "actual_head": "H9"}},
		{name: "urgent empty queue", mode: submitModeUrgent, target: target, open: nil, fields: apperr.Extensions{"branch_in_flight": 4}, want: apperr.Extensions{"next_base": "T0", "insert_points": []string{"T0"}, "branch_in_flight": 4}},
	}
	clone := func(in apperr.Extensions) apperr.Extensions {
		if in == nil {
			return nil
		}
		out := make(apperr.Extensions, len(in))
		for key, value := range in {
			switch typed := value.(type) {
			case []string:
				out[key] = append([]string(nil), typed...)
			case []any:
				out[key] = append([]any(nil), typed...)
			default:
				out[key] = value
			}
		}
		return out
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := clone(tc.fields)
			got := submitConflictFields(tc.mode, tc.target, tc.open, tc.fields)
			if (got == nil) != (tc.want == nil) || !submitExtensionsEqual(got, tc.want) {
				t.Fatalf("submitConflictFields() = %#v, want %#v", got, tc.want)
			}
			if (tc.fields == nil) != (before == nil) || !submitExtensionsEqual(tc.fields, before) {
				t.Fatalf("submitConflictFields() mutated caller fields map: got %#v, want unchanged %#v", tc.fields, before)
			}
		})
	}
}

// TestL0LinearDecisionPaths checks the missing service-level rejection and
// target-head insert scenarios across normal and urgent modes.
func TestL0LinearDecisionPaths(t *testing.T) {
	base := submitTestSHA('1')
	seg1 := submitTestSHA('2')
	seg2 := submitTestSHA('3')
	urgentHead := submitTestSHA('4')
	other := submitTestSHA('5')
	mergeHead := submitTestSHA('6')

	seedFirst := func(t *testing.T, stateFor func(head string) external.LinearState) (*submitTestEnv, int64) {
		t.Helper()
		var ext *submitTestExternal
		if stateFor != nil {
			ext = &submitTestExternal{validateFn: func(_ context.Context, _ external.ProjectID, _, head string) (external.LinearState, error) {
				return stateFor(head), nil
			}}
		}
		env := newSubmitTestService(t, submitTestServiceOptions{ext: ext})
		submitRegisterTarget(t, env, "main", base)
		env.gh.setBranch("train/main/1", seg1)
		resp, err := env.svc.Submit(context.Background(), SubmitRequest{
			Target: "main", Branch: "train/main/1", Head: seg1, Base: base, RequestedBy: "dev",
		})
		if err != nil {
			t.Fatalf("seeding first segment: %v", err)
		}
		return env, resp.SegmentID
	}
	assertRejectedState := func(t *testing.T, env *submitTestEnv, wantSegments, wantEvents int64, wantNextBase string) {
		t.Helper()
		if got := submitTestCount(t, env.db, "train_segments"); got != wantSegments {
			t.Errorf("segments = %d, want %d", got, wantSegments)
		}
		if got := len(submitStoredEvents(t, env.db, env.svc.repoKey(), "main")); int64(got) != wantEvents {
			t.Errorf("events = %d, want %d", got, wantEvents)
		}
		target, found, err := env.svc.store.targetByKey(env.db, env.svc.repoKey(), "main")
		if err != nil || !found {
			t.Fatalf("loading target: found=%v err=%v", found, err)
		}
		if target.TargetHead != base || target.NextBase != wantNextBase {
			t.Errorf("target head/next_base = %q/%q, want %q/%q", target.TargetHead, target.NextBase, base, wantNextBase)
		}
	}

	t.Run("normal rejects stale base without mutation", func(t *testing.T) {
		env, _ := seedFirst(t, nil)
		env.gh.setBranch("train/main/2", seg2)
		_, err := env.svc.Submit(context.Background(), SubmitRequest{
			Target: "main", Branch: "train/main/2", Head: seg2, Base: base, RequestedBy: "dev",
		})
		perr := submitCheckProblem(t, err, http.StatusConflict, errorCodeConflict)
		if perr.Title != "base is stale" || perr.Detail != "base must equal next_base" {
			t.Errorf("problem = %q/%q, want base is stale / base must equal next_base", perr.Title, perr.Detail)
		}
		if got := submitExtString(t, perr.Extensions, "next_base"); got != seg1 {
			t.Errorf("next_base = %q, want %q", got, seg1)
		}
		if got := submitExtString(t, perr.Extensions, "current_target_head"); got != base {
			t.Errorf("current_target_head = %q, want %q", got, base)
		}
		assertRejectedState(t, env, 1, 1, seg1)
	})

	for _, tc := range []struct {
		name   string
		state  external.LinearState
		head   string
		title  string
		detail string
	}{
		{name: "urgent rejects non descendant with open queue insert points", state: external.LinearNotDescendant, head: other, title: "head is not a linear descendant of base", detail: "base must be an ancestor of head"},
		{name: "urgent rejects merge commit with open queue insert points", state: external.LinearMergeCommit, head: mergeHead, title: "history contains a merge commit", detail: "base..head must not contain merge commits"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, _ := seedFirst(t, func(head string) external.LinearState {
				if head == tc.head {
					return tc.state
				}
				return external.LinearOK
			})
			env.gh.setBranch("train/main/urgent", tc.head)
			_, err := env.svc.Submit(context.Background(), SubmitRequest{
				Target: "main", Branch: "train/main/urgent", Head: tc.head, Base: seg1,
				RequestedBy: "dev", Mode: "urgent", Reason: "hotfix",
			})
			perr := submitCheckProblem(t, err, http.StatusConflict, errorCodeConflict)
			if perr.Title != tc.title || perr.Detail != tc.detail {
				t.Errorf("problem = %q/%q, want %q/%q", perr.Title, perr.Detail, tc.title, tc.detail)
			}
			if got := submitExtString(t, perr.Extensions, "next_base"); got != seg1 {
				t.Errorf("next_base = %q, want %q", got, seg1)
			}
			if points := submitExtStrings(t, perr.Extensions, "insert_points"); !submitStringsEqual(points, []string{base, seg1}) {
				t.Errorf("insert_points = %v, want [%s %s]", points, base, seg1)
			}
			assertRejectedState(t, env, 1, 1, seg1)
		})
	}

	t.Run("urgent accepts target head insert point with open queue", func(t *testing.T) {
		env, segID := seedFirst(t, nil)
		env.gh.setBranch("train/main/urgent", urgentHead)
		resp, err := env.svc.Submit(context.Background(), SubmitRequest{
			Target: "main", Branch: "train/main/urgent", Head: urgentHead, Base: base,
			RequestedBy: "dev", Mode: "urgent", Reason: "hotfix",
		})
		if err != nil {
			t.Fatalf("urgent submit: %v", err)
		}
		if resp.State != "accepted" || resp.Position != 1 || !submitInt64Equal(resp.VoidedSegments, []int64{segID}) {
			t.Errorf("response = %+v, want accepted position 1 voided [%d]", resp, segID)
		}
		target, found, err := env.svc.store.targetByKey(env.db, env.svc.repoKey(), "main")
		if err != nil || !found {
			t.Fatalf("loading target: found=%v err=%v", found, err)
		}
		if target.TargetHead != base || target.NextBase != urgentHead {
			t.Errorf("target head/next_base = %q/%q, want %q/%q", target.TargetHead, target.NextBase, base, urgentHead)
		}
		if got := submitTestCount(t, env.db, "train_segments"); got != 2 {
			t.Errorf("segments = %d, want 2", got)
		}
	})
}
