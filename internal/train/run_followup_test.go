package train

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	github "github.com/wangzw/devflow/internal/external/github/rest"
)

const rfHang = 5 * time.Second

type rfLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *rfLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *rfLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func rfLogLines(logs *rfLogBuffer) []string {
	text := strings.TrimSpace(logs.String())
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

func rfLogCount(logs *rfLogBuffer, level, contains string) int {
	count := 0
	for _, line := range rfLogLines(logs) {
		if strings.Contains(line, "level="+level) && strings.Contains(line, contains) {
			count++
		}
	}
	return count
}

type rfTimer struct {
	at time.Time
	ch chan time.Time
}

type rfClock struct {
	mu      sync.Mutex
	now     time.Time
	timers  []*rfTimer
	afterCh chan time.Duration
}

func newRFClock(now time.Time) *rfClock {
	return &rfClock{now: now.UTC(), afterCh: make(chan time.Duration, 32)}
}

func (c *rfClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now.UTC()
}

func (c *rfClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	c.mu.Lock()
	if d <= 0 {
		ch <- c.now
	} else {
		c.timers = append(c.timers, &rfTimer{at: c.now.Add(d), ch: ch})
	}
	c.mu.Unlock()
	select {
	case c.afterCh <- d:
	default:
	}
	return ch
}

func (c *rfClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	now := c.now
	remaining := c.timers[:0]
	var ready []*rfTimer
	for _, timer := range c.timers {
		if !timer.at.After(now) {
			ready = append(ready, timer)
			continue
		}
		remaining = append(remaining, timer)
	}
	c.timers = remaining
	c.mu.Unlock()
	for _, timer := range ready {
		timer.ch <- now
	}
}

func (c *rfClock) waitForAfter(t *testing.T) time.Duration {
	t.Helper()
	select {
	case d := <-c.afterCh:
		return d
	case <-time.After(rfHang):
		t.Fatal("timed out waiting for clock.After")
		return 0
	}
}

var _ clock.Clock = (*rfClock)(nil)

type rfAttemptKey struct {
	RunID   int64
	Attempt int
}

type rfRunRef struct {
	RunID   int64
	Attempt int
}

type rfWorkflowRunsCall struct {
	SHA    string
	Filter github.RunFilter
}

type rfCheckRunsCall struct {
	SHA    string
	Filter github.CheckFilter
}

type rfClient struct {
	*lcGitHub

	mu               sync.Mutex
	attempts         map[rfAttemptKey]github.WorkflowRun
	attemptErrs      map[rfAttemptKey]error
	attemptHook      func(ctx context.Context, runID int64, attempt int) (github.WorkflowRun, error, bool)
	attemptCalls     []rfRunRef
	workflowRunHook  func(ctx context.Context, sha string, filter github.RunFilter) ([]github.WorkflowRun, error, bool)
	workflowRunCalls []rfWorkflowRunsCall
	checkRunHook     func(ctx context.Context, sha string, filter github.CheckFilter) ([]github.CheckRun, error, bool)
	checkRunCalls    []rfCheckRunsCall
	requiredHook     func(ctx context.Context, target string) (github.RequiredChecks, error, bool)
	requiredCalls    []string
}

func newRFClient(gh *lcGitHub) *rfClient {
	return &rfClient{
		lcGitHub:    gh,
		attempts:    make(map[rfAttemptKey]github.WorkflowRun),
		attemptErrs: make(map[rfAttemptKey]error),
	}
}

func (c *rfClient) setAttempt(runID int64, attempt int, run github.WorkflowRun) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.attempts[rfAttemptKey{RunID: runID, Attempt: attempt}] = run
}

func (c *rfClient) setAttemptError(runID int64, attempt int, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.attemptErrs[rfAttemptKey{RunID: runID, Attempt: attempt}] = err
}

func (c *rfClient) setAttemptHook(hook func(ctx context.Context, runID int64, attempt int) (github.WorkflowRun, error, bool)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.attemptHook = hook
}

func (c *rfClient) setWorkflowRunsHook(hook func(ctx context.Context, sha string, filter github.RunFilter) ([]github.WorkflowRun, error, bool)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.workflowRunHook = hook
}

func (c *rfClient) setCheckRunsHook(hook func(ctx context.Context, sha string, filter github.CheckFilter) ([]github.CheckRun, error, bool)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.checkRunHook = hook
}

func (c *rfClient) attemptCallsSnapshot() []rfRunRef {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]rfRunRef(nil), c.attemptCalls...)
}

func (c *rfClient) workflowRunsCallsSnapshot() []rfWorkflowRunsCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]rfWorkflowRunsCall, len(c.workflowRunCalls))
	for i, call := range c.workflowRunCalls {
		call.Filter = rfCopyRunFilter(call.Filter)
		out[i] = call
	}
	return out
}

func (c *rfClient) checkRunsCallsSnapshot() []rfCheckRunsCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]rfCheckRunsCall, len(c.checkRunCalls))
	for i, call := range c.checkRunCalls {
		call.Filter = rfCopyCheckFilter(call.Filter)
		out[i] = call
	}
	return out
}

func (c *rfClient) requiredCallsSnapshot() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.requiredCalls...)
}

func (c *rfClient) WorkflowRunAttempt(ctx context.Context, runID int64, attempt int) (github.WorkflowRun, error) {
	c.mu.Lock()
	c.attemptCalls = append(c.attemptCalls, rfRunRef{RunID: runID, Attempt: attempt})
	hook := c.attemptHook
	key := rfAttemptKey{RunID: runID, Attempt: attempt}
	run, ok := c.attempts[key]
	err := c.attemptErrs[key]
	c.mu.Unlock()
	if hook != nil {
		if hookedRun, hookedErr, handled := hook(ctx, runID, attempt); handled {
			return hookedRun, hookedErr
		}
	}
	if err != nil {
		return github.WorkflowRun{}, err
	}
	if ok {
		return run, nil
	}
	gh := c.lcGitHub
	gh.mu.Lock()
	defer gh.mu.Unlock()
	for _, runs := range gh.workflowRuns {
		for _, candidate := range runs {
			if candidate.ID == runID && candidate.RunAttempt == attempt {
				return candidate, nil
			}
		}
	}
	return github.WorkflowRun{}, &github.Error{Kind: github.NotFound, Status: 404, Message: fmt.Sprintf("run %d attempt %d not found", runID, attempt)}
}

func (c *rfClient) WorkflowRuns(ctx context.Context, sha string, filter github.RunFilter) ([]github.WorkflowRun, error) {
	c.mu.Lock()
	c.workflowRunCalls = append(c.workflowRunCalls, rfWorkflowRunsCall{SHA: sha, Filter: rfCopyRunFilter(filter)})
	hook := c.workflowRunHook
	c.mu.Unlock()
	if hook != nil {
		if runs, err, handled := hook(ctx, sha, filter); handled {
			return runs, err
		}
	}
	runs, err := c.lcGitHub.WorkflowRuns(ctx, sha, filter)
	if err != nil {
		return nil, err
	}
	return rfFilterWorkflowRuns(runs, filter), nil
}

func (c *rfClient) CheckRuns(ctx context.Context, sha string, filter github.CheckFilter) ([]github.CheckRun, error) {
	c.mu.Lock()
	c.checkRunCalls = append(c.checkRunCalls, rfCheckRunsCall{SHA: sha, Filter: rfCopyCheckFilter(filter)})
	hook := c.checkRunHook
	c.mu.Unlock()
	if hook != nil {
		if runs, err, handled := hook(ctx, sha, filter); handled {
			return runs, err
		}
	}
	runs, err := c.lcGitHub.CheckRuns(ctx, sha, filter)
	if err != nil {
		return nil, err
	}
	if len(filter.Checks) == 0 {
		return runs, nil
	}
	filtered := make([]github.CheckRun, 0, len(runs))
	for _, run := range runs {
		for _, want := range filter.Checks {
			if run.Name == want.Context && (want.AppID == 0 || run.AppID == want.AppID) {
				filtered = append(filtered, run)
				break
			}
		}
	}
	return filtered, nil
}

func (c *rfClient) RequiredChecks(ctx context.Context, target string) (github.RequiredChecks, error) {
	c.mu.Lock()
	c.requiredCalls = append(c.requiredCalls, target)
	hook := c.requiredHook
	c.mu.Unlock()
	if hook != nil {
		if required, err, handled := hook(ctx, target); handled {
			return required, err
		}
	}
	return c.lcGitHub.RequiredChecks(ctx, target)
}

var _ github.Client = (*rfClient)(nil)

func rfCopyRunFilter(filter github.RunFilter) github.RunFilter {
	out := filter
	out.PullRequests = append([]int(nil), filter.PullRequests...)
	out.Events = append([]string(nil), filter.Events...)
	out.CheckSuites = append([]int64(nil), filter.CheckSuites...)
	return out
}

func rfCopyCheckFilter(filter github.CheckFilter) github.CheckFilter {
	out := filter
	out.Checks = append([]github.RequiredCheck(nil), filter.Checks...)
	return out
}

func rfContainsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func rfContainsInt64(values []int64, want int64) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func rfIntersectsInt(values []int, want []int) bool {
	for _, value := range values {
		for _, candidate := range want {
			if value == candidate {
				return true
			}
		}
	}
	return false
}

func rfFilterWorkflowRuns(runs []github.WorkflowRun, filter github.RunFilter) []github.WorkflowRun {
	out := make([]github.WorkflowRun, 0, len(runs))
	for _, run := range runs {
		if len(filter.Events) > 0 && !rfContainsString(filter.Events, run.Event) {
			continue
		}
		if len(filter.CheckSuites) > 0 && !rfContainsInt64(filter.CheckSuites, run.CheckSuiteID) {
			continue
		}
		if len(filter.PullRequests) > 0 && !rfIntersectsInt(run.PullRequests, filter.PullRequests) {
			continue
		}
		out = append(out, run)
	}
	return out
}

type rfEnv struct {
	*lcEnv
	client   *rfClient
	logs     *rfLogBuffer
	clock    *rfClock
	follower *runFollower
}

var rfRunIDSeq atomic.Int64

func wrapRFEnv(t *testing.T, env *lcEnv) *rfEnv {
	t.Helper()
	client := newRFClient(env.gh)
	env.svc.githubClient = client
	clock := newRFClock(env.now)
	env.svc.clock = clock
	logs := &rfLogBuffer{}
	logger := slog.New(slog.NewTextHandler(logs, nil))
	env.svc.logger = logger
	follower := newRunFollower(env.svc)
	follower.logger = logger
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), rfHang)
		defer cancel()
		_ = follower.Stop(ctx)
	})
	return &rfEnv{lcEnv: env, client: client, logs: logs, clock: clock, follower: follower}
}

func newRFEnv(t *testing.T, configure func(*Config)) *rfEnv {
	t.Helper()
	env := newIsolatedLCEnv(t, 7, func(cfg *Config, _ *lcGitHub) {
		if configure != nil {
			configure(cfg)
		}
	}, newStoreTestDB(t))
	return wrapRFEnv(t, env)
}

// withIsolatedRuntimeSeams runs fn with runtimeSeams replaced by the skeleton
// and check lifecycle baseline so Service.New never picks up sibling units'
// init hooks, then restores the caller's seams before returning and again on
// test cleanup.
func withIsolatedRuntimeSeams(t *testing.T, fn func()) {
	t.Helper()
	saved := runtimeSeams
	runtimeSeams = checkSeamsBaselineSeams()
	t.Cleanup(func() { runtimeSeams = saved })
	defer func() { runtimeSeams = saved }()
	fn()
}

func newIsolatedLCEnv(t *testing.T, projectID external.ProjectID, mutate func(*Config, *lcGitHub), db *gorm.DB) *lcEnv {
	t.Helper()
	var env *lcEnv
	withIsolatedRuntimeSeams(t, func() {
		env = newLCEnvWith(t, projectID, mutate, db)
	})
	return env
}

// installSiblingInitHookSpy installs simulated sibling init hooks such as
// #378's newPostCommitHooks and returns a counter of sibling hook calls.
func installSiblingInitHookSpy(t *testing.T) *int {
	t.Helper()
	saved := runtimeSeams
	calls := new(int)
	seams := runtimeTestSkeletonSeams()
	seams.registerCheckActions = func(*Service, failureArbiterRuntime, actionRuntime) { (*calls)++ }
	seams.newArbiter = func(*Service) failureArbiterRuntime {
		(*calls)++
		return &seamTestArbiter{}
	}
	seams.newActionExecutor = func(*Service) actionRuntime {
		(*calls)++
		return &seamTestAction{}
	}
	seams.newCleanupLoop = func(*Service) backgroundService {
		(*calls)++
		return &cleanupTestBackground{}
	}
	seams.newCapacityPoller = func(*Service, failureArbiterRuntime) backgroundService {
		(*calls)++
		return &cleanupTestBackground{}
	}
	seams.newRunFollower = func(*Service) backgroundService {
		(*calls)++
		return &cleanupTestBackground{}
	}
	seams.newStatusSource = func(*Service) statusSource {
		(*calls)++
		return &seamTestStatus{}
	}
	seams.newPostCommitHooks = func(*Service, failureArbiterRuntime, actionRuntime) runtimePostCommitHooks {
		(*calls)++
		return runtimePostCommitHooks{
			Voided:        seamTestVoidedHook{},
			Pending:       seamTestPendingHook{},
			TargetMissing: seamTestTargetMissingHook{},
			Landed:        seamTestLandedHook{},
		}
	}
	seams.newTickExtension = func(*Service, failureArbiterRuntime, actionRuntime) tickExtension {
		(*calls)++
		return seamTestExtension{}
	}
	runtimeSeams = seams
	t.Cleanup(func() { runtimeSeams = saved })
	return calls
}

func rfTimePtr(t time.Time) *time.Time {
	u := t.UTC()
	return &u
}

func (e *rfEnv) seedRun(segmentID int64, row runRow) runRow {
	e.t.Helper()
	row.Repo = e.repo
	row.SegmentID = segmentID
	if row.GitHubRunID == 0 {
		row.GitHubRunID = 7500 + rfRunIDSeq.Add(1)
	}
	if row.RunAttempt == 0 {
		row.RunAttempt = 1
	}
	if row.URL == "" {
		row.URL = fmt.Sprintf("https://example.test/runs/%d/%d", row.GitHubRunID, row.RunAttempt)
	}
	if err := e.st.insertRun(e.db, &row); err != nil {
		e.t.Fatalf("inserting run %d attempt %d: %v", row.GitHubRunID, row.RunAttempt, err)
	}
	return row
}

func (e *rfEnv) loadRun(id int64) runRow {
	e.t.Helper()
	row, found, err := e.st.runByID(e.db, e.repo, id)
	if err != nil || !found {
		e.t.Fatalf("loading run %d: found=%v err=%v", id, found, err)
	}
	return row
}

func (e *rfEnv) allRuns() []runRow {
	e.t.Helper()
	var rows []runRow
	if err := e.db.Table("train_runs").Where("repo = ?", e.repo).Order("id ASC").Find(&rows).Error; err != nil {
		e.t.Fatalf("listing runs: %v", err)
	}
	for i := range rows {
		rows[i] = canonicalRun(rows[i])
	}
	return rows
}

func (e *rfEnv) allCheckRuns() []checkRunRow {
	e.t.Helper()
	var rows []checkRunRow
	if err := e.db.Table("train_check_runs").Where("repo = ?", e.repo).Order("id ASC").Find(&rows).Error; err != nil {
		e.t.Fatalf("listing check runs: %v", err)
	}
	for i := range rows {
		rows[i] = canonicalCheckRun(rows[i])
	}
	return rows
}

func (e *rfEnv) eventsOfType(target, typ string) []Event {
	e.t.Helper()
	events, err := e.st.eventsAfter(e.db, e.repo, target, 0, 0, 0)
	if err != nil {
		e.t.Fatalf("reading events: %v", err)
	}
	out := make([]Event, 0)
	for _, event := range events {
		if event.Type == typ {
			out = append(out, event)
		}
	}
	return out
}

func (e *rfEnv) cancelRunActions(segmentID int64) []actionRow {
	e.t.Helper()
	out := make([]actionRow, 0)
	for _, row := range e.actions() {
		if row.Kind != actionKindCancelRun {
			continue
		}
		var intent cancelRunIntent
		if err := json.Unmarshal([]byte(row.Intent), &intent); err != nil {
			continue
		}
		if segmentID == 0 || intent.SegmentID == segmentID {
			out = append(out, row)
		}
	}
	return out
}

func (e *rfEnv) seedVoidedSegmentAt(branch, head string, checkPR *int, ended time.Time) segmentRow {
	e.t.Helper()
	endedCopy := ended
	return e.seedSegment(branch, head, "segment", checkStateVoided, checkPR, func(row *segmentRow) {
		row.AcceptedAt = ended.Add(-2 * time.Minute)
		row.Ended = &endedCopy
	})
}

func (e *rfEnv) seedRequiredUnitSuite(seg segmentRow, suiteID int64) {
	e.t.Helper()
	e.gh.setRequired(e.target, github.RequiredCheck{Context: "unit", AppID: 1})
	e.gh.setCheckRuns(seg.Head, github.CheckRun{
		ID: suiteID*10 + 1, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success",
		CheckSuiteID: suiteID, HeadSHA: seg.Head,
	})
}

func (e *rfEnv) insertCloseCheckRequestAction(seg segmentRow, number int, created time.Time) {
	e.t.Helper()
	intent := actionIntent{
		Kind: actionKindCloseCheckRequest, Target: seg.Target, SegmentID: seg.ID,
		Number: number, Branch: seg.Branch, Head: seg.Head,
	}
	raw, err := json.Marshal(intent)
	if err != nil {
		e.t.Fatalf("encoding close_check_request intent: %v", err)
	}
	if _, err := e.st.insertAction(e.db, actionRow{
		Repo: e.repo, Target: seg.Target, Kind: actionKindCloseCheckRequest,
		Intent: string(raw), Status: string(actionPending), Created: created,
	}); err != nil {
		e.t.Fatalf("inserting close_check_request action: %v", err)
	}
}

func (e *rfEnv) insertCancelRunAction(seg segmentRow, runID int64, status string, created time.Time) {
	e.t.Helper()
	raw, err := json.Marshal(cancelRunIntent{RunID: runID, SegmentID: seg.ID})
	if err != nil {
		e.t.Fatalf("encoding cancel_run intent: %v", err)
	}
	if _, err := e.st.insertAction(e.db, actionRow{
		Repo: e.repo, Target: seg.Target, Kind: actionKindCancelRun,
		Intent: string(raw), Status: status, Created: created,
	}); err != nil {
		e.t.Fatalf("inserting cancel_run action: %v", err)
	}
}

func rfAttemptRun(runID int64, attempt int, status, conclusion string, started, updated time.Time, url string) github.WorkflowRun {
	if url == "" {
		url = fmt.Sprintf("https://example.test/runs/%d/%d", runID, attempt)
	}
	return github.WorkflowRun{
		ID:         runID,
		Name:       "ci",
		Event:      "pull_request",
		Status:     status,
		Conclusion: conclusion,
		RunAttempt: attempt,
		StartedAt:  started,
		UpdatedAt:  updated,
		URL:        url,
	}
}

func rfLookupRun(id int64, event, head, branch string, suiteID int64, attempt int, status, conclusion string, started, updated time.Time) github.WorkflowRun {
	return github.WorkflowRun{
		ID: id, Name: "ci", Event: event, Status: status, Conclusion: conclusion,
		HeadSHA: head, HeadBranch: branch, CheckSuiteID: suiteID, RunAttempt: attempt,
		StartedAt: started, UpdatedAt: updated,
		URL: fmt.Sprintf("https://example.test/runs/%d/%d", id, attempt),
	}
}

func rfWaitSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(rfHang):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func rfWaitGoroutineGone(t *testing.T, name string) {
	t.Helper()
	deadline := time.Now().Add(rfHang)
	for {
		buf := make([]byte, 1<<20)
		n := runtime.Stack(buf, true)
		if !strings.Contains(string(buf[:n]), name) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("goroutine containing %q is still running", name)
		}
		time.Sleep(time.Millisecond)
	}
}

type rfPendingHook struct {
	mu      sync.Mutex
	actions []int64
}

func (h *rfPendingHook) PendingActions(_ context.Context, _ string, actionIDs []int64) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.actions = append(h.actions, actionIDs...)
	return nil
}

func (h *rfPendingHook) snapshot() []int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]int64(nil), h.actions...)
}

func TestRunFollowupIntervalAndAnchor(t *testing.T) {
	const poll = 20 * time.Second
	cases := []struct {
		name    string
		elapsed time.Duration
		poll    time.Duration
		want    time.Duration
	}{
		{name: "minimum poll interval", elapsed: time.Minute, poll: poll, want: poll},
		{name: "ten percent of elapsed", elapsed: 500 * time.Second, poll: poll, want: 50 * time.Second},
		{name: "maximum ten minutes", elapsed: 2 * time.Hour, poll: poll, want: runFollowupMaxInterval},
		{name: "poll interval above maximum", elapsed: time.Hour, poll: 15 * time.Minute, want: 15 * time.Minute},
	}
	base := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := followupInterval(base, base.Add(tc.elapsed), tc.poll); got != tc.want {
				t.Fatalf("followupInterval(%v, %v) = %v, want %v", tc.elapsed, tc.poll, got, tc.want)
			}
		})
	}
	anchor := base.Add(3 * time.Minute)
	if got := followupAnchor(runFollowupCandidate{AcceptedAt: anchor}); !got.Equal(anchor) {
		t.Fatalf("anchor without start = %v, want %v", got, anchor)
	}
	started := base.Add(time.Minute)
	if got := followupAnchor(runFollowupCandidate{Started: &started, AcceptedAt: anchor}); !got.Equal(started) {
		t.Fatalf("anchor with start = %v, want %v", got, started)
	}
	if followupExpired(base, base.Add(runFollowupTrackAge-time.Second)) {
		t.Fatal("followupExpired before 24h = true")
	}
	if !followupExpired(base, base.Add(runFollowupTrackAge)) {
		t.Fatal("followupExpired at 24h = false")
	}
	if segmentLookupExpired(base, base.Add(runFollowupLookupWindow)) {
		t.Fatal("segmentLookupExpired at boundary = true")
	}
	if !segmentLookupExpired(base, base.Add(runFollowupLookupWindow+time.Second)) {
		t.Fatal("segmentLookupExpired after boundary = false")
	}
	if got := decodeRunFailureList(`["unit","lint"]`); !slices.Equal(got, []string{"unit", "lint"}) {
		t.Fatalf("decodeRunFailureList valid = %v", got)
	}
	for _, raw := range []string{"", "not-json", "null"} {
		if got := decodeRunFailureList(raw); len(got) != 0 {
			t.Fatalf("decodeRunFailureList(%q) = %v, want empty", raw, got)
		}
	}
}

// TestRunFollowupRecordsRunEndsAndDrafts checks open runs are backfilled with
// their own attempt result, verdict classification, stored failure lists and
// run_finished event payloads.
func TestRunFollowupRecordsRunEndsAndDrafts(t *testing.T) {
	t.Run("failed segment run finishes failure", func(t *testing.T) {
		env := newRFEnv(t, nil)
		env.seedTarget(nil)
		seg := env.seedSegment("train/main/after-decision-failed", "head-failed", "segment", "failed", nil, func(row *segmentRow) {
			row.AcceptedAt = lcBaseTime.Add(-20 * time.Minute)
			row.Ended = rfTimePtr(lcBaseTime.Add(-10 * time.Minute))
		})
		run := env.seedRun(seg.ID, runRow{
			GitHubRunID: 7001,
			Started:     rfTimePtr(lcBaseTime.Add(-15 * time.Minute)),
			FailedJobs:  `["unit"]`,
			FailedTests: `["TestA"]`,
		})
		attempt := rfAttemptRun(7001, 1, "completed", "failure", lcBaseTime.Add(-15*time.Minute), lcBaseTime.Add(-5*time.Minute), run.URL)
		env.client.setAttempt(7001, 1, attempt)
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("runRound() error = %v, want nil", err)
		}
		got := env.loadRun(run.ID)
		if got.Ended == nil || !got.Ended.Equal(lcBaseTime.Add(-5*time.Minute)) {
			t.Fatalf("run ended = %v, want %v", got.Ended, lcBaseTime.Add(-5*time.Minute))
		}
		if got.Verdict != checkVerdictFailed || got.Conclusion != "failure" {
			t.Fatalf("run verdict/conclusion = %q/%q, want failed/failure", got.Verdict, got.Conclusion)
		}
		if got.FailedJobs != `["unit"]` || got.FailedTests != `["TestA"]` {
			t.Fatalf("stored failures = %q/%q, want unchanged", got.FailedJobs, got.FailedTests)
		}
		if calls := env.client.checkRunsCallsSnapshot(); len(calls) != 0 {
			t.Fatalf("CheckRuns calls = %+v, want none without check-run rows", calls)
		}
		calls := env.client.attemptCallsSnapshot()
		if len(calls) != 1 || calls[0] != (rfRunRef{RunID: 7001, Attempt: 1}) {
			t.Fatalf("attempt calls = %+v, want one 7001 attempt 1", calls)
		}
		events := env.eventsOfType("main", "run_finished")
		if len(events) != 1 {
			t.Fatalf("run_finished events = %d, want 1", len(events))
		}
		event := events[0]
		if event.RunID != 7001 || event.Verdict != checkVerdictFailed || event.Conclusion != "failure" ||
			!event.EndedAt.Equal(lcBaseTime.Add(-5*time.Minute)) || !event.StartedAt.Equal(lcBaseTime.Add(-15*time.Minute)) ||
			event.SegmentID != seg.ID || event.Target != "main" || event.RunURL != run.URL {
			t.Fatalf("run_finished event = %+v, want run 7001 failed failure", event)
		}
		if len(event.FailedJobs) != 1 || event.FailedJobs[0] != "unit" || len(event.FailedTests) != 1 || event.FailedTests[0] != "TestA" {
			t.Fatalf("run_finished failure lists = %v/%v, want unit/TestA", event.FailedJobs, event.FailedTests)
		}
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("second runRound() error = %v", err)
		}
		if events := env.eventsOfType("main", "run_finished"); len(events) != 1 {
			t.Fatalf("run_finished events after second round = %d, want still 1", len(events))
		}
		if calls := env.client.attemptCallsSnapshot(); len(calls) != 1 {
			t.Fatalf("attempt calls after second round = %+v, want still 1", calls)
		}
	})

	t.Run("verdict classification", func(t *testing.T) {
		cases := []struct {
			conclusion string
			want       string
		}{
			{conclusion: "success", want: checkVerdictPassed},
			{conclusion: "failure", want: checkVerdictFailed},
			{conclusion: "neutral", want: checkVerdictOther},
			{conclusion: "skipped", want: checkVerdictOther},
			{conclusion: "weird", want: checkVerdictOther},
		}
		for _, tc := range cases {
			t.Run(tc.conclusion, func(t *testing.T) {
				env := newRFEnv(t, nil)
				env.seedTarget(nil)
				seg := env.seedSegment("train/main/verdict-"+tc.conclusion, "head-verdict", "segment", "failed", nil, func(row *segmentRow) {
					row.AcceptedAt = lcBaseTime.Add(-20 * time.Minute)
					row.Ended = rfTimePtr(lcBaseTime.Add(-10 * time.Minute))
				})
				run := env.seedRun(seg.ID, runRow{
					GitHubRunID: 7002,
					Started:     rfTimePtr(lcBaseTime.Add(-15 * time.Minute)),
				})
				attempt := rfAttemptRun(7002, 1, "completed", tc.conclusion, lcBaseTime.Add(-15*time.Minute), lcBaseTime.Add(-5*time.Minute), run.URL)
				env.client.setAttempt(7002, 1, attempt)
				if err := env.follower.runRound(context.Background()); err != nil {
					t.Fatalf("runRound() error = %v", err)
				}
				got := env.loadRun(run.ID)
				if got.Verdict != tc.want || got.Conclusion != tc.conclusion {
					t.Fatalf("verdict/conclusion = %q/%q, want %q/%q", got.Verdict, got.Conclusion, tc.want, tc.conclusion)
				}
				events := env.eventsOfType("main", "run_finished")
				if len(events) != 1 || events[0].Verdict != tc.want || events[0].Conclusion != tc.conclusion {
					t.Fatalf("run_finished events = %+v, want one %q", events, tc.want)
				}
				if events[0].FailedJobs == nil || events[0].FailedTests == nil || len(events[0].FailedJobs) != 0 || len(events[0].FailedTests) != 0 {
					t.Fatalf("empty failure lists = %#v/%#v, want empty non-nil", events[0].FailedJobs, events[0].FailedTests)
				}
			})
		}
	})

	t.Run("retry attempt uses its own end time", func(t *testing.T) {
		env := newRFEnv(t, nil)
		env.seedTarget(nil)
		seg := env.seedSegment("train/main/after-decision-attempt", "head-attempt", "segment", "failed", nil, func(row *segmentRow) {
			row.AcceptedAt = lcBaseTime.Add(-20 * time.Minute)
			row.Ended = rfTimePtr(lcBaseTime.Add(-time.Minute))
		})
		attempt1 := env.seedRun(seg.ID, runRow{
			GitHubRunID: 7100,
			RunAttempt:  1,
			Started:     rfTimePtr(lcBaseTime.Add(-15 * time.Minute)),
		})
		attempt2End := lcBaseTime.Add(-2 * time.Minute)
		attempt2 := env.seedRun(seg.ID, runRow{
			GitHubRunID: 7100,
			RunAttempt:  2,
			Started:     rfTimePtr(lcBaseTime.Add(-10 * time.Minute)),
			Ended:       &attempt2End,
			Verdict:     checkVerdictPassed,
			Conclusion:  "success",
		})
		env.client.setAttempt(7100, 1, rfAttemptRun(7100, 1, "completed", "failure", lcBaseTime.Add(-15*time.Minute), lcBaseTime.Add(-4*time.Minute), attempt1.URL))
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("runRound() error = %v", err)
		}
		got1 := env.loadRun(attempt1.ID)
		if got1.Ended == nil || !got1.Ended.Equal(lcBaseTime.Add(-4*time.Minute)) || got1.Verdict != checkVerdictFailed || got1.Conclusion != "failure" {
			t.Fatalf("attempt 1 = ended %v verdict %q conclusion %q, want its own failure end", got1.Ended, got1.Verdict, got1.Conclusion)
		}
		got2 := env.loadRun(attempt2.ID)
		if got2.Ended == nil || !got2.Ended.Equal(attempt2End) || got2.Verdict != checkVerdictPassed || got2.Conclusion != "success" {
			t.Fatalf("attempt 2 changed to ended %v verdict %q conclusion %q", got2.Ended, got2.Verdict, got2.Conclusion)
		}
		calls := env.client.attemptCallsSnapshot()
		if len(calls) != 1 || calls[0] != (rfRunRef{RunID: 7100, Attempt: 1}) {
			t.Fatalf("attempt calls = %+v, want only attempt 1", calls)
		}
		events := env.eventsOfType("main", "run_finished")
		if len(events) != 1 || events[0].RunID != 7100 || !events[0].EndedAt.Equal(lcBaseTime.Add(-4*time.Minute)) {
			t.Fatalf("run_finished events = %+v, want one attempt 1 end", events)
		}
	})

	t.Run("attempt two run without end is backfilled by its own attempt", func(t *testing.T) {
		env := newRFEnv(t, nil)
		env.seedTarget(nil)
		seg := env.seedSegment("train/main/after-decision-attempt-two", "head-attempt-two", "segment", "failed", nil, func(row *segmentRow) {
			row.AcceptedAt = lcBaseTime.Add(-20 * time.Minute)
			row.Ended = rfTimePtr(lcBaseTime.Add(-10 * time.Minute))
		})
		started := lcBaseTime.Add(-12 * time.Minute)
		run := env.seedRun(seg.ID, runRow{
			GitHubRunID: 7260,
			RunAttempt:  2,
			Started:     rfTimePtr(started),
			FailedJobs:  `["unit"]`,
			FailedTests: `["TestAttemptTwo"]`,
		})
		ended := lcBaseTime.Add(-3 * time.Minute)
		env.client.setAttempt(7260, 2, rfAttemptRun(7260, 2, "completed", "success", started, ended, run.URL))
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("runRound() error = %v", err)
		}
		calls := env.client.attemptCallsSnapshot()
		if len(calls) != 1 || calls[0] != (rfRunRef{RunID: 7260, Attempt: 2}) {
			t.Fatalf("attempt calls = %+v, want only attempt 2", calls)
		}
		got := env.loadRun(run.ID)
		if got.Ended == nil || !got.Ended.Equal(ended) || got.Verdict != checkVerdictPassed || got.Conclusion != "success" {
			t.Fatalf("attempt 2 row = ended %v verdict %q conclusion %q, want %v passed success", got.Ended, got.Verdict, got.Conclusion, ended)
		}
		events := env.eventsOfType("main", "run_finished")
		if len(events) != 1 || events[0].RunID != 7260 || events[0].Verdict != checkVerdictPassed || !events[0].EndedAt.Equal(ended) {
			t.Fatalf("run_finished events = %+v, want one passed end for attempt 2", events)
		}
	})

	t.Run("older attempt tracked while segment checking", func(t *testing.T) {
		env := newRFEnv(t, nil)
		env.seedTarget(nil)
		seg := env.seedSegment("train/main/checking-old-attempt", "head-old-attempt", "segment", checkStateChecking, nil, nil)
		attempt1 := env.seedRun(seg.ID, runRow{
			GitHubRunID: 7200,
			RunAttempt:  1,
			Started:     rfTimePtr(lcBaseTime.Add(-15 * time.Minute)),
		})
		attempt2 := env.seedRun(seg.ID, runRow{
			GitHubRunID: 7200,
			RunAttempt:  2,
			Started:     rfTimePtr(lcBaseTime.Add(-5 * time.Minute)),
		})
		env.client.setAttempt(7200, 1, rfAttemptRun(7200, 1, "completed", "failure", lcBaseTime.Add(-15*time.Minute), lcBaseTime.Add(-4*time.Minute), attempt1.URL))
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("runRound() error = %v", err)
		}
		got1 := env.loadRun(attempt1.ID)
		if got1.Ended == nil || !got1.Ended.Equal(lcBaseTime.Add(-4*time.Minute)) || got1.Conclusion != "failure" {
			t.Fatalf("attempt 1 = %+v, want ended failure", got1)
		}
		got2 := env.loadRun(attempt2.ID)
		if got2.Ended != nil {
			t.Fatalf("attempt 2 ended = %v, want nil", got2.Ended)
		}
		calls := env.client.attemptCallsSnapshot()
		if len(calls) != 1 || calls[0] != (rfRunRef{RunID: 7200, Attempt: 1}) {
			t.Fatalf("attempt calls = %+v, want only attempt 1", calls)
		}
	})
}

// rfSeedInProgressCheckRun inserts one unfinished check-run row for a run.
func (e *rfEnv) seedInProgressCheckRun(run runRow, checkRunID int64, name string, started time.Time) {
	e.t.Helper()
	if err := e.st.insertCheckRun(e.db, &checkRunRow{
		Repo: e.repo, RunID: &run.ID, SegmentID: run.SegmentID, CheckRunID: checkRunID,
		Name: name, AppID: 1, State: "in_progress", Started: rfTimePtr(started),
	}); err != nil {
		e.t.Fatalf("inserting check run %d: %v", checkRunID, err)
	}
}

func (e *rfEnv) seedCompletedCheckRun(run runRow, checkRunID int64, name, conclusion string, started, completed time.Time) {
	e.t.Helper()
	if err := e.st.insertCheckRun(e.db, &checkRunRow{
		Repo: e.repo, RunID: &run.ID, SegmentID: run.SegmentID, CheckRunID: checkRunID,
		Name: name, AppID: 1, State: "completed", Conclusion: conclusion, Started: rfTimePtr(started), Completed: rfTimePtr(completed),
	}); err != nil {
		e.t.Fatalf("inserting check run %d: %v", checkRunID, err)
	}
}

func TestRunFollowupFinishesCheckRuns(t *testing.T) {
	t.Run("finishes incomplete check run", func(t *testing.T) {
		env := newRFEnv(t, nil)
		env.seedTarget(nil)
		seg := env.seedVoidedSegmentAt("train/main/finish-checks", "head-finish-checks", nil, lcBaseTime.Add(-5*time.Minute))
		run := env.seedRun(seg.ID, runRow{GitHubRunID: 7003, Started: rfTimePtr(lcBaseTime.Add(-8 * time.Minute))})
		env.seedInProgressCheckRun(run, 6111, "unit", lcBaseTime.Add(-7*time.Minute))
		githubStarted := lcBaseTime.Add(-3 * time.Minute)
		completedAt := lcBaseTime.Add(-time.Minute)
		env.gh.setCheckRuns(seg.Head, github.CheckRun{
			ID: 6111, Name: "unit-renamed", AppID: 9, Status: "completed", Conclusion: "failure",
			CheckSuiteID: 8201, HeadSHA: seg.Head, StartedAt: githubStarted, CompletedAt: completedAt,
		})
		attempt := rfAttemptRun(7003, 1, "completed", "failure", lcBaseTime.Add(-8*time.Minute), completedAt, run.URL)
		attempt.HeadSHA = seg.Head
		env.client.setAttempt(7003, 1, attempt)
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("runRound() error = %v", err)
		}
		gotRun := env.loadRun(run.ID)
		if gotRun.Ended == nil || !gotRun.Ended.Equal(completedAt) || gotRun.Verdict != checkVerdictFailed || gotRun.Conclusion != "failure" {
			t.Fatalf("run = ended %v verdict %q conclusion %q, want %v failed failure", gotRun.Ended, gotRun.Verdict, gotRun.Conclusion, completedAt)
		}
		checks, err := env.st.checkRunsForRun(env.db, env.repo, run.ID)
		if err != nil || len(checks) != 1 {
			t.Fatalf("check runs = %+v err=%v, want one row", checks, err)
		}
		check := checks[0]
		if check.Completed == nil || !check.Completed.Equal(completedAt) || check.State != "completed" || check.Conclusion != "failure" {
			t.Fatalf("check run = %+v, want completed failure at %v", check, completedAt)
		}
		if check.Started == nil || !check.Started.Equal(githubStarted) {
			t.Fatalf("check run started = %v, want %v", check.Started, githubStarted)
		}
		if check.Name != "unit" || check.AppID != 1 || check.RunID == nil || *check.RunID != run.ID || check.SegmentID != seg.ID {
			t.Fatalf("check run identity = %+v, want preserved row", check)
		}
		calls := env.client.checkRunsCallsSnapshot()
		if len(calls) != 1 || calls[0].SHA != seg.Head || len(calls[0].Filter.Checks) != 0 {
			t.Fatalf("CheckRuns calls = %+v, want one unfiltered call for %s", calls, seg.Head)
		}
	})

	t.Run("skips read when all completed or no rows", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			seedDone bool
		}{{name: "all completed", seedDone: true}, {name: "no rows", seedDone: false}} {
			t.Run(tc.name, func(t *testing.T) {
				env := newRFEnv(t, nil)
				env.seedTarget(nil)
				seg := env.seedVoidedSegmentAt("train/main/skip-"+strings.ReplaceAll(tc.name, " ", "-"), "head-skip-"+strings.ReplaceAll(tc.name, " ", "-"), nil, lcBaseTime.Add(-5*time.Minute))
				completed := lcBaseTime.Add(-2 * time.Minute)
				started := lcBaseTime.Add(-7 * time.Minute)
				run := env.seedRun(seg.ID, runRow{GitHubRunID: 7011, Started: rfTimePtr(lcBaseTime.Add(-8 * time.Minute))})
				if tc.seedDone {
					env.seedCompletedCheckRun(run, 6120, "unit", "success", started, completed)
				}
				attempt := rfAttemptRun(7011, 1, "completed", "failure", lcBaseTime.Add(-8*time.Minute), completed, run.URL)
				attempt.HeadSHA = seg.Head
				env.client.setAttempt(7011, 1, attempt)
				if err := env.follower.runRound(context.Background()); err != nil {
					t.Fatalf("runRound() error = %v", err)
				}
				if calls := env.client.checkRunsCallsSnapshot(); len(calls) != 0 {
					t.Fatalf("CheckRuns calls = %+v, want none", calls)
				}
				got := env.loadRun(run.ID)
				if got.Ended == nil || !got.Ended.Equal(completed) || got.Verdict != checkVerdictFailed || got.Conclusion != "failure" {
					t.Fatalf("run = ended %v verdict %q conclusion %q, want backfilled failure end", got.Ended, got.Verdict, got.Conclusion)
				}
				checks := env.allCheckRuns()
				if tc.seedDone {
					if len(checks) != 1 || checks[0].Conclusion != "success" || checks[0].Completed == nil || !checks[0].Completed.Equal(completed) {
						t.Fatalf("completed check run changed = %+v", checks)
					}
				} else if len(checks) != 0 {
					t.Fatalf("check runs = %+v, want none", checks)
				}
			})
		}
	})

	t.Run("ignores extra and preserves completed", func(t *testing.T) {
		env := newRFEnv(t, nil)
		env.seedTarget(nil)
		seg := env.seedVoidedSegmentAt("train/main/preserve-completed", "head-preserve-completed", nil, lcBaseTime.Add(-5*time.Minute))
		run := env.seedRun(seg.ID, runRow{GitHubRunID: 7051, Started: rfTimePtr(lcBaseTime.Add(-8 * time.Minute))})
		oldStarted := lcBaseTime.Add(-9 * time.Minute)
		oldCompleted := lcBaseTime.Add(-6 * time.Minute)
		env.seedCompletedCheckRun(run, 6160, "unit", "success", oldStarted, oldCompleted)
		started := lcBaseTime.Add(-7 * time.Minute)
		env.seedInProgressCheckRun(run, 6161, "lint", started)
		completedAt := lcBaseTime.Add(-2 * time.Minute)
		env.gh.setCheckRuns(seg.Head,
			github.CheckRun{ID: 6160, Name: "renamed", AppID: 9, Status: "completed", Conclusion: "failure", CheckSuiteID: 8701, HeadSHA: seg.Head, StartedAt: completedAt, CompletedAt: completedAt},
			github.CheckRun{ID: 6161, Name: "lint", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 8701, HeadSHA: seg.Head, StartedAt: started, CompletedAt: completedAt},
			github.CheckRun{ID: 6162, Name: "extra", AppID: 1, Status: "completed", Conclusion: "failure", CheckSuiteID: 8701, HeadSHA: seg.Head, StartedAt: started, CompletedAt: completedAt},
		)
		attempt := rfAttemptRun(7051, 1, "completed", "failure", lcBaseTime.Add(-8*time.Minute), completedAt, run.URL)
		attempt.HeadSHA = seg.Head
		env.client.setAttempt(7051, 1, attempt)
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("runRound() error = %v", err)
		}
		checks := env.allCheckRuns()
		if len(checks) != 2 {
			t.Fatalf("check rows = %+v, want only the two stored rows", checks)
		}
		var preserved, updated checkRunRow
		for _, check := range checks {
			switch check.CheckRunID {
			case 6160:
				preserved = check
			case 6161:
				updated = check
			}
		}
		if preserved.Name != "unit" || preserved.AppID != 1 || preserved.State != "completed" || preserved.Conclusion != "success" ||
			preserved.Started == nil || !preserved.Started.Equal(oldStarted) || preserved.Completed == nil || !preserved.Completed.Equal(oldCompleted) {
			t.Fatalf("completed check run changed = %+v", preserved)
		}
		if updated.State != "completed" || updated.Conclusion != "success" || updated.Completed == nil || !updated.Completed.Equal(completedAt) {
			t.Fatalf("incomplete check run = %+v, want completed success at %v", updated, completedAt)
		}
	})

	t.Run("leaves other run incomplete check run", func(t *testing.T) {
		env := newRFEnv(t, nil)
		env.seedTarget(nil)
		seg := env.seedVoidedSegmentAt("train/main/other-run-check", "head-other-run-check", nil, lcBaseTime.Add(-5*time.Minute))
		run := env.seedRun(seg.ID, runRow{GitHubRunID: 7061, Started: rfTimePtr(lcBaseTime.Add(-8 * time.Minute))})
		otherEnd := lcBaseTime.Add(-3 * time.Minute)
		other := env.seedRun(seg.ID, runRow{GitHubRunID: 7062, Started: rfTimePtr(lcBaseTime.Add(-8 * time.Minute)), Ended: &otherEnd, Verdict: checkVerdictFailed, Conclusion: "failure"})
		started := lcBaseTime.Add(-7 * time.Minute)
		env.seedInProgressCheckRun(run, 6180, "unit", started)
		env.seedInProgressCheckRun(other, 6190, "lint", started)
		completedAt := lcBaseTime.Add(-2 * time.Minute)
		env.gh.setCheckRuns(seg.Head,
			github.CheckRun{ID: 6180, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 8703, HeadSHA: seg.Head, StartedAt: started, CompletedAt: completedAt},
			github.CheckRun{ID: 6190, Name: "lint", AppID: 1, Status: "completed", Conclusion: "failure", CheckSuiteID: 8703, HeadSHA: seg.Head, StartedAt: started, CompletedAt: completedAt},
		)
		attempt := rfAttemptRun(7061, 1, "completed", "failure", lcBaseTime.Add(-8*time.Minute), lcBaseTime.Add(-time.Minute), run.URL)
		attempt.HeadSHA = seg.Head
		env.client.setAttempt(7061, 1, attempt)
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("runRound() error = %v", err)
		}
		checks, err := env.st.checkRunsForRun(env.db, env.repo, run.ID)
		if err != nil || len(checks) != 1 || checks[0].State != "completed" || checks[0].Conclusion != "success" || checks[0].Completed == nil || !checks[0].Completed.Equal(completedAt) {
			t.Fatalf("tracked run check rows = %+v err=%v", checks, err)
		}
		otherChecks, err := env.st.checkRunsForRun(env.db, env.repo, other.ID)
		if err != nil || len(otherChecks) != 1 || otherChecks[0].State != "in_progress" || otherChecks[0].Completed != nil {
			t.Fatalf("other run check rows = %+v err=%v, want unchanged in_progress", otherChecks, err)
		}
	})
}

func TestRunFollowupRetriesCheckRuns(t *testing.T) {
	t.Run("in_progress then completed", func(t *testing.T) {
		env := newRFEnv(t, nil)
		env.seedTarget(nil)
		seg := env.seedVoidedSegmentAt("train/main/unfinished-check-retry", "head-unfinished-check-retry", nil, lcBaseTime.Add(-5*time.Minute))
		run := env.seedRun(seg.ID, runRow{GitHubRunID: 7071, Started: rfTimePtr(lcBaseTime.Add(-8 * time.Minute))})
		started := lcBaseTime.Add(-7 * time.Minute)
		env.seedInProgressCheckRun(run, 6200, "unit", started)
		completedAt := lcBaseTime.Add(-2 * time.Minute)
		env.gh.setCheckRuns(seg.Head, github.CheckRun{ID: 6200, Name: "unit", AppID: 1, Status: "in_progress", CheckSuiteID: 9001, HeadSHA: seg.Head, StartedAt: started})
		attempt := rfAttemptRun(7071, 1, "completed", "failure", lcBaseTime.Add(-8*time.Minute), lcBaseTime.Add(-time.Minute), run.URL)
		attempt.HeadSHA = seg.Head
		env.client.setAttempt(7071, 1, attempt)
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("first runRound() error = %v, want nil", err)
		}
		if got := env.loadRun(run.ID); got.Ended != nil {
			t.Fatalf("run ended while check run in_progress = %v, want nil", got.Ended)
		}
		if events := env.eventsOfType("main", "run_finished"); len(events) != 0 {
			t.Fatalf("run_finished events = %+v, want none", events)
		}
		item := env.follower.items[runFollowupKey{kind: followupKindRun, runID: 7071, attempt: 1}]
		if item == nil || !item.due.After(env.clock.Now()) {
			t.Fatalf("item after first round = %+v, want rescheduled", item)
		}
		if warnings := rfLogCount(env.logs, "WARN", "train run follow-up failed"); warnings != 0 {
			t.Fatalf("WARN count = %d, want 0; logs:\n%s", warnings, env.logs.String())
		}
		env.gh.setCheckRuns(seg.Head, github.CheckRun{ID: 6200, Name: "unit", AppID: 1, Status: "completed", Conclusion: "failure", CheckSuiteID: 9001, HeadSHA: seg.Head, StartedAt: started, CompletedAt: completedAt})
		env.clock.Advance(5 * time.Minute)
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("second runRound() error = %v", err)
		}
		got := env.loadRun(run.ID)
		if got.Ended == nil || !got.Ended.Equal(lcBaseTime.Add(-time.Minute)) || got.Verdict != checkVerdictFailed {
			t.Fatalf("run after retry = ended %v verdict %q", got.Ended, got.Verdict)
		}
		checks, err := env.st.checkRunsForRun(env.db, env.repo, run.ID)
		if err != nil || len(checks) != 1 || checks[0].State != "completed" || checks[0].Conclusion != "failure" || checks[0].Completed == nil || !checks[0].Completed.Equal(completedAt) {
			t.Fatalf("check run after retry = %+v err=%v", checks, err)
		}
		if calls := env.client.checkRunsCallsSnapshot(); len(calls) != 2 {
			t.Fatalf("CheckRuns calls = %+v, want 2", calls)
		}
	})

	t.Run("missing completed_at then completed", func(t *testing.T) {
		env := newRFEnv(t, nil)
		env.seedTarget(nil)
		seg := env.seedVoidedSegmentAt("train/main/timeless-check-retry", "head-timeless-check-retry", nil, lcBaseTime.Add(-5*time.Minute))
		run := env.seedRun(seg.ID, runRow{GitHubRunID: 7072, Started: rfTimePtr(lcBaseTime.Add(-8 * time.Minute))})
		started := lcBaseTime.Add(-7 * time.Minute)
		env.seedInProgressCheckRun(run, 6210, "unit", started)
		completedAt := lcBaseTime.Add(-2 * time.Minute)
		env.gh.setCheckRuns(seg.Head, github.CheckRun{ID: 6210, Name: "unit", AppID: 1, Status: "completed", Conclusion: "failure", CheckSuiteID: 9002, HeadSHA: seg.Head, StartedAt: started})
		attempt := rfAttemptRun(7072, 1, "completed", "failure", lcBaseTime.Add(-8*time.Minute), lcBaseTime.Add(-time.Minute), run.URL)
		attempt.HeadSHA = seg.Head
		env.client.setAttempt(7072, 1, attempt)
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("first runRound() error = %v", err)
		}
		if got := env.loadRun(run.ID); got.Ended != nil {
			t.Fatalf("run ended while check run lacks completed_at = %v, want nil", got.Ended)
		}
		env.gh.setCheckRuns(seg.Head, github.CheckRun{ID: 6210, Name: "unit", AppID: 1, Status: "completed", Conclusion: "failure", CheckSuiteID: 9002, HeadSHA: seg.Head, StartedAt: started, CompletedAt: completedAt})
		env.clock.Advance(5 * time.Minute)
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("second runRound() error = %v", err)
		}
		checks, err := env.st.checkRunsForRun(env.db, env.repo, run.ID)
		if err != nil || len(checks) != 1 || checks[0].State != "completed" || checks[0].Completed == nil || !checks[0].Completed.Equal(completedAt) {
			t.Fatalf("check run after retry = %+v err=%v", checks, err)
		}
	})

	t.Run("read error and not found retry next round", func(t *testing.T) {
		for _, kind := range []github.Kind{github.NotFound, github.GitHub} {
			t.Run(string(kind), func(t *testing.T) {
				env := newRFEnv(t, nil)
				env.seedTarget(nil)
				seg := env.seedVoidedSegmentAt("train/main/check-runs-"+string(kind), "head-check-runs-"+string(kind), nil, lcBaseTime.Add(-5*time.Minute))
				run := env.seedRun(seg.ID, runRow{GitHubRunID: 7081, Started: rfTimePtr(lcBaseTime.Add(-8 * time.Minute))})
				started := lcBaseTime.Add(-7 * time.Minute)
				env.seedInProgressCheckRun(run, 6220, "unit", started)
				completedAt := lcBaseTime.Add(-2 * time.Minute)
				var calls atomic.Int32
				env.client.setCheckRunsHook(func(ctx context.Context, sha string, filter github.CheckFilter) ([]github.CheckRun, error, bool) {
					if calls.Add(1) == 1 {
						return nil, &github.Error{Kind: kind, Status: 500, Message: "check runs failed"}, true
					}
					return []github.CheckRun{{ID: 6220, Name: "unit", AppID: 1, Status: "completed", Conclusion: "failure", CheckSuiteID: 9101, HeadSHA: sha, StartedAt: started, CompletedAt: completedAt}}, nil, true
				})
				attempt := rfAttemptRun(7081, 1, "completed", "failure", lcBaseTime.Add(-8*time.Minute), lcBaseTime.Add(-time.Minute), run.URL)
				attempt.HeadSHA = seg.Head
				env.client.setAttempt(7081, 1, attempt)
				if err := env.follower.runRound(context.Background()); err == nil {
					t.Fatal("first runRound() error = nil, want CheckRuns error")
				}
				if got := env.loadRun(run.ID); got.Ended != nil {
					t.Fatalf("run ended after CheckRuns error = %v, want nil", got.Ended)
				}
				key := runFollowupKey{kind: followupKindRun, runID: 7081, attempt: 1}
				item := env.follower.items[key]
				if item == nil || !item.due.After(env.clock.Now()) {
					t.Fatalf("item after error = %+v, want rescheduled", item)
				}
				if env.follower.gone[key] {
					t.Fatal("run marked gone after read error, want retry")
				}
				if warnings := rfLogCount(env.logs, "WARN", "train run follow-up failed"); warnings != 1 {
					t.Fatalf("WARN count = %d, want 1; logs:\n%s", warnings, env.logs.String())
				}
				if infos := rfLogCount(env.logs, "INFO", "train run follow-up not found"); infos != 0 {
					t.Fatalf("not-found INFO count = %d, want 0", infos)
				}
				env.clock.Advance(5 * time.Minute)
				if err := env.follower.runRound(context.Background()); err != nil {
					t.Fatalf("second runRound() error = %v", err)
				}
				got := env.loadRun(run.ID)
				if got.Ended == nil || !got.Ended.Equal(lcBaseTime.Add(-time.Minute)) || got.Verdict != checkVerdictFailed {
					t.Fatalf("run after retry = ended %v verdict %q", got.Ended, got.Verdict)
				}
				checks, err := env.st.checkRunsForRun(env.db, env.repo, run.ID)
				if err != nil || len(checks) != 1 || checks[0].State != "completed" || checks[0].Completed == nil || !checks[0].Completed.Equal(completedAt) {
					t.Fatalf("check run after retry = %+v err=%v", checks, err)
				}
			})
		}
	})
}

func TestRunFollowupSkipsCommitWhenRunAlreadyEnded(t *testing.T) {
	env := newRFEnv(t, nil)
	env.seedTarget(nil)
	seg := env.seedVoidedSegmentAt("train/main/already-ended", "head-already", nil, lcBaseTime.Add(-5*time.Minute))
	run := env.seedRun(seg.ID, runRow{GitHubRunID: 7250, Started: rfTimePtr(lcBaseTime.Add(-8 * time.Minute))})
	started := lcBaseTime.Add(-7 * time.Minute)
	env.seedInProgressCheckRun(run, 6260, "unit", started)
	completedAt := lcBaseTime.Add(-5 * time.Minute)
	env.gh.setCheckRuns(seg.Head, github.CheckRun{ID: 6260, Name: "unit", AppID: 1, Status: "completed", Conclusion: "failure", CheckSuiteID: 9301, HeadSHA: seg.Head, StartedAt: started, CompletedAt: completedAt})
	otherEnd := lcBaseTime.Add(-6 * time.Minute)
	env.client.setAttemptHook(func(ctx context.Context, runID int64, attempt int) (github.WorkflowRun, error, bool) {
		if err := env.db.Table("train_runs").Where("repo = ? AND id = ?", env.repo, run.ID).Updates(map[string]any{
			"ended": otherEnd, "verdict": checkVerdictFailed, "conclusion": "timed_out",
		}).Error; err != nil {
			t.Errorf("other writer updating run: %v", err)
		}
		if _, _, err := env.st.appendEvents(env.db, env.repo, env.target, []EventDraft{{
			Type: "run_finished", At: lcBaseTime, Payload: map[string]any{"segment_id": seg.ID, "run_id": 7250},
		}}); err != nil {
			t.Errorf("other writer appending event: %v", err)
		}
		attemptRun := rfAttemptRun(7250, 1, "completed", "failure", lcBaseTime.Add(-8*time.Minute), lcBaseTime.Add(-4*time.Minute), run.URL)
		attemptRun.HeadSHA = seg.Head
		return attemptRun, nil, true
	})
	if err := env.follower.runRound(context.Background()); err != nil {
		t.Fatalf("runRound() error = %v", err)
	}
	got := env.loadRun(run.ID)
	if got.Ended == nil || !got.Ended.Equal(otherEnd) || got.Conclusion != "timed_out" {
		t.Fatalf("run = ended %v conclusion %q, want other writer values", got.Ended, got.Conclusion)
	}
	checks, err := env.st.checkRunsForRun(env.db, env.repo, run.ID)
	if err != nil || len(checks) != 1 || checks[0].State != "in_progress" || checks[0].Completed != nil {
		t.Fatalf("check run updated after other writer ended run = %+v err=%v", checks, err)
	}
	events := env.eventsOfType("main", "run_finished")
	if len(events) != 1 {
		t.Fatalf("run_finished events = %d, want exactly 1", len(events))
	}
}

// TestRunFollowupSegmentLookup checks voided segments with check requests find
// runs that appear after the void, record run_started and enqueue one
// cancel_run action per unrecorded run.
func TestRunFollowupSegmentLookup(t *testing.T) {
	t.Run("new pull request run is recorded and cancelled", func(t *testing.T) {
		env := newRFEnv(t, nil)
		env.seedTarget(nil)
		pr := 11
		branch, head := "train/main/after-void", "head-after-void"
		ended := lcBaseTime.Add(-time.Minute)
		seg := env.seedVoidedSegmentAt(branch, head, &pr, ended)
		started := lcBaseTime.Add(-30 * time.Second)
		run := rfLookupRun(9401, "pull_request", head, branch, 8101, 1, "in_progress", "", started, started)
		env.seedRequiredUnitSuite(seg, 8101)
		env.gh.setWorkflowRuns(head, run)

		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("runRound() error = %v", err)
		}
		calls := env.client.workflowRunsCallsSnapshot()
		if len(calls) != 1 || calls[0].SHA != head || !reflect.DeepEqual(calls[0].Filter.Events, []string{runFollowupPullRequestEvent}) {
			t.Fatalf("WorkflowRuns calls = %+v, want head %s and pull_request event", calls, head)
		}
		runs := env.allRuns()
		if len(runs) != 1 {
			t.Fatalf("runs = %+v, want 1", runs)
		}
		row := runs[0]
		if row.Repo != env.repo || row.SegmentID != seg.ID || row.GitHubRunID != 9401 || row.RunAttempt != 1 || row.URL != run.URL {
			t.Fatalf("run row = %+v, want run 9401 attempt 1 for segment %d", row, seg.ID)
		}
		if row.Ended != nil || row.Verdict != checkVerdictOther || row.DemandJSON != "{}" || row.FailedJobs != "[]" || row.FailedTests != "[]" {
			t.Fatalf("run row state = ended %v verdict %q demand %q jobs %q tests %q", row.Ended, row.Verdict, row.DemandJSON, row.FailedJobs, row.FailedTests)
		}
		if row.Started == nil || !row.Started.Equal(started) {
			t.Fatalf("run started = %v, want %v", row.Started, started)
		}
		startedEvents := env.eventsOfType("main", "run_started")
		if len(startedEvents) != 1 {
			t.Fatalf("run_started events = %+v, want one", startedEvents)
		}
		event := startedEvents[0]
		if event.Target != "main" || event.SegmentID != seg.ID || event.RunID != 9401 || event.RunURL != run.URL ||
			event.Trigger != checkTriggerInitial || !event.StartedAt.Equal(started) || !event.At.Equal(lcBaseTime) {
			t.Fatalf("run_started event = %+v, want run 9401 on segment %d", event, seg.ID)
		}
		actions := env.cancelRunActions(seg.ID)
		if len(actions) != 1 {
			t.Fatalf("cancel_run actions = %+v, want 1", actions)
		}
		var intent actionIntent
		if err := json.Unmarshal([]byte(actions[0].Intent), &intent); err != nil {
			t.Fatalf("decoding cancel_run intent %q: %v", actions[0].Intent, err)
		}
		if intent.RunID != 9401 || intent.SegmentID != seg.ID || intent.Target != "main" {
			t.Fatalf("cancel_run intent = %+v, want run 9401 on segment %d", intent, seg.ID)
		}
		if actions[0].Status != string(actionPending) || actions[0].Target != "main" || !actions[0].Created.Equal(lcBaseTime) {
			t.Fatalf("cancel_run action = %+v, want pending on main created %v", actions[0], lcBaseTime)
		}
		if got := env.act.kickCount(); got != 1 {
			t.Fatalf("action kick count = %d, want 1", got)
		}
		if infos := rfLogCount(env.logs, "INFO", "train run follow-up cancelling run"); infos != 1 {
			t.Fatalf("follow-up INFO count = %d, want 1; logs:\n%s", infos, env.logs.String())
		}
		for _, line := range rfLogLines(env.logs) {
			if strings.Contains(line, "train run follow-up cancelling run") {
				for _, want := range []string{fmt.Sprintf("segment_id=%d", seg.ID), "run_id=9401", "attempt=1"} {
					if !strings.Contains(line, want) {
						t.Fatalf("INFO %q lacks %s", line, want)
					}
				}
			}
		}

		env.clock.Advance(time.Minute)
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("second runRound() error = %v", err)
		}
		if calls := env.client.workflowRunsCallsSnapshot(); len(calls) != 2 {
			t.Fatalf("WorkflowRuns calls after second round = %d, want 2", len(calls))
		}
		if runs := env.allRuns(); len(runs) != 1 {
			t.Fatalf("runs after second round = %+v, want still 1", runs)
		}
		if events := env.eventsOfType("main", "run_started"); len(events) != 1 {
			t.Fatalf("run_started events after second round = %+v, want still 1", events)
		}
		if actions := env.cancelRunActions(seg.ID); len(actions) != 1 {
			t.Fatalf("cancel_run actions after second round = %+v, want still 1", actions)
		}
		if got := env.act.kickCount(); got != 1 {
			t.Fatalf("action kick count after second round = %d, want still 1", got)
		}
	})

	t.Run("close check request action makes segment eligible", func(t *testing.T) {
		env := newRFEnv(t, nil)
		env.seedTarget(nil)
		branch, head := "train/main/half-created", "head-half-created"
		ended := lcBaseTime.Add(-time.Minute)
		seg := env.seedVoidedSegmentAt(branch, head, nil, ended)
		env.insertCloseCheckRequestAction(seg, 45, ended)
		started := lcBaseTime.Add(-30 * time.Second)
		env.seedRequiredUnitSuite(seg, 8102)
		env.gh.setWorkflowRuns(head, rfLookupRun(9402, "pull_request", head, branch, 8102, 1, "in_progress", "", started, started))
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("runRound() error = %v", err)
		}
		runs := env.allRuns()
		if len(runs) != 1 || runs[0].GitHubRunID != 9402 {
			t.Fatalf("runs = %+v, want one run 9402", runs)
		}
		if events := env.eventsOfType("main", "run_started"); len(events) != 1 {
			t.Fatalf("run_started events = %+v, want 1", events)
		}
		if actions := env.cancelRunActions(seg.ID); len(actions) != 1 {
			t.Fatalf("cancel_run actions = %+v, want 1", actions)
		}
	})

	t.Run("voided accepted segment without checks is not searched", func(t *testing.T) {
		env := newRFEnv(t, nil)
		env.seedTarget(nil)
		branch, head := "train/main/accepted-void", "head-accepted-void"
		ended := lcBaseTime.Add(-time.Minute)
		env.seedVoidedSegmentAt(branch, head, nil, ended)
		started := lcBaseTime.Add(-30 * time.Second)
		env.gh.setWorkflowRuns(head, rfLookupRun(9410, "pull_request", head, branch, 8100, 1, "in_progress", "", started, started))
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("runRound() error = %v", err)
		}
		if calls := env.client.workflowRunsCallsSnapshot(); len(calls) != 0 {
			t.Fatalf("WorkflowRuns calls = %d, want none", len(calls))
		}
		if runs := env.allRuns(); len(runs) != 0 {
			t.Fatalf("runs = %+v, want none", runs)
		}
	})

	t.Run("filters runs", func(t *testing.T) {
		base := func(t *testing.T, branch, head string) (*rfEnv, segmentRow) {
			t.Helper()
			env := newRFEnv(t, nil)
			env.seedTarget(nil)
			pr := 21
			seg := env.seedVoidedSegmentAt(branch, head, &pr, lcBaseTime.Add(-time.Minute))
			return env, seg
		}
		started := lcBaseTime.Add(-30 * time.Second)

		t.Run("suite lacks required check", func(t *testing.T) {
			env, seg := base(t, "train/main/filter-suite", "head-filter-suite")
			env.gh.setRequired(env.target, github.RequiredCheck{Context: "unit", AppID: 1})
			env.gh.setCheckRuns(seg.Head, github.CheckRun{ID: 8211, Name: "other", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 8210, HeadSHA: seg.Head})
			env.gh.setWorkflowRuns(seg.Head, rfLookupRun(9411, "pull_request", seg.Head, seg.Branch, 8210, 1, "in_progress", "", started, started))
			if err := env.follower.runRound(context.Background()); err != nil {
				t.Fatalf("runRound() error = %v", err)
			}
			if calls := env.client.workflowRunsCallsSnapshot(); len(calls) != 1 {
				t.Fatalf("WorkflowRuns calls = %d, want 1", len(calls))
			}
			if calls := env.client.checkRunsCallsSnapshot(); len(calls) != 1 || len(calls[0].Filter.Checks) != 1 || calls[0].Filter.Checks[0].Context != "unit" {
				t.Fatalf("CheckRuns calls = %+v, want one required-check filter", calls)
			}
			if runs := env.allRuns(); len(runs) != 0 {
				t.Fatalf("runs = %+v, want none", runs)
			}
			if actions := env.cancelRunActions(seg.ID); len(actions) != 0 {
				t.Fatalf("cancel_run actions = %+v, want none", actions)
			}
		})

		t.Run("target push run ignored", func(t *testing.T) {
			env, seg := base(t, "train/main/filter-target-push", "head-filter-target-push")
			env.seedRequiredUnitSuite(seg, 8211)
			env.gh.setWorkflowRuns(seg.Head, rfLookupRun(9412, "push", seg.Head, "main", 8211, 1, "in_progress", "", started, started))
			if err := env.follower.runRound(context.Background()); err != nil {
				t.Fatalf("runRound() error = %v", err)
			}
			calls := env.client.workflowRunsCallsSnapshot()
			if len(calls) != 1 || !reflect.DeepEqual(calls[0].Filter.Events, []string{runFollowupPullRequestEvent}) {
				t.Fatalf("WorkflowRuns calls = %+v, want one pull_request filter", calls)
			}
			if calls := env.client.requiredCallsSnapshot(); len(calls) != 0 {
				t.Fatalf("RequiredChecks calls = %v, want none for filtered run", calls)
			}
			if runs := env.allRuns(); len(runs) != 0 {
				t.Fatalf("runs = %+v, want none", runs)
			}
		})

		t.Run("segment branch push run ignored", func(t *testing.T) {
			env, seg := base(t, "train/main/filter-branch-push", "head-filter-branch-push")
			env.seedRequiredUnitSuite(seg, 8212)
			env.gh.setWorkflowRuns(seg.Head, rfLookupRun(9413, "push", seg.Head, seg.Branch, 8212, 1, "in_progress", "", started, started))
			if err := env.follower.runRound(context.Background()); err != nil {
				t.Fatalf("runRound() error = %v", err)
			}
			if runs := env.allRuns(); len(runs) != 0 {
				t.Fatalf("runs = %+v, want none", runs)
			}
			if events := env.eventsOfType("main", "run_started"); len(events) != 0 {
				t.Fatalf("run_started events = %+v, want none", events)
			}
		})

		t.Run("pull request run from other branch ignored", func(t *testing.T) {
			env, seg := base(t, "train/main/filter-other-branch", "head-filter-other-branch")
			env.seedRequiredUnitSuite(seg, 8213)
			env.gh.setWorkflowRuns(seg.Head, rfLookupRun(9414, "pull_request", seg.Head, "feature/other", 8213, 1, "in_progress", "", started, started))
			if err := env.follower.runRound(context.Background()); err != nil {
				t.Fatalf("runRound() error = %v", err)
			}
			if runs := env.allRuns(); len(runs) != 0 {
				t.Fatalf("runs = %+v, want none", runs)
			}
			if actions := env.cancelRunActions(seg.ID); len(actions) != 0 {
				t.Fatalf("cancel_run actions = %+v, want none", actions)
			}
		})

		t.Run("finished before first lookup records nothing", func(t *testing.T) {
			env, seg := base(t, "train/main/filter-finished", "head-filter-finished")
			env.seedRequiredUnitSuite(seg, 8216)
			env.gh.setWorkflowRuns(seg.Head, rfLookupRun(9417, "pull_request", seg.Head, seg.Branch, 8216, 1, "completed", "success", started, lcBaseTime))
			if err := env.follower.runRound(context.Background()); err != nil {
				t.Fatalf("runRound() error = %v", err)
			}
			if runs := env.allRuns(); len(runs) != 0 {
				t.Fatalf("runs = %+v, want none", runs)
			}
			if events := env.eventsOfType("main", "run_started"); len(events) != 0 {
				t.Fatalf("run_started events = %+v, want none", events)
			}
		})

		t.Run("newer segment with same branch and head blocks lookup", func(t *testing.T) {
			env, seg := base(t, "train/main/filter-resubmitted", "head-filter-resubmitted")
			env.seedSegment(seg.Branch, seg.Head, "segment", checkStateChecking, nil, nil)
			env.seedRequiredUnitSuite(seg, 8214)
			env.gh.setWorkflowRuns(seg.Head, rfLookupRun(9415, "pull_request", seg.Head, seg.Branch, 8214, 1, "in_progress", "", started, started))
			if err := env.follower.runRound(context.Background()); err != nil {
				t.Fatalf("runRound() error = %v", err)
			}
			if calls := env.client.workflowRunsCallsSnapshot(); len(calls) != 0 {
				t.Fatalf("WorkflowRuns calls = %d, want none", len(calls))
			}
		})

		t.Run("resubmit between read and commit blocks insert", func(t *testing.T) {
			env, seg := base(t, "train/main/filter-race-resubmit", "head-filter-race-resubmit")
			env.seedRequiredUnitSuite(seg, 8215)
			env.gh.setWorkflowRuns(seg.Head, rfLookupRun(9416, "pull_request", seg.Head, seg.Branch, 8215, 1, "in_progress", "", started, started))
			var once sync.Once
			env.client.setWorkflowRunsHook(func(ctx context.Context, sha string, filter github.RunFilter) ([]github.WorkflowRun, error, bool) {
				once.Do(func() {
					env.seedSegment(seg.Branch, seg.Head, "segment", checkStateChecking, nil, nil)
				})
				return nil, nil, false
			})
			if err := env.follower.runRound(context.Background()); err != nil {
				t.Fatalf("runRound() error = %v", err)
			}
			if calls := len(env.client.workflowRunsCallsSnapshot()); calls != 1 {
				t.Fatalf("WorkflowRuns calls = %d, want 1", calls)
			}
			if runs := env.allRuns(); len(runs) != 0 {
				t.Fatalf("runs = %+v, want none", runs)
			}
			if events := env.eventsOfType("main", "run_started"); len(events) != 0 {
				t.Fatalf("run_started events = %+v, want none", events)
			}
			if actions := env.cancelRunActions(seg.ID); len(actions) != 0 {
				t.Fatalf("cancel_run actions = %+v, want none", actions)
			}
		})
	})

	t.Run("existing pending cancel action suppresses new action", func(t *testing.T) {
		env := newRFEnv(t, nil)
		env.seedTarget(nil)
		pr := 7
		branch, head := "train/main/pending-cancel-action", "head-pending-cancel-action"
		seg := env.seedVoidedSegmentAt(branch, head, &pr, lcBaseTime.Add(-time.Minute))
		env.insertCancelRunAction(seg, 9405, string(actionPending), lcBaseTime)
		started := lcBaseTime.Add(-30 * time.Second)
		env.seedRequiredUnitSuite(seg, 8105)
		env.gh.setWorkflowRuns(head, rfLookupRun(9405, "pull_request", head, branch, 8105, 1, "in_progress", "", started, started))
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("runRound() error = %v", err)
		}
		if runs := env.allRuns(); len(runs) != 1 || runs[0].GitHubRunID != 9405 {
			t.Fatalf("runs = %+v, want one run 9405", runs)
		}
		if events := env.eventsOfType("main", "run_started"); len(events) != 1 || events[0].RunID != 9405 {
			t.Fatalf("run_started events = %+v, want one for 9405", events)
		}
		if actions := env.cancelRunActions(seg.ID); len(actions) != 1 {
			t.Fatalf("cancel_run actions = %+v, want still 1", actions)
		}
		if got := env.act.kickCount(); got != 0 {
			t.Fatalf("action kick count = %d, want 0 when no new action", got)
		}
	})

	t.Run("failed cancel action allows new action", func(t *testing.T) {
		env := newRFEnv(t, nil)
		env.seedTarget(nil)
		pr := 9
		branch, head := "train/main/failed-cancel-action", "head-failed-cancel-action"
		seg := env.seedVoidedSegmentAt(branch, head, &pr, lcBaseTime.Add(-time.Minute))
		env.insertCancelRunAction(seg, 9407, string(actionFailed), lcBaseTime)
		started := lcBaseTime.Add(-30 * time.Second)
		env.seedRequiredUnitSuite(seg, 8107)
		env.gh.setWorkflowRuns(head, rfLookupRun(9407, "pull_request", head, branch, 8107, 1, "in_progress", "", started, started))
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("runRound() error = %v", err)
		}
		runs := env.allRuns()
		if len(runs) != 1 || runs[0].GitHubRunID != 9407 {
			t.Fatalf("runs = %+v, want one run 9407", runs)
		}
		actions := env.cancelRunActions(seg.ID)
		if len(actions) != 2 {
			t.Fatalf("cancel_run actions = %+v, want failed action plus a new one", actions)
		}
		if actions[1].Status != string(actionPending) {
			t.Fatalf("new cancel_run status = %q, want pending", actions[1].Status)
		}
		if got := env.act.kickCount(); got != 1 {
			t.Fatalf("action kick count = %d, want 1", got)
		}
	})

	t.Run("pending action hook receives action ids and suppresses kick", func(t *testing.T) {
		env := newRFEnv(t, nil)
		env.seedTarget(nil)
		hook := &rfPendingHook{}
		env.svc.pendingActionHook = hook
		pr := 13
		branch, head := "train/main/hook-action", "head-hook-action"
		seg := env.seedVoidedSegmentAt(branch, head, &pr, lcBaseTime.Add(-time.Minute))
		started := lcBaseTime.Add(-30 * time.Second)
		env.seedRequiredUnitSuite(seg, 8108)
		env.gh.setWorkflowRuns(head, rfLookupRun(9408, "pull_request", head, branch, 8108, 1, "in_progress", "", started, started))
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("runRound() error = %v", err)
		}
		actions := env.cancelRunActions(seg.ID)
		if len(actions) != 1 {
			t.Fatalf("cancel_run actions = %+v, want 1", actions)
		}
		if got := hook.snapshot(); !slices.Equal(got, []int64{actions[0].ID}) {
			t.Fatalf("pending hook action ids = %v, want [%d]", got, actions[0].ID)
		}
		if got := env.act.kickCount(); got != 0 {
			t.Fatalf("action kick count = %d, want 0 when pending hook is set", got)
		}
	})

	t.Run("nil action runtime falls back to stored action", func(t *testing.T) {
		env := newRFEnv(t, nil)
		env.seedTarget(nil)
		env.svc.act = nil
		pr := 14
		branch, head := "train/main/nil-act", "head-nil-act"
		seg := env.seedVoidedSegmentAt(branch, head, &pr, lcBaseTime.Add(-time.Minute))
		started := lcBaseTime.Add(-30 * time.Second)
		env.seedRequiredUnitSuite(seg, 8109)
		env.gh.setWorkflowRuns(head, rfLookupRun(9409, "pull_request", head, branch, 8109, 1, "in_progress", "", started, started))
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("runRound() error = %v", err)
		}
		actions := env.cancelRunActions(seg.ID)
		if len(actions) != 1 || actions[0].Status != string(actionPending) || actions[0].Target != "main" {
			t.Fatalf("stored cancel_run actions = %+v, want one pending on main", actions)
		}
		if runs := len(env.allRuns()); runs != 1 {
			t.Fatalf("runs = %d, want 1", runs)
		}
	})

	t.Run("lookup window stops after ten minutes", func(t *testing.T) {
		env := newRFEnv(t, nil)
		env.seedTarget(nil)
		pr := 31
		branch, head := "train/main/lookup-window", "head-lookup-window"
		seg := env.seedVoidedSegmentAt(branch, head, &pr, lcBaseTime)
		env.seedRequiredUnitSuite(seg, 8301)
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("initial runRound() error = %v", err)
		}
		const step = 20 * time.Second
		for i := 0; i < 34; i++ {
			env.clock.Advance(step)
			if err := env.follower.runRound(context.Background()); err != nil {
				t.Fatalf("runRound at step %d: %v", i, err)
			}
		}
		callsBefore := len(env.client.workflowRunsCallsSnapshot())
		if callsBefore != 11 {
			t.Fatalf("WorkflowRuns calls within ten minutes = %d, want 11", callsBefore)
		}
		started := env.clock.Now().Add(-step)
		env.gh.setWorkflowRuns(head, rfLookupRun(9421, "pull_request", head, branch, 8301, 1, "in_progress", "", started, started))
		env.clock.Advance(step)
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("runRound after window: %v", err)
		}
		if callsAfter := len(env.client.workflowRunsCallsSnapshot()); callsAfter != callsBefore {
			t.Fatalf("WorkflowRuns calls after window = %d, want still %d", callsAfter, callsBefore)
		}
		if runs := env.allRuns(); len(runs) != 0 {
			t.Fatalf("runs = %+v, want none", runs)
		}
		if actions := env.cancelRunActions(seg.ID); len(actions) != 0 {
			t.Fatalf("cancel_run actions = %+v, want none", actions)
		}
	})

	t.Run("workflow runs not found drops segment", func(t *testing.T) {
		env := newRFEnv(t, nil)
		env.seedTarget(nil)
		pr := 32
		branch, head := "train/main/lookup-not-found", "head-lookup-not-found"
		seg := env.seedVoidedSegmentAt(branch, head, &pr, lcBaseTime.Add(-time.Minute))
		env.client.setWorkflowRunsHook(func(ctx context.Context, sha string, filter github.RunFilter) ([]github.WorkflowRun, error, bool) {
			return nil, &github.Error{Kind: github.NotFound, Status: 404, Message: "runs not found"}, true
		})
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("runRound() error = %v, want nil", err)
		}
		key := runFollowupKey{kind: followupKindSegment, segmentID: seg.ID}
		if _, ok := env.follower.items[key]; ok {
			t.Fatal("not-found segment remained in items")
		}
		if !env.follower.gone[key] {
			t.Fatal("not-found segment not marked gone")
		}
		if infos := rfLogCount(env.logs, "INFO", "train run follow-up not found"); infos != 1 {
			t.Fatalf("not-found INFO count = %d, want 1; logs:\n%s", infos, env.logs.String())
		}
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("second runRound() error = %v", err)
		}
		if calls := len(env.client.workflowRunsCallsSnapshot()); calls != 1 {
			t.Fatalf("WorkflowRuns calls after drop = %d, want still 1", calls)
		}
	})

	t.Run("error retries next round", func(t *testing.T) {
		env := newRFEnv(t, nil)
		env.seedTarget(nil)
		pr := 33
		branch, head := "train/main/lookup-error", "head-lookup-error"
		seg := env.seedVoidedSegmentAt(branch, head, &pr, lcBaseTime.Add(-time.Minute))
		started := lcBaseTime.Add(-30 * time.Second)
		env.seedRequiredUnitSuite(seg, 8302)
		env.gh.setWorkflowRuns(head, rfLookupRun(9422, "pull_request", head, branch, 8302, 1, "in_progress", "", started, started))
		var calls atomic.Int32
		env.client.setWorkflowRunsHook(func(ctx context.Context, sha string, filter github.RunFilter) ([]github.WorkflowRun, error, bool) {
			if calls.Add(1) == 1 {
				return nil, &github.Error{Kind: github.GitHub, Status: 500, Message: "boom"}, true
			}
			return nil, nil, false
		})
		if err := env.follower.runRound(context.Background()); err == nil {
			t.Fatal("first runRound() error = nil, want server error")
		}
		if warnings := rfLogCount(env.logs, "WARN", "train run follow-up failed"); warnings != 1 {
			t.Fatalf("WARN count = %d, want 1; logs:\n%s", warnings, env.logs.String())
		}
		if runs := env.allRuns(); len(runs) != 0 {
			t.Fatalf("runs after error = %+v, want none", runs)
		}
		key := runFollowupKey{kind: followupKindSegment, segmentID: seg.ID}
		item := env.follower.items[key]
		if item == nil || !item.due.After(env.clock.Now()) {
			t.Fatalf("item after error = %+v, want rescheduled", item)
		}
		env.clock.Advance(time.Minute)
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("second runRound() error = %v", err)
		}
		if got := len(env.client.workflowRunsCallsSnapshot()); got != 2 {
			t.Fatalf("WorkflowRuns calls = %d, want 2", got)
		}
		if runs := env.allRuns(); len(runs) != 1 || runs[0].GitHubRunID != 9422 {
			t.Fatalf("runs after retry = %+v, want one 9422", runs)
		}
		if actions := env.cancelRunActions(seg.ID); len(actions) != 1 {
			t.Fatalf("cancel_run actions = %+v, want 1", actions)
		}
	})
}

// TestRunFollowupErrorHandling checks not-found skips the run for the process,
// other errors stop only the current round, and missing or invalid targets are
// skipped without GitHub calls or actors.
func TestRunFollowupErrorHandling(t *testing.T) {
	t.Run("not-found queried once and next run processed", func(t *testing.T) {
		env := newRFEnv(t, nil)
		env.seedTarget(nil)
		seg := env.seedSegment("train/main/not-found", "head-not-found", "segment", "failed", nil, func(row *segmentRow) {
			row.AcceptedAt = lcBaseTime.Add(-20 * time.Minute)
			row.Ended = rfTimePtr(lcBaseTime.Add(-10 * time.Minute))
		})
		missing := env.seedRun(seg.ID, runRow{GitHubRunID: 7701, Started: rfTimePtr(lcBaseTime.Add(-15 * time.Minute))})
		other := env.seedRun(seg.ID, runRow{GitHubRunID: 7702, Started: rfTimePtr(lcBaseTime.Add(-15 * time.Minute))})
		env.client.setAttemptError(7701, 1, &github.Error{Kind: github.NotFound, Status: 404, Message: "run not found"})
		env.client.setAttempt(7702, 1, rfAttemptRun(7702, 1, "completed", "failure", lcBaseTime.Add(-15*time.Minute), lcBaseTime.Add(-5*time.Minute), other.URL))
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("runRound() error = %v", err)
		}
		if calls := env.client.attemptCallsSnapshot(); len(calls) != 2 {
			t.Fatalf("attempt calls = %+v, want 2", calls)
		}
		if got := env.loadRun(missing.ID); got.Ended != nil {
			t.Fatalf("missing run ended = %v, want nil", got.Ended)
		}
		if got := env.loadRun(other.ID); got.Ended == nil || !got.Ended.Equal(lcBaseTime.Add(-5*time.Minute)) {
			t.Fatalf("other run ended = %v, want backfilled", got.Ended)
		}
		if events := env.eventsOfType("main", "run_finished"); len(events) != 1 || events[0].RunID != 7702 {
			t.Fatalf("run_finished events = %+v, want one for 7702", events)
		}
		if infos := rfLogCount(env.logs, "INFO", "train run follow-up not found"); infos != 1 {
			t.Fatalf("not-found INFO count = %d, want 1; logs:\n%s", infos, env.logs.String())
		}
		for _, line := range rfLogLines(env.logs) {
			if strings.Contains(line, "train run follow-up not found") {
				for _, want := range []string{fmt.Sprintf("segment_id=%d", seg.ID), "run_id=7701", "attempt=1"} {
					if !strings.Contains(line, want) {
						t.Fatalf("not-found INFO %q lacks %s", line, want)
					}
				}
			}
		}
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("second runRound: %v", err)
		}
		if calls := env.client.attemptCallsSnapshot(); len(calls) != 2 {
			t.Fatalf("attempt calls after second round = %+v, want still 2", calls)
		}
	})

	t.Run("server error stops round until next round", func(t *testing.T) {
		env := newRFEnv(t, nil)
		env.seedTarget(nil)
		seg := env.seedSegment("train/main/server-error", "head-server-error", "segment", "failed", nil, func(row *segmentRow) {
			row.AcceptedAt = lcBaseTime.Add(-20 * time.Minute)
			row.Ended = rfTimePtr(lcBaseTime.Add(-10 * time.Minute))
		})
		runs := make([]runRow, 3)
		for i := range runs {
			runID := int64(7801 + i)
			runs[i] = env.seedRun(seg.ID, runRow{GitHubRunID: runID, Started: rfTimePtr(lcBaseTime.Add(-15 * time.Minute))})
			if i == 0 {
				env.client.setAttemptError(runID, 1, &github.Error{Kind: github.GitHub, Status: 500, Message: "boom"})
			} else {
				env.client.setAttempt(runID, 1, rfAttemptRun(runID, 1, "in_progress", "", lcBaseTime.Add(-15*time.Minute), lcBaseTime.Add(-15*time.Minute), runs[i].URL))
			}
		}
		if err := env.follower.runRound(context.Background()); err == nil {
			t.Fatal("runRound() error = nil, want server error")
		}
		calls := env.client.attemptCallsSnapshot()
		if len(calls) != 1 || calls[0].RunID != 7801 {
			t.Fatalf("attempt calls = %+v, want only 7801", calls)
		}
		if warnings := rfLogCount(env.logs, "WARN", "train run follow-up failed"); warnings != 1 {
			t.Fatalf("server error WARN count = %d, want 1; logs:\n%s", warnings, env.logs.String())
		}
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("second runRound error = %v, want nil", err)
		}
		calls = env.client.attemptCallsSnapshot()
		if len(calls) != 3 || calls[1].RunID != 7802 || calls[2].RunID != 7803 {
			t.Fatalf("attempt calls after second round = %+v, want 7801, 7802, 7803", calls)
		}
	})

	t.Run("finished run without actor is skipped silently", func(t *testing.T) {
		env := newRFEnv(t, nil)
		target := "integ/noactor"
		if err := env.st.createTarget(env.db, targetRow{
			Repo: env.repo, Target: target, TargetHead: "head-target", NextBase: "head-target",
			LastLandedHead: "head-target", ObservedAt: rfTimePtr(lcBaseTime), Updated: lcBaseTime,
		}); err != nil {
			t.Fatalf("creating target %s: %v", target, err)
		}
		seg := segmentRow{
			Repo: env.repo, Target: target, Branch: "train/integ/noactor",
			Kind: "segment", Base: "base", Head: "head", RequestedBy: "tester",
			State: "failed", AcceptedAt: lcBaseTime.Add(-10 * time.Minute),
			Ended: rfTimePtr(lcBaseTime.Add(-5 * time.Minute)),
		}
		if err := env.st.insertSegment(env.db, &seg); err != nil {
			t.Fatalf("inserting segment: %v", err)
		}
		run := env.seedRun(seg.ID, runRow{GitHubRunID: 7901, Started: rfTimePtr(lcBaseTime.Add(-8 * time.Minute))})
		started := lcBaseTime.Add(-7 * time.Minute)
		env.seedInProgressCheckRun(run, 6301, "unit", started)
		attempt := rfAttemptRun(7901, 1, "completed", "failure", lcBaseTime.Add(-8*time.Minute), lcBaseTime.Add(-4*time.Minute), run.URL)
		attempt.HeadSHA = seg.Head
		env.client.setAttempt(7901, 1, attempt)
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("runRound() error = %v", err)
		}
		if got := env.loadRun(run.ID); got.Ended != nil {
			t.Fatalf("run ended = %v, want nil without actor", got.Ended)
		}
		if events := env.eventsOfType(target, "run_finished"); len(events) != 0 {
			t.Fatalf("run_finished events = %+v, want none", events)
		}
		if lines := rfLogLines(env.logs); len(lines) != 0 {
			t.Fatalf("logs = %v, want none without actor", lines)
		}
		if calls := env.client.checkRunsCallsSnapshot(); len(calls) != 0 {
			t.Fatalf("CheckRuns calls without actor = %+v, want none", calls)
		}
		if calls := env.client.attemptCallsSnapshot(); len(calls) != 0 {
			t.Fatalf("attempt calls without actor = %+v, want none", calls)
		}
		checks, err := env.st.checkRunsForRun(env.db, env.repo, run.ID)
		if err != nil || len(checks) != 1 || checks[0].State != "in_progress" || checks[0].Completed != nil {
			t.Fatalf("check runs without actor = %+v err=%v, want unchanged", checks, err)
		}
		if _, ok := env.svc.actorByTarget(target); ok {
			t.Fatalf("actor created for %s, want none", target)
		}
	})

	t.Run("invalid target skipped", func(t *testing.T) {
		env := newRFEnv(t, nil)
		target := "integ/gone"
		invalidAt := lcBaseTime.Add(-5 * time.Minute)
		if err := env.st.createTarget(env.db, targetRow{
			Repo: env.repo, Target: target, TargetHead: "head-target", NextBase: "head-target",
			LastLandedHead: "head-target", ObservedAt: rfTimePtr(lcBaseTime),
			InvalidAt: &invalidAt, Updated: lcBaseTime,
		}); err != nil {
			t.Fatalf("creating invalid target: %v", err)
		}
		seg := segmentRow{
			Repo: env.repo, Target: target, Branch: "train/integ/gone",
			Kind: "segment", Base: "base", Head: "head", RequestedBy: "tester",
			State: "failed", AcceptedAt: lcBaseTime.Add(-10 * time.Minute),
			Ended: rfTimePtr(lcBaseTime.Add(-5 * time.Minute)),
		}
		if err := env.st.insertSegment(env.db, &seg); err != nil {
			t.Fatalf("inserting segment: %v", err)
		}
		env.seedRun(seg.ID, runRow{GitHubRunID: 7951, Started: rfTimePtr(lcBaseTime.Add(-8 * time.Minute))})
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("runRound() error = %v", err)
		}
		if calls := env.client.attemptCallsSnapshot(); len(calls) != 0 {
			t.Fatalf("attempt calls = %+v, want none", calls)
		}
		if _, ok := env.svc.actorByTarget(target); ok {
			t.Fatalf("actor created for invalid target %s", target)
		}
	})
}

// TestRunFollowupExpiryAndLimit checks the 24-hour tracking expiry warning
// lifecycle and the five-item per-round cap.
func TestRunFollowupExpiryAndLimit(t *testing.T) {
	t.Run("expires after tracking age and prunes warnings", func(t *testing.T) {
		env := newRFEnv(t, nil)
		env.seedTarget(nil)
		seg := env.seedSegment("train/main/never-ends", "head-never", "segment", "failed", nil, func(row *segmentRow) {
			row.AcceptedAt = lcBaseTime.Add(-10 * time.Minute)
			row.Ended = rfTimePtr(lcBaseTime.Add(-5 * time.Minute))
		})
		run := env.seedRun(seg.ID, runRow{GitHubRunID: 7501, Started: rfTimePtr(lcBaseTime)})
		env.client.setAttempt(7501, 1, rfAttemptRun(7501, 1, "in_progress", "", lcBaseTime, lcBaseTime, run.URL))
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("initial runRound: %v", err)
		}
		if calls := len(env.client.attemptCallsSnapshot()); calls != 1 {
			t.Fatalf("attempt calls = %d, want 1", calls)
		}
		env.clock.Advance(23*time.Hour + 59*time.Minute)
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("runRound at 23h59m: %v", err)
		}
		if calls := len(env.client.attemptCallsSnapshot()); calls != 2 {
			t.Fatalf("attempt calls at 23h59m = %d, want 2", calls)
		}
		if warnings := rfLogCount(env.logs, "WARN", "train run follow-up expired"); warnings != 0 {
			t.Fatalf("expiry WARN count at 23h59m = %d, want 0", warnings)
		}
		env.clock.Advance(time.Minute)
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("runRound at 24h: %v", err)
		}
		if calls := len(env.client.attemptCallsSnapshot()); calls != 2 {
			t.Fatalf("attempt calls at 24h = %d, want 2", calls)
		}
		if warnings := rfLogCount(env.logs, "WARN", "train run follow-up expired"); warnings != 1 {
			t.Fatalf("expiry WARN count at 24h = %d, want 1; logs:\n%s", warnings, env.logs.String())
		}
		for _, line := range rfLogLines(env.logs) {
			if strings.Contains(line, "train run follow-up expired") {
				for _, want := range []string{fmt.Sprintf("segment_id=%d", seg.ID), "run_id=7501", "attempt=1"} {
					if !strings.Contains(line, want) {
						t.Fatalf("expiry WARN %q lacks %s", line, want)
					}
				}
			}
		}
		env.clock.Advance(time.Hour)
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("runRound after expiry: %v", err)
		}
		if calls := len(env.client.attemptCallsSnapshot()); calls != 2 {
			t.Fatalf("attempt calls after extra hour = %d, want still 2", calls)
		}
		if warnings := rfLogCount(env.logs, "WARN", "train run follow-up expired"); warnings != 1 {
			t.Fatalf("expiry WARN count after extra hour = %d, want 1", warnings)
		}
		if got := env.loadRun(run.ID); got.Ended != nil {
			t.Fatalf("expired run ended = %v, want nil", got.Ended)
		}
		if _, err := env.st.finishRun(env.db, env.repo, run.ID, lcBaseTime, checkVerdictFailed, "failure"); err != nil {
			t.Fatalf("finishing expired run: %v", err)
		}
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("runRound after run left candidates: %v", err)
		}
		if got := len(env.follower.warned); got != 0 {
			t.Fatalf("warned entries after run left candidates = %d, want 0", got)
		}
		if warnings := rfLogCount(env.logs, "WARN", "train run follow-up expired"); warnings != 1 {
			t.Fatalf("expiry WARN count after prune = %d, want still 1", warnings)
		}
	})

	t.Run("already expired run warns once on first scan", func(t *testing.T) {
		env := newRFEnv(t, nil)
		env.seedTarget(nil)
		seg := env.seedSegment("train/main/expired-first-scan", "head-expired-first-scan", "segment", "failed", nil, func(row *segmentRow) {
			row.AcceptedAt = lcBaseTime.Add(-26 * time.Hour)
			row.Ended = rfTimePtr(lcBaseTime.Add(-10 * time.Minute))
		})
		run := env.seedRun(seg.ID, runRow{GitHubRunID: 7981, Started: rfTimePtr(lcBaseTime.Add(-25 * time.Hour))})
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("runRound: %v", err)
		}
		if calls := env.client.attemptCallsSnapshot(); len(calls) != 0 {
			t.Fatalf("attempt calls for expired run = %+v, want none", calls)
		}
		if warnings := rfLogCount(env.logs, "WARN", "train run follow-up expired"); warnings != 1 {
			t.Fatalf("expiry WARN count = %d, want 1; logs:\n%s", warnings, env.logs.String())
		}
		if got := env.loadRun(run.ID); got.Ended != nil {
			t.Fatalf("expired run ended = %v, want nil", got.Ended)
		}
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("second runRound: %v", err)
		}
		if warnings := rfLogCount(env.logs, "WARN", "train run follow-up expired"); warnings != 1 {
			t.Fatalf("expiry WARN count after second round = %d, want still 1", warnings)
		}
	})

	t.Run("limits rounds to five items", func(t *testing.T) {
		env := newRFEnv(t, nil)
		env.seedTarget(nil)
		segA := env.seedSegment("train/main/batch-a", "head-batch-a", "segment", "failed", nil, func(row *segmentRow) {
			row.AcceptedAt = lcBaseTime.Add(-20 * time.Minute)
			row.Ended = rfTimePtr(lcBaseTime.Add(-10 * time.Minute))
		})
		segB := env.seedSegment("train/main/batch-b", "head-batch-b", "segment", "failed", nil, func(row *segmentRow) {
			row.AcceptedAt = lcBaseTime.Add(-20 * time.Minute)
			row.Ended = rfTimePtr(lcBaseTime.Add(-10 * time.Minute))
		})
		for i := 0; i < 8; i++ {
			segID := segA.ID
			if i >= 4 {
				segID = segB.ID
			}
			runID := int64(7601 + i)
			row := env.seedRun(segID, runRow{GitHubRunID: runID, Started: rfTimePtr(lcBaseTime.Add(-15 * time.Minute))})
			env.client.setAttempt(runID, 1, rfAttemptRun(runID, 1, "in_progress", "", lcBaseTime.Add(-15*time.Minute), lcBaseTime.Add(-15*time.Minute), row.URL))
		}
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("first runRound: %v", err)
		}
		if got := len(env.client.attemptCallsSnapshot()); got != 5 {
			t.Fatalf("attempt calls after first round = %d, want 5", got)
		}
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("second runRound: %v", err)
		}
		if got := len(env.client.attemptCallsSnapshot()); got != 8 {
			t.Fatalf("attempt calls after second round = %d, want 8", got)
		}
		if err := env.follower.runRound(context.Background()); err != nil {
			t.Fatalf("third runRound: %v", err)
		}
		if got := len(env.client.attemptCallsSnapshot()); got != 8 {
			t.Fatalf("attempt calls after third round = %d, want still 8", got)
		}
	})
}

// TestRunFollowerLifecycle checks Start/Stop/WaitIdle behavior, loop
// cancellation, restart state reset and goroutine cleanup.
func TestRunFollowerLifecycle(t *testing.T) {
	t.Run("nil and unconfigured starts", func(t *testing.T) {
		var nilFollower *runFollower
		if err := nilFollower.Start(context.Background()); err != nil {
			t.Errorf("nil Start = %v, want nil", err)
		}
		if err := nilFollower.Stop(context.Background()); err != nil {
			t.Errorf("nil Stop = %v, want nil", err)
		}
		if err := nilFollower.WaitIdle(context.Background()); err != nil {
			t.Errorf("nil WaitIdle = %v, want nil", err)
		}
		noSvc := newRunFollower(nil)
		if err := noSvc.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "not configured") {
			t.Errorf("Start without service = %v, want not configured", err)
		}
		noDB := newRunFollower(&Service{})
		if err := noDB.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "not configured") {
			t.Errorf("Start without database = %v, want not configured", err)
		}
	})

	t.Run("start stop wait idle and no goroutine", func(t *testing.T) {
		env := newRFEnv(t, nil)
		env.seedTarget(nil)
		seg := env.seedSegment("train/main/loop-start", "head-loop-start", "segment", "failed", nil, func(row *segmentRow) {
			row.AcceptedAt = lcBaseTime.Add(-20 * time.Minute)
			row.Ended = rfTimePtr(lcBaseTime.Add(-10 * time.Minute))
		})
		run := env.seedRun(seg.ID, runRow{GitHubRunID: 7001, Started: rfTimePtr(lcBaseTime.Add(-15 * time.Minute))})
		env.client.setAttempt(7001, 1, rfAttemptRun(7001, 1, "completed", "failure", lcBaseTime.Add(-15*time.Minute), lcBaseTime.Add(-5*time.Minute), run.URL))
		follower := env.follower
		if err := follower.Start(context.Background()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		if err := follower.Start(context.Background()); err != nil {
			t.Errorf("second Start: %v, want nil", err)
		}
		env.clock.waitForAfter(t)
		env.clock.Advance(defaultPollInterval)
		env.clock.waitForAfter(t)
		if got := env.loadRun(run.ID); got.Ended == nil || !got.Ended.Equal(lcBaseTime.Add(-5*time.Minute)) {
			t.Fatalf("loop round did not finish run: %+v", got)
		}
		ctx, cancel := context.WithTimeout(context.Background(), rfHang)
		defer cancel()
		if err := follower.WaitIdle(ctx); err != nil {
			t.Errorf("WaitIdle during loop: %v", err)
		}
		if err := follower.Stop(ctx); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		rfWaitGoroutineGone(t, "train.(*runFollower).loop")
		if err := follower.Stop(ctx); err != nil {
			t.Errorf("second Stop: %v, want nil", err)
		}
		if err := follower.WaitIdle(ctx); err != nil {
			t.Errorf("WaitIdle after Stop: %v", err)
		}
		follower.mu.Lock()
		started, done, cancelFunc := follower.started, follower.done, follower.cancel
		follower.mu.Unlock()
		if started || done != nil || cancelFunc != nil {
			t.Errorf("follower state after Stop = started:%v done:%v cancel:%v, want false/nil/nil", started, done, cancelFunc)
		}
	})

	t.Run("wait idle waits for busy round", func(t *testing.T) {
		env := newRFEnv(t, nil)
		env.seedTarget(nil)
		seg := env.seedSegment("train/main/idle-busy", "head-idle-busy", "segment", "failed", nil, func(row *segmentRow) {
			row.AcceptedAt = lcBaseTime.Add(-20 * time.Minute)
			row.Ended = rfTimePtr(lcBaseTime.Add(-10 * time.Minute))
		})
		run := env.seedRun(seg.ID, runRow{GitHubRunID: 7900, Started: rfTimePtr(lcBaseTime.Add(-15 * time.Minute))})
		started := make(chan struct{})
		release := make(chan struct{})
		env.client.setAttemptHook(func(ctx context.Context, runID int64, attempt int) (github.WorkflowRun, error, bool) {
			close(started)
			select {
			case <-release:
				return rfAttemptRun(7900, 1, "completed", "failure", lcBaseTime.Add(-15*time.Minute), lcBaseTime.Add(-5*time.Minute), run.URL), nil, true
			case <-ctx.Done():
				return github.WorkflowRun{}, ctx.Err(), true
			}
		})
		roundDone := make(chan error, 1)
		go func() { roundDone <- env.follower.runRound(context.Background()) }()
		rfWaitSignal(t, started, "blocked attempt")
		shortCtx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		if err := env.follower.WaitIdle(shortCtx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("WaitIdle while busy = %v, want deadline exceeded", err)
		}
		close(release)
		if err := <-roundDone; err != nil {
			t.Fatalf("runRound error = %v", err)
		}
		ctx, cancelWait := context.WithTimeout(context.Background(), rfHang)
		defer cancelWait()
		if err := env.follower.WaitIdle(ctx); err != nil {
			t.Fatalf("WaitIdle after release = %v", err)
		}
		if got := env.loadRun(run.ID); got.Ended == nil {
			t.Fatalf("run ended = nil after busy round, want backfilled")
		}
	})

	t.Run("stop cancels stuck request", func(t *testing.T) {
		env := newRFEnv(t, nil)
		env.seedTarget(nil)
		seg := env.seedSegment("train/main/stop-stuck", "head-stop", "segment", "failed", nil, func(row *segmentRow) {
			row.AcceptedAt = lcBaseTime.Add(-20 * time.Minute)
			row.Ended = rfTimePtr(lcBaseTime.Add(-10 * time.Minute))
		})
		run := env.seedRun(seg.ID, runRow{GitHubRunID: 7971, Started: rfTimePtr(lcBaseTime.Add(-15 * time.Minute))})
		started := make(chan struct{})
		env.client.setAttemptHook(func(ctx context.Context, runID int64, attempt int) (github.WorkflowRun, error, bool) {
			close(started)
			<-ctx.Done()
			return github.WorkflowRun{}, ctx.Err(), true
		})
		follower := env.follower
		if err := follower.Start(context.Background()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		env.clock.waitForAfter(t)
		env.clock.Advance(defaultPollInterval)
		rfWaitSignal(t, started, "stuck attempt")
		stopCtx, cancelStop := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancelStop()
		stopStart := time.Now()
		if err := follower.Stop(stopCtx); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if elapsed := time.Since(stopStart); elapsed >= 2*time.Second {
			t.Fatalf("Stop took %v, want less than 2s", elapsed)
		}
		if got := env.loadRun(run.ID); got.Ended != nil {
			t.Fatalf("run ended = %v, want nil after stop", got.Ended)
		}
		if events := env.eventsOfType("main", "run_finished"); len(events) != 0 {
			t.Fatalf("run_finished events = %+v, want none", events)
		}
		if lines := rfLogLines(env.logs); len(lines) != 0 {
			t.Fatalf("logs = %v, want no log on context cancellation", lines)
		}
	})

	t.Run("context cancellation stops loop", func(t *testing.T) {
		env := newRFEnv(t, nil)
		loopCtx, cancel := context.WithCancel(context.Background())
		if err := env.follower.Start(loopCtx); err != nil {
			t.Fatalf("Start: %v", err)
		}
		env.clock.waitForAfter(t)
		cancel()
		rfWaitGoroutineGone(t, "train.(*runFollower).loop")
		stopCtx, stopCancel := context.WithTimeout(context.Background(), rfHang)
		defer stopCancel()
		if err := env.follower.Stop(stopCtx); err != nil {
			t.Errorf("Stop after cancel: %v, want nil", err)
		}
		if err := env.follower.WaitIdle(stopCtx); err != nil {
			t.Errorf("WaitIdle after cancel: %v, want nil", err)
		}
	})

	t.Run("restart resets state", func(t *testing.T) {
		env := newRFEnv(t, nil)
		env.seedTarget(nil)
		seg := env.seedSegment("train/main/same-follower-restart", "head-same-follower-restart", "segment", "failed", nil, func(row *segmentRow) {
			row.AcceptedAt = lcBaseTime.Add(-2 * time.Hour)
			row.Ended = rfTimePtr(lcBaseTime.Add(-10 * time.Minute))
		})
		oldStarted := lcBaseTime.Add(-2 * time.Hour)
		openRun := env.seedRun(seg.ID, runRow{GitHubRunID: 7962, Started: rfTimePtr(oldStarted)})
		missingRun := env.seedRun(seg.ID, runRow{GitHubRunID: 7963, Started: rfTimePtr(lcBaseTime.Add(-5 * time.Minute))})
		env.seedRun(seg.ID, runRow{GitHubRunID: 7964, Started: rfTimePtr(lcBaseTime.Add(-25 * time.Hour))})
		env.client.setAttempt(7962, 1, rfAttemptRun(7962, 1, "in_progress", "", oldStarted, oldStarted, openRun.URL))
		follower := env.follower
		if err := follower.Start(context.Background()); err != nil {
			t.Fatalf("first Start: %v", err)
		}
		env.clock.waitForAfter(t)
		env.clock.Advance(defaultPollInterval)
		env.clock.waitForAfter(t)
		firstCalls := env.client.attemptCallsSnapshot()
		if len(firstCalls) != 2 {
			t.Fatalf("first round attempt calls = %+v, want open and missing runs", firstCalls)
		}
		if warnings := rfLogCount(env.logs, "WARN", "train run follow-up expired"); warnings != 1 {
			t.Fatalf("first round expiry WARN count = %d, want 1", warnings)
		}
		stopCtx, cancelStop := context.WithTimeout(context.Background(), rfHang)
		if err := follower.Stop(stopCtx); err != nil {
			cancelStop()
			t.Fatalf("Stop: %v", err)
		}
		cancelStop()

		updatedAt := lcBaseTime.Add(30 * time.Second)
		env.client.setAttempt(7962, 1, rfAttemptRun(7962, 1, "completed", "success", oldStarted, updatedAt, openRun.URL))
		missingStarted := lcBaseTime.Add(-5 * time.Minute)
		env.client.setAttempt(7963, 1, rfAttemptRun(7963, 1, "in_progress", "", missingStarted, missingStarted, missingRun.URL))
		env.clock.Advance(10 * time.Second)
		if err := follower.Start(context.Background()); err != nil {
			t.Fatalf("second Start: %v", err)
		}
		env.clock.waitForAfter(t)
		env.clock.Advance(defaultPollInterval)
		env.clock.waitForAfter(t)
		allCalls := env.client.attemptCallsSnapshot()
		if len(allCalls) != 4 {
			t.Fatalf("attempt calls after restart = %+v, want 4", allCalls)
		}
		seen := map[rfRunRef]int{}
		for _, call := range allCalls[2:] {
			seen[call]++
		}
		for _, want := range []rfRunRef{{RunID: 7962, Attempt: 1}, {RunID: 7963, Attempt: 1}} {
			if seen[want] != 1 {
				t.Fatalf("restarted round queried %+v %d times, want 1; all calls=%+v", want, seen[want], allCalls)
			}
		}
		got := env.loadRun(openRun.ID)
		if got.Ended == nil || !got.Ended.Equal(updatedAt) || got.Verdict != checkVerdictPassed || got.Conclusion != "success" {
			t.Fatalf("open run after restart = ended %v verdict %q conclusion %q", got.Ended, got.Verdict, got.Conclusion)
		}
		if missingEnd := env.loadRun(missingRun.ID).Ended; missingEnd != nil {
			t.Fatalf("still-running run ended = %v, want nil", missingEnd)
		}
		if warnings := rfLogCount(env.logs, "WARN", "train run follow-up expired"); warnings != 2 {
			t.Fatalf("expiry WARN count after restart = %d, want 2", warnings)
		}
		if events := env.eventsOfType("main", "run_finished"); len(events) != 1 || events[0].RunID != 7962 {
			t.Fatalf("run_finished events = %+v, want one for 7962", events)
		}
	})
}

func rfFuncPointer(fn any) uintptr {
	if fn == nil {
		return 0
	}
	value := reflect.ValueOf(fn)
	if value.Kind() != reflect.Func || value.IsNil() {
		return 0
	}
	return value.Pointer()
}

func rfRequireHooksUnchanged(t *testing.T, want, got runtimeHooks) {
	t.Helper()
	fields := []struct {
		name      string
		want, got any
	}{
		{"newArbiter", want.newArbiter, got.newArbiter},
		{"newActionExecutor", want.newActionExecutor, got.newActionExecutor},
		{"registerCheckActions", want.registerCheckActions, got.registerCheckActions},
		{"newTickExtension", want.newTickExtension, got.newTickExtension},
		{"newCleanupLoop", want.newCleanupLoop, got.newCleanupLoop},
		{"newCapacityPoller", want.newCapacityPoller, got.newCapacityPoller},
		{"newRunFollower", want.newRunFollower, got.newRunFollower},
		{"newStatusSource", want.newStatusSource, got.newStatusSource},
		{"newPostCommitHooks", want.newPostCommitHooks, got.newPostCommitHooks},
		{"runTick", want.runTick, got.runTick},
		{"tryTick", want.tryTick, got.tryTick},
		{"bootstrapRuntime", want.bootstrapRuntime, got.bootstrapRuntime},
	}
	for _, field := range fields {
		if rfFuncPointer(field.want) != rfFuncPointer(field.got) {
			t.Errorf("%s changed: want %x got %x", field.name, rfFuncPointer(field.want), rfFuncPointer(field.got))
		}
	}
	if (want.stages == nil) != (got.stages == nil) {
		t.Errorf("stages changed: want %v got %v", want.stages, got.stages)
	} else if want.stages != nil && want.stages != got.stages {
		t.Errorf("stages changed: want %T got %T", want.stages, got.stages)
	}
}

// TestRunFollowerSeamRegistration checks the follower hook registration is
// idempotent, nil-safe and leaves every other runtime hook untouched.
func TestRunFollowerSeamRegistration(t *testing.T) {
	saved := runtimeSeams
	t.Cleanup(func() { runtimeSeams = saved })

	sentinelBg := &cleanupTestBackground{}
	sentinelHooks := runtimeHooks{
		newArbiter:           func(*Service) failureArbiterRuntime { return nil },
		newActionExecutor:    func(*Service) actionRuntime { return nil },
		registerCheckActions: func(*Service, failureArbiterRuntime, actionRuntime) {},
		newTickExtension:     func(*Service, failureArbiterRuntime, actionRuntime) tickExtension { return noopTickExtension{} },
		newCleanupLoop:       func(*Service) backgroundService { return sentinelBg },
		newCapacityPoller:    func(*Service, failureArbiterRuntime) backgroundService { return nil },
		newRunFollower:       func(*Service) backgroundService { return sentinelBg },
		newStatusSource:      func(*Service) statusSource { return nil },
		newPostCommitHooks: func(*Service, failureArbiterRuntime, actionRuntime) runtimePostCommitHooks {
			return runtimePostCommitHooks{}
		},
		stages:           noopTickStages{},
		runTick:          func(*targetActor, context.Context) error { return nil },
		tryTick:          func(*targetActor, context.Context) (bool, error) { return false, nil },
		bootstrapRuntime: func(*Service, context.Context) {},
	}
	runtimeSeams = sentinelHooks
	registerRunFollowerSeam()
	if got := runtimeSeams.newRunFollower(nil); got != sentinelBg {
		t.Errorf("registerRunFollowerSeam overwrote existing hook: got %v, want sentinel", got)
	}
	rfRequireHooksUnchanged(t, sentinelHooks, runtimeSeams)

	runtimeSeams.newRunFollower = nil
	registerRunFollowerSeam()
	if runtimeSeams.newRunFollower == nil {
		t.Fatal("registerRunFollowerSeam did not install the follower hook")
	}
	expected := sentinelHooks
	expected.newRunFollower = runtimeSeams.newRunFollower
	rfRequireHooksUnchanged(t, expected, runtimeSeams)
	if got := runtimeSeams.newRunFollower(nil); got != nil {
		t.Errorf("registered follower hook for nil service = %v, want nil", got)
	}
	pointer := rfFuncPointer(runtimeSeams.newRunFollower)
	registerRunFollowerSeam()
	if got := rfFuncPointer(runtimeSeams.newRunFollower); got != pointer {
		t.Errorf("registerRunFollowerSeam is not idempotent: pointer %x, want %x", got, pointer)
	}

	env := newRFEnv(t, func(cfg *Config) {
		cfg.PollInterval = 30 * time.Second
	})
	ext := runtimeSeams.newRunFollower(env.svc)
	follower, ok := ext.(*runFollower)
	if !ok || follower == nil {
		t.Fatalf("registered follower hook for service = %T, want *runFollower", ext)
	}
	if follower.svc != env.svc || follower.interval != 30*time.Second || follower.clk != env.clock {
		t.Errorf("registered follower = svc %p interval %v clk %v, want service/config clock", follower.svc, follower.interval, follower.clk)
	}
	rfRequireHooksUnchanged(t, expected, runtimeSeams)
}

// TestRunFollowupSiblingInitHookIsolation simulates sibling units' init hooks
// being present in runtimeSeams and verifies test env construction strips them
// so post-commit hooks stay nil and the fake action runtime still gets kicked.
func TestRunFollowupSiblingInitHookIsolation(t *testing.T) {
	calls := installSiblingInitHookSpy(t)
	simulated := runtimeSeams

	env := newRFEnv(t, nil)
	if *calls != 0 {
		t.Fatalf("sibling init hooks called %d times during newRFEnv, want 0", *calls)
	}
	if env.svc.pendingActionHook != nil || env.svc.voidSegmentHook != nil ||
		env.svc.targetMissingHook != nil || env.svc.landedHook != nil {
		t.Fatalf("service wired sibling post-commit hooks: void=%T pending=%T missing=%T landed=%T",
			env.svc.voidSegmentHook, env.svc.pendingActionHook, env.svc.targetMissingHook, env.svc.landedHook)
	}
	if env.svc.statusSource != nil {
		t.Fatalf("service wired sibling status source %T, want nil", env.svc.statusSource)
	}
	if _, ok := env.svc.tickExtension.(noopTickExtension); !ok {
		t.Fatalf("service tick extension = %T, want noopTickExtension", env.svc.tickExtension)
	}
	if _, ok := env.svc.stages().(checkLifecycleStages); !ok {
		t.Fatalf("service stages = %T, want checkLifecycleStages", env.svc.stages())
	}
	if len(env.svc.extensions) != 0 {
		t.Fatalf("service extensions = %#v, want none under baseline isolation", env.svc.extensions)
	}
	rfRequireHooksUnchanged(t, simulated, runtimeSeams)

	env.seedTarget(nil)
	pr := 21
	branch, head := "train/main/sibling-isolation", "head-sibling-isolation"
	seg := env.seedVoidedSegmentAt(branch, head, &pr, lcBaseTime.Add(-time.Minute))
	env.seedRequiredUnitSuite(seg, 8110)
	started := lcBaseTime.Add(-30 * time.Second)
	env.gh.setWorkflowRuns(head, rfLookupRun(9410, "pull_request", head, branch, 8110, 1, "in_progress", "", started, started))
	if err := env.follower.runRound(context.Background()); err != nil {
		t.Fatalf("runRound under sibling hooks: %v", err)
	}
	if actions := env.cancelRunActions(seg.ID); len(actions) != 1 {
		t.Fatalf("cancel_run actions = %+v, want 1", actions)
	}
	if got := env.act.kickCount(); got != 1 {
		t.Fatalf("action kick count = %d, want 1 under sibling hooks", got)
	}

	db := newStoreTestDB(t)
	envA := wrapRFEnv(t, newIsolatedLCEnv(t, 73, nil, db))
	envB := wrapRFEnv(t, newIsolatedLCEnv(t, 74, nil, db))
	for _, pairEnv := range []*rfEnv{envA, envB} {
		if pairEnv.svc.pendingActionHook != nil || pairEnv.svc.voidSegmentHook != nil ||
			pairEnv.svc.targetMissingHook != nil || pairEnv.svc.landedHook != nil {
			t.Fatalf("pair env %s wired sibling post-commit hooks", pairEnv.repo)
		}
		if pairEnv.svc.statusSource != nil || len(pairEnv.svc.extensions) != 0 {
			t.Fatalf("pair env %s wired sibling providers: status=%T extensions=%d",
				pairEnv.repo, pairEnv.svc.statusSource, len(pairEnv.svc.extensions))
		}
	}
	if *calls != 0 {
		t.Fatalf("sibling init hooks called %d times for pair envs, want 0", *calls)
	}
	rfRequireHooksUnchanged(t, simulated, runtimeSeams)
}

// TestRunFollowupProjectIsolation checks two Services sharing one database on
// the same target keep runs, events and actions project-scoped.
func TestRunFollowupProjectIsolation(t *testing.T) {
	newPair := func(t *testing.T) (*rfEnv, *rfEnv) {
		t.Helper()
		db := newStoreTestDB(t)
		return wrapRFEnv(t, newIsolatedLCEnv(t, 71, nil, db)),
			wrapRFEnv(t, newIsolatedLCEnv(t, 72, nil, db))
	}

	t.Run("run reconciliation", func(t *testing.T) {
		envA, envB := newPair(t)
		envA.seedTarget(nil)
		envB.seedTarget(nil)
		segA := envA.seedSegment("train/main/iso", "head-iso", "segment", "failed", nil, func(row *segmentRow) {
			row.AcceptedAt = lcBaseTime.Add(-20 * time.Minute)
			row.Ended = rfTimePtr(lcBaseTime.Add(-10 * time.Minute))
		})
		segB := envB.seedSegment("train/main/iso", "head-iso", "segment", "failed", nil, func(row *segmentRow) {
			row.AcceptedAt = lcBaseTime.Add(-20 * time.Minute)
			row.Ended = rfTimePtr(lcBaseTime.Add(-10 * time.Minute))
		})
		runA := envA.seedRun(segA.ID, runRow{GitHubRunID: 7101, Started: rfTimePtr(lcBaseTime.Add(-15 * time.Minute))})
		runB := envB.seedRun(segB.ID, runRow{GitHubRunID: 7101, Started: rfTimePtr(lcBaseTime.Add(-15 * time.Minute))})
		attempt := rfAttemptRun(7101, 1, "completed", "failure", lcBaseTime.Add(-15*time.Minute), lcBaseTime.Add(-5*time.Minute), runA.URL)
		envA.client.setAttempt(7101, 1, attempt)
		envB.client.setAttempt(7101, 1, attempt)
		if err := envA.follower.runRound(context.Background()); err != nil {
			t.Fatalf("envA runRound: %v", err)
		}
		if got := envA.loadRun(runA.ID); got.Ended == nil || !got.Ended.Equal(lcBaseTime.Add(-5*time.Minute)) {
			t.Fatalf("envA run = %+v, want ended", got)
		}
		if got := envB.loadRun(runB.ID); got.Ended != nil {
			t.Fatalf("envB run ended by envA = %v, want nil", got.Ended)
		}
		if events := envA.eventsOfType("main", "run_finished"); len(events) != 1 || events[0].SegmentID != segA.ID {
			t.Fatalf("envA events = %+v, want one run_finished for segA", events)
		}
		if events := envB.eventsOfType("main", "run_finished"); len(events) != 0 {
			t.Fatalf("envB events after envA = %+v, want none", events)
		}
		if calls := envA.client.attemptCallsSnapshot(); len(calls) != 1 {
			t.Fatalf("envA attempt calls = %+v, want 1", calls)
		}
		if calls := envB.client.attemptCallsSnapshot(); len(calls) != 0 {
			t.Fatalf("envB attempt calls = %+v, want none", calls)
		}
		if err := envB.follower.runRound(context.Background()); err != nil {
			t.Fatalf("envB runRound: %v", err)
		}
		if got := envB.loadRun(runB.ID); got.Ended == nil || !got.Ended.Equal(lcBaseTime.Add(-5*time.Minute)) {
			t.Fatalf("envB run = %+v, want ended", got)
		}
		if events := envB.eventsOfType("main", "run_finished"); len(events) != 1 || events[0].SegmentID != segB.ID {
			t.Fatalf("envB events = %+v, want one run_finished for segB", events)
		}
		if runs := envA.allRuns(); len(runs) != 1 || runs[0].Repo != envA.repo {
			t.Fatalf("envA runs = %+v, want only envA row", runs)
		}
		if runs := envB.allRuns(); len(runs) != 1 || runs[0].Repo != envB.repo {
			t.Fatalf("envB runs = %+v, want only envB row", runs)
		}
	})

	t.Run("segment lookup", func(t *testing.T) {
		envA, envB := newPair(t)
		envA.seedTarget(nil)
		envB.seedTarget(nil)
		pr := 31
		branch, head := "train/main/iso-void", "head-iso-void"
		segA := envA.seedVoidedSegmentAt(branch, head, &pr, lcBaseTime.Add(-time.Minute))
		segB := envB.seedVoidedSegmentAt(branch, head, &pr, lcBaseTime.Add(-time.Minute))
		envA.seedRequiredUnitSuite(segA, 8401)
		envB.seedRequiredUnitSuite(segB, 8401)
		started := lcBaseTime.Add(-30 * time.Second)
		run := rfLookupRun(9424, "pull_request", head, branch, 8401, 1, "in_progress", "", started, started)
		envA.gh.setWorkflowRuns(head, run)
		envB.gh.setWorkflowRuns(head, run)
		if err := envA.follower.runRound(context.Background()); err != nil {
			t.Fatalf("envA runRound: %v", err)
		}
		if calls := envA.client.workflowRunsCallsSnapshot(); len(calls) != 1 {
			t.Fatalf("envA WorkflowRuns calls = %d, want 1", len(calls))
		}
		if calls := envB.client.workflowRunsCallsSnapshot(); len(calls) != 0 {
			t.Fatalf("envB WorkflowRuns calls after envA = %d, want none", len(calls))
		}
		runsA := envA.allRuns()
		if len(runsA) != 1 || runsA[0].Repo != envA.repo || runsA[0].SegmentID != segA.ID {
			t.Fatalf("envA runs = %+v, want one row for segA", runsA)
		}
		if runsB := envB.allRuns(); len(runsB) != 0 {
			t.Fatalf("envB runs after envA = %+v, want none", runsB)
		}
		if events := envA.eventsOfType("main", "run_started"); len(events) != 1 || events[0].SegmentID != segA.ID {
			t.Fatalf("envA run_started = %+v, want one for segA", events)
		}
		if events := envB.eventsOfType("main", "run_started"); len(events) != 0 {
			t.Fatalf("envB run_started after envA = %+v, want none", events)
		}
		if actions := envA.cancelRunActions(segA.ID); len(actions) != 1 {
			t.Fatalf("envA cancel_run actions = %+v, want 1", actions)
		}
		if actions := envB.cancelRunActions(segB.ID); len(actions) != 0 {
			t.Fatalf("envB cancel_run actions after envA = %+v, want none", actions)
		}
		if err := envB.follower.runRound(context.Background()); err != nil {
			t.Fatalf("envB runRound: %v", err)
		}
		if calls := envB.client.workflowRunsCallsSnapshot(); len(calls) != 1 {
			t.Fatalf("envB WorkflowRuns calls = %d, want 1", len(calls))
		}
		runsB := envB.allRuns()
		if len(runsB) != 1 || runsB[0].Repo != envB.repo || runsB[0].SegmentID != segB.ID {
			t.Fatalf("envB runs = %+v, want one row for segB", runsB)
		}
		if runs := envA.allRuns(); len(runs) != 1 {
			t.Fatalf("envA runs after envB = %+v, want still 1", runs)
		}
		if actions := envB.cancelRunActions(segB.ID); len(actions) != 1 {
			t.Fatalf("envB cancel_run actions = %+v, want 1", actions)
		}
		if events := envB.eventsOfType("main", "run_started"); len(events) != 1 || events[0].SegmentID != segB.ID {
			t.Fatalf("envB run_started = %+v, want one for segB", events)
		}
	})
}
