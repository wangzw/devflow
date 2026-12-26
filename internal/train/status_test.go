package train

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	github "github.com/wangzw/devflow/internal/external/github"
)

const statusTestHang = 5 * time.Second

var statusTestNow = time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)

type statusTestClock struct {
	now time.Time
}

func (c *statusTestClock) Now() time.Time {
	return c.now
}

func (*statusTestClock) After(time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	return ch
}

type statusTestExternal struct {
	external.Service
	tokenCalls atomic.Int64
}

func (e *statusTestExternal) Token(context.Context) (string, error) {
	e.tokenCalls.Add(1)
	return "", errors.New("status_test: unexpected token access")
}

type statusTestGitHub struct {
	github.Client
	mu       sync.Mutex
	branches map[string]string
	errs     map[string]error
	calls    map[string]int
}

func newStatusTestGitHub() *statusTestGitHub {
	return &statusTestGitHub{
		branches: make(map[string]string),
		errs:     make(map[string]error),
		calls:    make(map[string]int),
	}
}

func (g *statusTestGitHub) setBranch(branch, sha string) {
	g.mu.Lock()
	g.branches[branch] = sha
	delete(g.errs, branch)
	g.mu.Unlock()
}

func (g *statusTestGitHub) setBranchError(branch string, err error) {
	g.mu.Lock()
	g.errs[branch] = err
	g.mu.Unlock()
}

func (g *statusTestGitHub) BranchHead(ctx context.Context, branch string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.calls == nil {
		g.calls = make(map[string]int)
	}
	g.calls[branch]++
	if err := g.errs[branch]; err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if sha, ok := g.branches[branch]; ok {
		return sha, nil
	}
	return "", &github.Error{Kind: github.NotFound, Message: "branch not found"}
}

func (g *statusTestGitHub) branchHeadCalls(branch string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.calls[branch]
}

func (g *statusTestGitHub) totalBranchHeadCalls() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	total := 0
	for _, count := range g.calls {
		total += count
	}
	return total
}

func statusTestConfig() Config {
	cfg := DefaultConfig()
	cfg.DefaultTarget = "main"
	cfg.AllowedTargets = []string{"main", "integ/*"}
	return cfg
}

func statusTestProject() external.Project {
	return external.Project{ID: 7, Name: "acme/app", Target: "main"}
}

type statusTestEnv struct {
	svc     *Service
	db      *gorm.DB
	gh      *statusTestGitHub
	clk     *statusTestClock
	cfg     Config
	project external.Project
	repo    string
	now     time.Time
}

func statusTestNewServiceWithDB(t *testing.T, db *gorm.DB, project external.Project, cfg Config, gh github.Client, clk *statusTestClock, logger *slog.Logger) *Service {
	t.Helper()
	runtimeTestUseSkeletonSeams(t)
	if clk == nil {
		clk = &statusTestClock{now: statusTestNow}
	}
	if gh == nil {
		gh = newStatusTestGitHub()
	}
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	svc, err := New(Options{
		Project:  project,
		Config:   cfg,
		DB:       db,
		External: &statusTestExternal{},
		Logger:   logger,
		Clock:    clk,
		GitHub:   gh,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), statusTestHang)
		defer cancel()
		_ = svc.Stop(ctx)
	})
	return svc
}

func newStatusTestEnvOn(t *testing.T, db *gorm.DB, project external.Project, cfg Config, gh *statusTestGitHub, clk *statusTestClock) *statusTestEnv {
	t.Helper()
	if gh == nil {
		gh = newStatusTestGitHub()
	}
	if clk == nil {
		clk = &statusTestClock{now: statusTestNow}
	}
	svc := statusTestNewServiceWithDB(t, db, project, cfg, gh, clk, nil)
	return &statusTestEnv{
		svc:     svc,
		db:      db,
		gh:      gh,
		clk:     clk,
		cfg:     cfg,
		project: project,
		repo:    svc.repoKey(),
		now:     clk.now,
	}
}

func newStatusTestEnv(t *testing.T, configure func(*Config, *statusTestGitHub)) *statusTestEnv {
	t.Helper()
	cfg := statusTestConfig()
	gh := newStatusTestGitHub()
	if configure != nil {
		configure(&cfg, gh)
	}
	return newStatusTestEnvOn(t, newStoreTestDB(t), statusTestProject(), cfg, gh, &statusTestClock{now: statusTestNow})
}

func statusTestSeedTarget(t *testing.T, env *statusTestEnv, mutate func(*targetRow)) targetRow {
	t.Helper()
	row := targetRow{
		Repo:           env.repo,
		Target:         env.cfg.DefaultTarget,
		TargetHead:     "target-head",
		NextBase:       "next-base",
		LastLandedHead: "target-head",
		Updated:        env.now,
	}
	if mutate != nil {
		mutate(&row)
	}
	if err := env.svc.store.createTarget(env.db, row); err != nil {
		t.Fatalf("seeding target %s: %v", row.Target, err)
	}
	return row
}

func statusTestSeedSegment(t *testing.T, env *statusTestEnv, branch string, mutate func(*segmentRow)) segmentRow {
	t.Helper()
	row := segmentRow{
		Repo:        env.repo,
		Target:      env.cfg.DefaultTarget,
		Branch:      branch,
		Kind:        "segment",
		Base:        "base",
		Head:        branch + "-head",
		Tag:         "tag-" + branch,
		RequestedBy: "tester",
		State:       "accepted",
		AcceptedAt:  env.now,
	}
	if mutate != nil {
		mutate(&row)
	}
	if err := env.svc.store.insertSegment(env.db, &row); err != nil {
		t.Fatalf("seeding segment %s: %v", branch, err)
	}
	return row
}

func statusTestSeedSubmitWindow(t *testing.T, env *statusTestEnv, mutate func(*submitWindowRow)) submitWindowRow {
	t.Helper()
	row := submitWindowRow{
		Repo:        env.repo,
		Target:      env.cfg.DefaultTarget,
		SessionID:   1,
		Tag:         "tag",
		RequestedBy: "tester",
		Segments:    1,
		State:       string(submitWindowWaiting),
		ClaimedAt:   env.now,
	}
	if mutate != nil {
		mutate(&row)
	}
	if err := env.db.Create(&row).Error; err != nil {
		t.Fatalf("seeding submit window for session %d: %v", row.SessionID, err)
	}
	return row
}

func statusTestSeedRun(t *testing.T, env *statusTestEnv, segmentID, githubRunID int64, attempt int, started, ended *time.Time) runRow {
	t.Helper()
	row := runRow{
		Repo:        env.repo,
		SegmentID:   segmentID,
		GitHubRunID: githubRunID,
		RunAttempt:  attempt,
		Started:     started,
		Ended:       ended,
	}
	if err := env.svc.store.insertRun(env.db, &row); err != nil {
		t.Fatalf("seeding run %d: %v", githubRunID, err)
	}
	return row
}

func statusTestSeedFailure(t *testing.T, env *statusTestEnv, segmentID int64, row failureRow, diffFilesJSON string, diffFileCount int) {
	t.Helper()
	if err := env.svc.store.insertFailure(env.db, env.repo, segmentID, row, diffFilesJSON, diffFileCount); err != nil {
		t.Fatalf("seeding failure for segment %d: %v", segmentID, err)
	}
}

func statusTestSeedCheckRun(t *testing.T, env *statusTestEnv, runID, segmentID, checkRunID int64, name, state, conclusion string) {
	t.Helper()
	row := checkRunRow{
		Repo:       env.repo,
		RunID:      &runID,
		SegmentID:  segmentID,
		CheckRunID: checkRunID,
		Name:       name,
		State:      state,
		Conclusion: conclusion,
	}
	if err := env.svc.store.insertCheckRun(env.db, &row); err != nil {
		t.Fatalf("seeding check run %d: %v", checkRunID, err)
	}
}

func statusTestSeedLandAction(t *testing.T, env *statusTestEnv, target string, intent actionIntent, status actionOutcome, result actionResult) int64 {
	t.Helper()
	intent.Kind = actionKindLand
	rawIntent, err := json.Marshal(intent)
	if err != nil {
		t.Fatalf("encoding land intent: %v", err)
	}
	rawResult, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("encoding land result: %v", err)
	}
	id, err := env.svc.store.insertAction(env.db, actionRow{
		Repo:    env.repo,
		Target:  target,
		Kind:    actionKindLand,
		Intent:  string(rawIntent),
		Result:  string(rawResult),
		Status:  string(status),
		Created: env.now,
	})
	if err != nil {
		t.Fatalf("seeding land action: %v", err)
	}
	return id
}

func statusTestIntPtr(v int) *int              { return &v }
func statusTestInt64Ptr(v int64) *int64        { return &v }
func statusTestStringPtr(v string) *string     { return &v }
func statusTestTimePtr(v time.Time) *time.Time { return &v }

func statusTestDecodeJSON(t *testing.T, value any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encoding response: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decoding response %s: %v", raw, err)
	}
	return decoded
}

type statusTestSource struct {
	resources    map[string]ResourceStatus
	resourcesFor func(target string) map[string]ResourceStatus
	segment      func(segmentRow) (segmentRuntimeInfo, error)
	segmentTx    func(*gorm.DB, segmentRow) (segmentRuntimeInfo, error)
	target       func(targetRow) (targetRuntimeInfo, error)
	targetTx     func(*gorm.DB, targetRow) (targetRuntimeInfo, error)
}

func (s *statusTestSource) Resources(target string) map[string]ResourceStatus {
	if s == nil {
		return nil
	}
	if s.resourcesFor != nil {
		return s.resourcesFor(target)
	}
	return s.resources
}

func (s *statusTestSource) SegmentRuntime(tx *gorm.DB, seg segmentRow) (segmentRuntimeInfo, error) {
	if s == nil {
		return segmentRuntimeInfo{}, nil
	}
	if s.segmentTx != nil {
		return s.segmentTx(tx, seg)
	}
	if s.segment != nil {
		return s.segment(seg)
	}
	return segmentRuntimeInfo{}, nil
}

func (s *statusTestSource) TargetRuntime(tx *gorm.DB, row targetRow) (targetRuntimeInfo, error) {
	if s == nil {
		return targetRuntimeInfo{}, nil
	}
	if s.targetTx != nil {
		return s.targetTx(tx, row)
	}
	if s.target != nil {
		return s.target(row)
	}
	return targetRuntimeInfo{}, nil
}

type statusTestBlocked struct {
	blocked bool
	detail  string
}

type statusTestArbiter struct {
	seamTestArbiter
	mu                sync.Mutex
	resources         map[string]ResourceSnapshot
	labels            []string
	blocked           map[int64]statusTestBlocked
	onResourceBlocked func(segmentRow)
	blockedSegments   []segmentRow
}

func (a *statusTestArbiter) ResourceView() map[string]ResourceSnapshot {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.resources == nil {
		return nil
	}
	out := make(map[string]ResourceSnapshot, len(a.resources))
	for pool, snapshot := range a.resources {
		out[pool] = snapshot
	}
	return out
}

func (a *statusTestArbiter) SelfHostedLabels() []string {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.labels...)
}

func (a *statusTestArbiter) resourceBlocked(seg segmentRow) (bool, string) {
	if a == nil {
		return false, ""
	}
	a.mu.Lock()
	a.blockedSegments = append(a.blockedSegments, seg)
	entry := a.blocked[seg.ID]
	hook := a.onResourceBlocked
	a.mu.Unlock()
	if hook != nil {
		hook(seg)
	}
	return entry.blocked, entry.detail
}

func (a *statusTestArbiter) blockedCalls() []segmentRow {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]segmentRow(nil), a.blockedSegments...)
}

type statusTestLogRecord struct {
	level slog.Level
	msg   string
	attrs map[string]any
}

type statusTestLogHandler struct {
	mu      sync.Mutex
	records []statusTestLogRecord
}

func (*statusTestLogHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *statusTestLogHandler) Handle(_ context.Context, r slog.Record) error {
	attrs := make(map[string]any)
	r.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.Any()
		return true
	})
	h.mu.Lock()
	defer h.mu.Unlock()
	h.records = append(h.records, statusTestLogRecord{level: r.Level, msg: r.Message, attrs: attrs})
	return nil
}

func (h *statusTestLogHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *statusTestLogHandler) WithGroup(string) slog.Handler      { return h }

func (h *statusTestLogHandler) snapshot() []statusTestLogRecord {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]statusTestLogRecord(nil), h.records...)
}

func statusTestRequireProblem(t *testing.T, err error, status int, urn, title, detail string) *apperr.Error {
	t.Helper()
	if err == nil {
		t.Fatalf("error = nil, want %d %s", status, urn)
	}
	var perr *apperr.Error
	if !errors.As(err, &perr) || perr == nil {
		t.Fatalf("error = %T %v, want *apperr.Error", err, err)
	}
	wire := apperr.Problem(perr)
	if wire.Status != status || wire.Type != urn || wire.Title != title || wire.Detail != detail {
		t.Errorf("problem = %+v (problem %+v), want status=%d type=%q title=%q detail=%q", perr, wire, status, urn, title, detail)
	}
	return perr
}

func statusTestRequireBaseProblem(t *testing.T, err error) *apperr.Error {
	t.Helper()
	return statusTestRequireProblem(t, err, http.StatusInternalServerError, "urn:devflow:internal", http.StatusText(http.StatusInternalServerError), "internal server error")
}

// TestStatusSnapshotShapeAndFields checks the complete status snapshot shape,
// segment ordering, ended-segment exclusion, and runtime-driven failure data.
func TestStatusSnapshotShapeAndFields(t *testing.T) {
	const (
		targetHead = "8da2e6120975e75b0934c9b8b9c9fb6efcbcfb2a"
		nextBase   = "c1d2e3f4a5b6c7d8e9f0a1b2c3d4e5f6a7b8c9d0"
		head1      = "4b1d0e9c2a7f63e815d40c9b7a2e1f0d3c5b6a78"
		head2      = "f3a9b0c1d2e3f4a5b6c7d8e9f0a1b2c3d4e5f6a7"
		head3      = "d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e0"
	)
	observed := time.Date(2026, 12, 14, 8, 45, 0, 0, time.UTC)
	accepted1 := time.Date(2026, 12, 14, 8, 50, 0, 0, time.UTC)
	accepted2 := time.Date(2026, 12, 14, 8, 52, 0, 0, time.UTC)
	accepted3 := time.Date(2026, 12, 14, 8, 54, 0, 0, time.UTC)

	env := newStatusTestEnv(t, nil)
	statusTestSeedTarget(t, env, func(row *targetRow) {
		row.TargetHead = targetHead
		row.NextBase = nextBase
		row.LastLandedHead = targetHead
		row.ObservedAt = statusTestTimePtr(observed)
		row.LastCursor = 1842
	})
	seg1 := statusTestSeedSegment(t, env, "train/main/20261214-093000", func(row *segmentRow) {
		row.Base = targetHead
		row.Head = head1
		row.State = "passed"
		row.CheckPR = statusTestIntPtr(101)
		row.Tag = "issue-61"
		row.RequestedBy = "engineer/session-a"
		row.AcceptedAt = accepted1
	})
	seg2 := statusTestSeedSegment(t, env, "train/main/20261214-093500", func(row *segmentRow) {
		row.Base = head1
		row.Head = head2
		row.State = "failed"
		row.CheckPR = statusTestIntPtr(102)
		row.Tag = "issue-66"
		row.RequestedBy = "engineer/session-b"
		row.AcceptedAt = accepted2
	})
	seg3 := statusTestSeedSegment(t, env, "train/main/20261214-093900", func(row *segmentRow) {
		row.Base = head2
		row.Head = head3
		row.State = "checking"
		row.Tag = "issue-70"
		row.RequestedBy = "engineer/session-c"
		row.AcceptedAt = accepted3
	})
	_ = statusTestSeedSegment(t, env, "train/main/20261214-090000", func(row *segmentRow) {
		row.State = "landed"
		row.Ended = statusTestTimePtr(time.Date(2026, 12, 14, 8, 40, 0, 0, time.UTC))
	})

	failure := &FailureEvidence{
		Checks: []FailureCheck{{
			Check:      "unit",
			AppID:      15368,
			Source:     "check_run",
			RunID:      statusTestInt64Ptr(902),
			Job:        statusTestStringPtr("unit"),
			Tests:      []string{"TestCacheEviction"},
			Conclusion: statusTestStringPtr("failure"),
			LogURL:     statusTestStringPtr("https://github.com/example/project/actions/runs/902"),
		}},
		DiffFiles:     []string{"internal/cache/eviction.go"},
		DiffFileCount: 1,
		Attempts:      1,
	}
	env.svc.statusSource = &statusTestSource{
		segment: func(seg segmentRow) (segmentRuntimeInfo, error) {
			info := segmentRuntimeInfo{Failure: failure}
			if seg.ID == seg3.ID {
				info.WaitingForCheck = "2 required checks pending"
			}
			return info, nil
		},
	}

	resp, cursor, err := env.svc.StatusWithCursor(context.Background(), StatusRequest{Target: "main"})
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if resp.Target != "main" || resp.TargetHead != targetHead || resp.NextBase != nextBase {
		t.Errorf("target fields = %q/%q/%q, want main/%q/%q", resp.Target, resp.TargetHead, resp.NextBase, targetHead, nextBase)
	}
	if !resp.ObservedAt.Equal(observed) || cursor != 1842 {
		t.Errorf("observed_at=%v cursor=%d, want %v/1842", resp.ObservedAt, cursor, observed)
	}
	if resp.Broken != nil {
		t.Errorf("broken = %+v, want nil", resp.Broken)
	}
	if resp.Paused.Paused {
		t.Errorf("paused = %+v, want false", resp.Paused)
	}
	if _, ok := resp.Resources["hosted"]; !ok {
		t.Errorf("resources = %+v, want hosted pool", resp.Resources)
	}
	if len(resp.Segments) != 3 {
		t.Fatalf("segments = %+v, want 3 open segments", resp.Segments)
	}
	wantIDs := []int64{seg1.ID, seg2.ID, seg3.ID}
	for i, wantID := range wantIDs {
		if resp.Segments[i].SegmentID != wantID {
			t.Errorf("segment %d id = %d, want %d", i, resp.Segments[i].SegmentID, wantID)
		}
	}

	first := resp.Segments[0]
	if first.Kind != "segment" || first.Branch != "train/main/20261214-093000" || first.Base != targetHead || first.Head != head1 {
		t.Errorf("first segment identity = %+v", first)
	}
	if first.State != "passed" || first.CheckPR == nil || *first.CheckPR != 101 || first.Tag != "issue-61" || first.RequestedBy != "engineer/session-a" {
		t.Errorf("first segment fields = %+v", first)
	}
	if !first.AcceptedAt.Equal(accepted1) || first.BlockedBy != "none" || first.BlockedDetail != nil || first.Failure != nil {
		t.Errorf("first segment status = %+v", first)
	}

	second := resp.Segments[1]
	if second.State != "failed" || second.CheckPR == nil || *second.CheckPR != 102 || second.Tag != "issue-66" || second.RequestedBy != "engineer/session-b" {
		t.Errorf("second segment fields = %+v", second)
	}
	if !second.AcceptedAt.Equal(accepted2) || second.BlockedBy != "failure_pending" || second.BlockedDetail != nil {
		t.Errorf("second segment block = %+v", second)
	}
	if !reflect.DeepEqual(second.Failure, failure) {
		t.Errorf("second segment failure = %+v, want %+v", second.Failure, failure)
	}

	third := resp.Segments[2]
	if third.State != "checking" || third.CheckPR != nil || third.Tag != "issue-70" || third.RequestedBy != "engineer/session-c" {
		t.Errorf("third segment fields = %+v", third)
	}
	if !third.AcceptedAt.Equal(accepted3) || third.BlockedBy != "waiting_for_check" || third.BlockedDetail == nil || *third.BlockedDetail != "2 required checks pending" {
		t.Errorf("third segment block = %+v", third)
	}
	if third.Failure != nil {
		t.Errorf("third segment failure = %+v, want nil for non-failed state", third.Failure)
	}

	doc := statusTestDecodeJSON(t, resp)
	if paused, ok := doc["paused"].(bool); !ok || paused {
		t.Errorf("paused JSON = %#v, want false", doc["paused"])
	}
	if broken, ok := doc["broken"]; !ok || broken != nil {
		t.Errorf("broken JSON = %#v, want null", doc["broken"])
	}
	if got := doc["observed_at"]; got != observed.Format(time.RFC3339) {
		t.Errorf("observed_at JSON = %#v, want %s", got, observed.Format(time.RFC3339))
	}
	if _, ok := doc["cursor"]; ok {
		t.Errorf("cursor JSON = %#v, want absent", doc["cursor"])
	}
	segmentsJSON, ok := doc["segments"].([]any)
	if !ok || len(segmentsJSON) != 3 {
		t.Fatalf("segments JSON = %#v, want three entries", doc["segments"])
	}
	firstJSON, ok := segmentsJSON[0].(map[string]any)
	if !ok {
		t.Fatalf("first segment JSON = %#v", segmentsJSON[0])
	}
	for _, key := range []string{"segment_id", "kind", "branch", "base", "head", "state", "check_pr", "tag", "requested_by", "accepted_at", "blocked_by", "blocked_detail", "failure"} {
		if _, ok := firstJSON[key]; !ok {
			t.Errorf("first segment JSON missing %q: %#v", key, firstJSON)
		}
	}
	if firstJSON["check_pr"] != float64(101) || firstJSON["blocked_detail"] != nil || firstJSON["failure"] != nil {
		t.Errorf("first segment JSON fields = %#v", firstJSON)
	}
	secondJSON := segmentsJSON[1].(map[string]any)
	if _, ok := secondJSON["failure"].(map[string]any); !ok {
		t.Errorf("second segment JSON failure = %#v, want object", secondJSON["failure"])
	}
}

// TestStatusSubmitWindow checks the submit_window snapshot: null without open
// windows, the held holder and claim-ordered waiters, and exclusion of ended rows.
func TestStatusSubmitWindow(t *testing.T) {
	t.Run("no open window is null", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, nil)
		statusTestSeedSubmitWindow(t, env, func(row *submitWindowRow) {
			row.SessionID = 20
			row.Tag = "issue-ended"
			row.RequestedBy = "engineer/session-ended"
			row.State = string(submitWindowEnded)
			row.EndReason = statusTestStringPtr(string(submitWindowEndReasonReleased))
			row.EndedAt = statusTestTimePtr(env.now.Add(-time.Minute))
		})
		resp, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("status: %v", err)
		}
		if value := statusTestSubmitWindowJSON(t, resp); value != nil {
			t.Errorf("submit_window = %#v, want null", value)
		}
	})

	t.Run("held holder and waiting order", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, nil)
		zone := time.FixedZone("CST", 8*3600)
		claimed := time.Date(2026, 12, 14, 9, 39, 0, 0, zone)
		granted := time.Date(2026, 12, 14, 9, 40, 0, 0, zone)
		expires := time.Date(2026, 12, 14, 9, 45, 0, 0, zone)
		statusTestSeedSubmitWindow(t, env, func(row *submitWindowRow) {
			row.SessionID = 10
			row.Tag = "issue-70"
			row.RequestedBy = "engineer/session-c"
			row.Segments = 3
			row.Submitted = 1
			row.State = string(submitWindowHeld)
			row.ClaimedAt = claimed
			row.GrantedAt = statusTestTimePtr(granted)
			row.ExpiresAt = statusTestTimePtr(expires)
			row.SegmentID = statusTestInt64Ptr(42)
		})
		// Insert the later claim first so insertion order differs from claim order.
		statusTestSeedSubmitWindow(t, env, func(row *submitWindowRow) {
			row.SessionID = 11
			row.Tag = "issue-71"
			row.RequestedBy = "engineer/session-d"
			row.State = string(submitWindowWaiting)
			row.ClaimedAt = claimed.Add(2 * time.Minute)
		})
		statusTestSeedSubmitWindow(t, env, func(row *submitWindowRow) {
			row.SessionID = 12
			row.Tag = "issue-72"
			row.RequestedBy = "engineer/session-e"
			row.State = string(submitWindowWaiting)
			row.ClaimedAt = claimed.Add(time.Minute)
		})
		statusTestSeedSubmitWindow(t, env, func(row *submitWindowRow) {
			row.SessionID = 13
			row.Tag = "issue-73"
			row.RequestedBy = "engineer/session-f"
			row.State = string(submitWindowEnded)
			row.EndReason = statusTestStringPtr(string(submitWindowEndReasonReleased))
			row.ClaimedAt = claimed.Add(-time.Minute)
			row.EndedAt = statusTestTimePtr(env.now.Add(-time.Minute))
		})

		resp, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("status: %v", err)
		}
		want := map[string]any{
			"holder": map[string]any{
				"tag":          "issue-70",
				"requested_by": "engineer/session-c",
				"segments":     float64(3),
				"submitted":    float64(1),
				"granted_at":   "2026-12-14T01:40:00Z",
				"expires_at":   "2026-12-14T01:45:00Z",
			},
			"waiting": []any{
				map[string]any{
					"tag":          "issue-72",
					"requested_by": "engineer/session-e",
					"claimed_at":   "2026-12-14T01:40:00Z",
				},
				map[string]any{
					"tag":          "issue-71",
					"requested_by": "engineer/session-d",
					"claimed_at":   "2026-12-14T01:41:00Z",
				},
			},
		}
		if got := statusTestSubmitWindowJSON(t, resp); !reflect.DeepEqual(got, want) {
			t.Errorf("submit_window = %#v, want %#v", got, want)
		}
	})

	t.Run("held without waiters has empty waiting array", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, nil)
		statusTestSeedSubmitWindow(t, env, func(row *submitWindowRow) {
			row.SessionID = 30
			row.Tag = "issue-80"
			row.RequestedBy = "engineer/session-g"
			row.Segments = 2
			row.State = string(submitWindowHeld)
			row.GrantedAt = statusTestTimePtr(env.now)
			row.ExpiresAt = statusTestTimePtr(env.now.Add(5 * time.Minute))
		})
		resp, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("status: %v", err)
		}
		want := map[string]any{
			"holder": map[string]any{
				"tag":          "issue-80",
				"requested_by": "engineer/session-g",
				"segments":     float64(2),
				"submitted":    float64(0),
				"granted_at":   statusTestNow.Format(time.RFC3339),
				"expires_at":   statusTestNow.Add(5 * time.Minute).Format(time.RFC3339),
			},
			"waiting": []any{},
		}
		if got := statusTestSubmitWindowJSON(t, resp); !reflect.DeepEqual(got, want) {
			t.Errorf("submit_window = %#v, want %#v", got, want)
		}
	})

	t.Run("waiting without holder has null holder", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, nil)
		statusTestSeedSubmitWindow(t, env, func(row *submitWindowRow) {
			row.SessionID = 40
			row.Tag = "issue-81"
			row.RequestedBy = "engineer/session-h"
			row.State = string(submitWindowWaiting)
			row.ClaimedAt = statusTestNow.Add(-time.Minute)
		})
		resp, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("status: %v", err)
		}
		want := map[string]any{
			"holder": nil,
			"waiting": []any{
				map[string]any{
					"tag":          "issue-81",
					"requested_by": "engineer/session-h",
					"claimed_at":   statusTestNow.Add(-time.Minute).Format(time.RFC3339),
				},
			},
		}
		if got := statusTestSubmitWindowJSON(t, resp); !reflect.DeepEqual(got, want) {
			t.Errorf("submit_window = %#v, want %#v", got, want)
		}
	})
}

func statusTestSubmitWindowJSON(t *testing.T, resp StatusResponse) any {
	t.Helper()
	doc := statusTestDecodeJSON(t, resp)
	value, ok := doc["submit_window"]
	if !ok {
		t.Fatalf("StatusResponse JSON has no submit_window: %#v", doc)
	}
	return value
}

// TestStatusTargetDefaultExplicitInvalid checks default target selection,
// explicit target registration, ignored Project, and target validation errors.
func TestStatusTargetDefaultExplicitInvalid(t *testing.T) {
	t.Run("empty target uses default target without GitHub", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		observed := env.now.Add(-time.Hour)
		statusTestSeedTarget(t, env, func(row *targetRow) {
			row.TargetHead = "default-head"
			row.NextBase = "default-head"
			row.LastLandedHead = "default-head"
			row.ObservedAt = statusTestTimePtr(observed)
		})
		resp, err := env.svc.Status(context.Background(), StatusRequest{Project: "other/ignored"})
		if err != nil {
			t.Fatalf("Status(empty target): %v", err)
		}
		if resp.Target != "main" || resp.TargetHead != "default-head" || resp.NextBase != "default-head" || !resp.ObservedAt.Equal(observed) {
			t.Errorf("default target snapshot = %+v, want main/default-head at %v", resp, observed)
		}
		if calls := env.gh.totalBranchHeadCalls(); calls != 0 {
			t.Errorf("BranchHead calls for existing default target = %d, want 0", calls)
		}
	})

	t.Run("empty target registers missing default branch", func(t *testing.T) {
		env := newStatusTestEnv(t, func(_ *Config, gh *statusTestGitHub) {
			gh.setBranch("main", "head-main")
		})
		resp, err := env.svc.Status(context.Background(), StatusRequest{})
		if err != nil {
			t.Fatalf("Status(empty target registration): %v", err)
		}
		if resp.Target != "main" || resp.TargetHead != "head-main" || resp.NextBase != "head-main" || !resp.ObservedAt.Equal(env.now) {
			t.Errorf("registered default snapshot = %+v, want main/head-main at %v", resp, env.now)
		}
		if calls := env.gh.branchHeadCalls("main"); calls != 1 {
			t.Errorf("BranchHead(main) calls = %d, want 1", calls)
		}
	})

	t.Run("explicit target registers through GitHub", func(t *testing.T) {
		env := newStatusTestEnv(t, func(_ *Config, gh *statusTestGitHub) {
			gh.setBranch("integ/release-1", "head-rel")
		})
		ctx := context.Background()
		resp, cursor, err := env.svc.StatusWithCursor(ctx, StatusRequest{Target: "integ/release-1", Project: "other/ignored"})
		if err != nil {
			t.Fatalf("registering status: %v", err)
		}
		if resp.Target != "integ/release-1" || resp.TargetHead != "head-rel" || resp.NextBase != "head-rel" {
			t.Errorf("registered snapshot = %+v", resp)
		}
		if !resp.ObservedAt.Equal(env.now) || cursor != 0 {
			t.Errorf("observed_at=%v cursor=%d, want %v/0", resp.ObservedAt, cursor, env.now)
		}
		if resp.Segments == nil || len(resp.Segments) != 0 {
			t.Errorf("segments = %#v, want empty non-nil slice", resp.Segments)
		}
		if resp.Broken != nil || resp.Paused.Paused {
			t.Errorf("broken/paused = %+v/%+v, want nil/false", resp.Broken, resp.Paused)
		}
		if calls := env.gh.branchHeadCalls("integ/release-1"); calls != 1 {
			t.Errorf("BranchHead calls = %d, want 1", calls)
		}
		row, found, err := env.svc.store.targetByKey(env.db, env.repo, "integ/release-1")
		if err != nil || !found {
			t.Fatalf("loading registered target: found=%v err=%v", found, err)
		}
		if row.TargetHead != "head-rel" || row.NextBase != "head-rel" || row.LastLandedHead != "head-rel" {
			t.Errorf("registered row baseline = %+v", row)
		}

		if _, err := env.svc.Status(ctx, StatusRequest{Target: "integ/release-1"}); err != nil {
			t.Fatalf("second status: %v", err)
		}
		if calls := env.gh.branchHeadCalls("integ/release-1"); calls != 1 {
			t.Errorf("BranchHead calls after valid snapshot = %d, want 1", calls)
		}
	})

	t.Run("disallowed target returns invalid-argument", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		_, err := env.svc.Status(context.Background(), StatusRequest{Target: "feature/x"})
		perr := statusTestRequireProblem(t, err, http.StatusBadRequest, apperr.ProblemType(errorCodeInvalidRequest), "Bad Request", "target is not allowed")
		if perr.Extensions["target"] != "feature/x" {
			t.Errorf("target extension = %v, want feature/x", perr.Extensions["target"])
		}
		allowed, ok := perr.Extensions["allowed_targets"].([]string)
		if !ok || !reflect.DeepEqual(allowed, []string{"main", "integ/*"}) {
			t.Errorf("allowed_targets extension = %#v", perr.Extensions["allowed_targets"])
		}
		if calls := env.gh.totalBranchHeadCalls(); calls != 0 {
			t.Errorf("BranchHead calls = %d, want 0", calls)
		}
	})

	t.Run("missing new target returns not-found", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		_, err := env.svc.Status(context.Background(), StatusRequest{Target: "integ/missing"})
		statusTestRequireProblem(t, err, http.StatusNotFound, apperr.ProblemType(errorCodeNotFound), "target not found", "target branch does not exist")
		if calls := env.gh.branchHeadCalls("integ/missing"); calls != 1 {
			t.Errorf("BranchHead calls = %d, want 1", calls)
		}
		if _, found, err := env.svc.store.targetByKey(env.db, env.repo, "integ/missing"); err != nil || found {
			t.Errorf("missing target record exists: found=%v err=%v", found, err)
		}
	})
}

// TestStatusBlockedByAllValuesAndPriority checks each blocked_by value, its
// detail rules, and priority through injected runtime information.
func TestStatusBlockedByAllValuesAndPriority(t *testing.T) {
	t.Run("failure_pending has highest priority", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, func(row *targetRow) {
			row.BrokenAt = statusTestTimePtr(statusTestNow.Add(-time.Hour))
			row.BrokenLastPassed = "good-head"
			row.Paused = true
			row.PausedSince = statusTestTimePtr(statusTestNow.Add(-time.Hour))
			row.PausedReason = "maintenance"
		})
		statusTestSeedSegment(t, env, "train/main/failed", func(row *segmentRow) {
			row.State = "failed"
			row.Kind = "segment"
			row.CheckPR = statusTestIntPtr(102)
		})
		failure := &FailureEvidence{
			Checks:        []FailureCheck{{Check: "unit", Source: "check_run"}},
			DiffFiles:     []string{"internal/cache/eviction.go"},
			DiffFileCount: 1,
			Attempts:      1,
		}
		env.svc.statusSource = &statusTestSource{
			segment: func(segmentRow) (segmentRuntimeInfo, error) {
				return segmentRuntimeInfo{
					Failure:               failure,
					WaitingForCheck:       "1 required check pending",
					ResourceBlocked:       true,
					ResourceBlockedDetail: "pool=hosted demand=1 available=0",
					BranchProtectedDetail: "required status checks",
				}, nil
			},
			target: func(targetRow) (targetRuntimeInfo, error) {
				return targetRuntimeInfo{
					Failing:        []FailureCheck{{Check: "unit", Source: "check_run"}},
					BreakageDetail: "broken detail",
				}, nil
			},
		}
		resp, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("status: %v", err)
		}
		seg := resp.Segments[0]
		if seg.BlockedBy != "failure_pending" || seg.BlockedDetail != nil {
			t.Errorf("block = %s/%v, want failure_pending/null", seg.BlockedBy, seg.BlockedDetail)
		}
		if !reflect.DeepEqual(seg.Failure, failure) {
			t.Errorf("failure = %+v, want %+v", seg.Failure, failure)
		}
	})

	t.Run("branch_protected beats breakage and paused", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, func(row *targetRow) {
			row.BrokenAt = statusTestTimePtr(statusTestNow.Add(-time.Hour))
			row.BrokenLastPassed = "good-head"
			row.Paused = true
			row.PausedSince = statusTestTimePtr(time.Date(2026, 12, 14, 8, 50, 0, 0, time.UTC))
			row.PausedReason = "GitHub incident"
		})
		seg1 := statusTestSeedSegment(t, env, "train/main/seg-1", func(row *segmentRow) {
			row.State = "accepted"
		})
		statusTestSeedSegment(t, env, "train/main/seg-2", func(row *segmentRow) {
			row.State = "passed"
			row.Base = seg1.Head
		})
		env.svc.statusSource = &statusTestSource{
			segment: func(seg segmentRow) (segmentRuntimeInfo, error) {
				if seg.State == "passed" {
					return segmentRuntimeInfo{BranchProtectedDetail: "required status checks must pass"}, nil
				}
				return segmentRuntimeInfo{BranchProtectedDetail: "ignored for accepted"}, nil
			},
			target: func(targetRow) (targetRuntimeInfo, error) {
				return targetRuntimeInfo{BreakageDetail: "broken detail"}, nil
			},
		}
		resp, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("status: %v", err)
		}
		if resp.Segments[0].BlockedBy != "breakage" || resp.Segments[0].BlockedDetail == nil || *resp.Segments[0].BlockedDetail != "broken detail" {
			t.Errorf("accepted segment block = %s/%v, want breakage", resp.Segments[0].BlockedBy, resp.Segments[0].BlockedDetail)
		}
		second := resp.Segments[1]
		if second.BlockedBy != "branch_protected" || second.BlockedDetail == nil || *second.BlockedDetail != "required status checks must pass" {
			t.Errorf("passed segment block = %s/%v, want branch_protected detail", second.BlockedBy, second.BlockedDetail)
		}
	})

	t.Run("breakage skips urgent segments", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, func(row *targetRow) {
			row.BrokenAt = statusTestTimePtr(time.Date(2026, 12, 14, 8, 40, 0, 0, time.UTC))
			row.BrokenLastPassed = "good-head"
		})
		blocked := statusTestSeedSegment(t, env, "train/main/urgent-blocked", func(row *segmentRow) {
			row.Kind = "urgent"
			row.State = "accepted"
		})
		statusTestSeedSegment(t, env, "train/main/urgent-free", func(row *segmentRow) {
			row.Kind = "urgent"
			row.State = "accepted"
		})
		env.svc.statusSource = &statusTestSource{
			segment: func(seg segmentRow) (segmentRuntimeInfo, error) {
				if seg.ID == blocked.ID {
					return segmentRuntimeInfo{ResourceBlocked: true, ResourceBlockedDetail: "pool=self-hosted-linux demand=1 available=0"}, nil
				}
				return segmentRuntimeInfo{}, nil
			},
			target: func(targetRow) (targetRuntimeInfo, error) {
				return targetRuntimeInfo{BreakageDetail: "must not apply to urgent"}, nil
			},
		}
		resp, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("status: %v", err)
		}
		if resp.Segments[0].BlockedBy != "resources" || resp.Segments[0].BlockedDetail == nil || *resp.Segments[0].BlockedDetail != "pool=self-hosted-linux demand=1 available=0" {
			t.Errorf("blocked urgent segment block = %s/%v, want resources", resp.Segments[0].BlockedBy, resp.Segments[0].BlockedDetail)
		}
		if resp.Segments[1].BlockedBy != "none" || resp.Segments[1].BlockedDetail != nil {
			t.Errorf("free urgent segment block = %s/%v, want none/null", resp.Segments[1].BlockedBy, resp.Segments[1].BlockedDetail)
		}
	})

	t.Run("paused beats resources predecessor waiting but not failed", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, func(row *targetRow) {
			row.Paused = true
			row.PausedSince = statusTestTimePtr(time.Date(2026, 12, 14, 8, 55, 0, 0, time.UTC))
			row.PausedReason = "GitHub incident"
		})
		statusTestSeedSegment(t, env, "train/main/accepted", func(row *segmentRow) {
			row.State = "accepted"
		})
		statusTestSeedSegment(t, env, "train/main/checking", func(row *segmentRow) {
			row.State = "checking"
		})
		statusTestSeedSegment(t, env, "train/main/passed", func(row *segmentRow) {
			row.State = "passed"
		})
		statusTestSeedSegment(t, env, "train/main/failed", func(row *segmentRow) {
			row.State = "failed"
		})
		env.svc.statusSource = &statusTestSource{
			segment: func(segmentRow) (segmentRuntimeInfo, error) {
				return segmentRuntimeInfo{
					WaitingForCheck:       "1 required check pending",
					ResourceBlocked:       true,
					ResourceBlockedDetail: "pool=hosted demand=1 available=0",
				}, nil
			},
		}
		resp, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("status: %v", err)
		}
		const wantPaused = "paused since 2026-12-14T08:55:00Z: GitHub incident"
		for i := 0; i < 3; i++ {
			seg := resp.Segments[i]
			if seg.BlockedBy != "paused" || seg.BlockedDetail == nil || *seg.BlockedDetail != wantPaused {
				t.Errorf("segment %d block = %s/%v, want paused/%s", i, seg.BlockedBy, seg.BlockedDetail, wantPaused)
			}
		}
		failed := resp.Segments[3]
		if failed.BlockedBy != "failure_pending" || failed.BlockedDetail != nil {
			t.Errorf("failed segment block = %s/%v, want failure_pending/null", failed.BlockedBy, failed.BlockedDetail)
		}
	})

	t.Run("resources waiting predecessor and none priority", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, nil)
		statusTestSeedSegment(t, env, "train/main/first-passed", func(row *segmentRow) {
			row.State = "passed"
		})
		blocked := statusTestSeedSegment(t, env, "train/main/blocked", func(row *segmentRow) {
			row.State = "accepted"
		})
		statusTestSeedSegment(t, env, "train/main/free", func(row *segmentRow) {
			row.State = "accepted"
		})
		waiting := statusTestSeedSegment(t, env, "train/main/waiting", func(row *segmentRow) {
			row.State = "checking"
		})
		statusTestSeedSegment(t, env, "train/main/waiting-fallback", func(row *segmentRow) {
			row.State = "checking"
		})
		fallback := statusTestSeedSegment(t, env, "train/main/resource-fallback", func(row *segmentRow) {
			row.State = "accepted"
		})
		statusTestSeedSegment(t, env, "train/main/second-passed", func(row *segmentRow) {
			row.State = "passed"
		})
		env.svc.statusSource = &statusTestSource{
			segment: func(seg segmentRow) (segmentRuntimeInfo, error) {
				switch seg.ID {
				case blocked.ID:
					return segmentRuntimeInfo{ResourceBlocked: true, ResourceBlockedDetail: "pool=hosted demand=2 available=1"}, nil
				case fallback.ID:
					return segmentRuntimeInfo{ResourceBlocked: true}, nil
				case waiting.ID:
					return segmentRuntimeInfo{ResourceBlocked: true, ResourceBlockedDetail: "ignored", WaitingForCheck: "unit pending"}, nil
				default:
					return segmentRuntimeInfo{}, nil
				}
			},
		}
		resp, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("status: %v", err)
		}
		if resp.Segments[0].BlockedBy != "none" || resp.Segments[0].BlockedDetail != nil {
			t.Errorf("first passed segment block = %s/%v, want none/null", resp.Segments[0].BlockedBy, resp.Segments[0].BlockedDetail)
		}
		if resp.Segments[1].BlockedBy != "resources" || resp.Segments[1].BlockedDetail == nil || *resp.Segments[1].BlockedDetail != "pool=hosted demand=2 available=1" {
			t.Errorf("blocked segment block = %s/%v, want resources detail", resp.Segments[1].BlockedBy, resp.Segments[1].BlockedDetail)
		}
		if resp.Segments[2].BlockedBy != "none" || resp.Segments[2].BlockedDetail != nil {
			t.Errorf("free accepted segment block = %s/%v, want none/null", resp.Segments[2].BlockedBy, resp.Segments[2].BlockedDetail)
		}
		if resp.Segments[3].BlockedBy != "waiting_for_check" || resp.Segments[3].BlockedDetail == nil || *resp.Segments[3].BlockedDetail != "unit pending" {
			t.Errorf("checking segment block = %s/%v, want waiting_for_check detail", resp.Segments[3].BlockedBy, resp.Segments[3].BlockedDetail)
		}
		if resp.Segments[4].BlockedBy != "waiting_for_check" || resp.Segments[4].BlockedDetail == nil || *resp.Segments[4].BlockedDetail != "required checks pending" {
			t.Errorf("fallback checking segment block = %s/%v, want fallback detail", resp.Segments[4].BlockedBy, resp.Segments[4].BlockedDetail)
		}
		if resp.Segments[5].BlockedBy != "resources" || resp.Segments[5].BlockedDetail == nil || *resp.Segments[5].BlockedDetail != "resources unavailable" {
			t.Errorf("fallback resource segment block = %s/%v, want resources fallback", resp.Segments[5].BlockedBy, resp.Segments[5].BlockedDetail)
		}
		if resp.Segments[6].BlockedBy != "predecessor_not_landed" || resp.Segments[6].BlockedDetail == nil || *resp.Segments[6].BlockedDetail != fmt.Sprintf("%d", fallback.ID) {
			t.Errorf("second passed segment block = %s/%v, want predecessor %d", resp.Segments[6].BlockedBy, resp.Segments[6].BlockedDetail, fallback.ID)
		}
	})
}

// TestStatusPausedBrokenShapes checks the paused and broken JSON shapes and
// the generated block details for paused and broken targets.
func TestStatusPausedBrokenShapes(t *testing.T) {
	t.Run("paused object and false shape", func(t *testing.T) {
		pausedAt := time.Date(2026, 12, 14, 8, 50, 0, 0, time.UTC)
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, func(row *targetRow) {
			row.Paused = true
			row.PausedSince = statusTestTimePtr(pausedAt)
			row.PausedReason = "GitHub incident"
			row.ObservedAt = statusTestTimePtr(time.Date(2026, 12, 14, 8, 55, 0, 0, time.UTC))
		})
		statusTestSeedSegment(t, env, "train/main/seg-paused", nil)

		resp, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("status: %v", err)
		}
		if !resp.Paused.Paused || !resp.Paused.Since.Equal(pausedAt) || resp.Paused.Reason != "GitHub incident" {
			t.Errorf("paused = %+v, want since %v reason GitHub incident", resp.Paused, pausedAt)
		}
		if resp.Broken != nil {
			t.Errorf("broken = %+v, want nil", resp.Broken)
		}
		if len(resp.Segments) != 1 {
			t.Fatalf("segments = %+v, want one", resp.Segments)
		}
		seg := resp.Segments[0]
		if seg.BlockedBy != "paused" || seg.BlockedDetail == nil || *seg.BlockedDetail != "paused since 2026-12-14T08:50:00Z: GitHub incident" {
			t.Errorf("paused segment block = %s/%v", seg.BlockedBy, seg.BlockedDetail)
		}
		doc := statusTestDecodeJSON(t, resp)
		paused, ok := doc["paused"].(map[string]any)
		if !ok {
			t.Fatalf("paused JSON = %#v, want object", doc["paused"])
		}
		if paused["since"] != "2026-12-14T08:50:00Z" || paused["reason"] != "GitHub incident" {
			t.Errorf("paused JSON fields = %#v", paused)
		}
		if broken, ok := doc["broken"]; !ok || broken != nil {
			t.Errorf("broken JSON = %#v, want null", doc["broken"])
		}
	})

	t.Run("paused detail variants", func(t *testing.T) {
		cases := []struct {
			name   string
			mutate func(*targetRow)
			want   string
		}{
			{name: "without since", mutate: func(row *targetRow) { row.Paused = true; row.PausedReason = "maintenance" }, want: "paused: maintenance"},
			{name: "without reason", mutate: func(row *targetRow) {
				row.Paused = true
				row.PausedSince = statusTestTimePtr(time.Date(2026, 12, 14, 8, 50, 0, 0, time.UTC))
			}, want: "paused since 2026-12-14T08:50:00Z"},
			{name: "neither", mutate: func(row *targetRow) { row.Paused = true }, want: "paused"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				env := newStatusTestEnv(t, nil)
				statusTestSeedTarget(t, env, tc.mutate)
				statusTestSeedSegment(t, env, "train/main/seg-paused", nil)
				resp, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
				if err != nil {
					t.Fatalf("status: %v", err)
				}
				seg := resp.Segments[0]
				if seg.BlockedBy != "paused" || seg.BlockedDetail == nil || *seg.BlockedDetail != tc.want {
					t.Errorf("paused block = %s/%v, want %s", seg.BlockedBy, seg.BlockedDetail, tc.want)
				}
			})
		}
	})

	t.Run("healthy target marshals paused false and broken null", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, nil)
		resp, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("status: %v", err)
		}
		if resp.Paused.Paused || resp.Broken != nil {
			t.Errorf("paused/broken = %+v/%+v, want false/nil", resp.Paused, resp.Broken)
		}
		if resp.Segments == nil || len(resp.Segments) != 0 {
			t.Errorf("segments = %#v, want empty non-nil slice", resp.Segments)
		}
		doc := statusTestDecodeJSON(t, resp)
		if paused, ok := doc["paused"].(bool); !ok || paused {
			t.Errorf("paused JSON = %#v, want false", doc["paused"])
		}
		if broken, ok := doc["broken"]; !ok || broken != nil {
			t.Errorf("broken JSON = %#v, want null", doc["broken"])
		}
	})

	t.Run("broken object with generated detail", func(t *testing.T) {
		brokenAt := time.Date(2026, 12, 14, 8, 40, 0, 0, time.UTC)
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, func(row *targetRow) {
			row.BrokenAt = statusTestTimePtr(brokenAt)
			row.BrokenHead = "bad-head"
			row.BrokenDetail = "unit failed"
			row.BrokenLastPassed = "good-head"
			row.ObservedAt = statusTestTimePtr(time.Date(2026, 12, 14, 8, 45, 0, 0, time.UTC))
		})
		statusTestSeedSegment(t, env, "train/main/seg-normal", func(row *segmentRow) {
			row.Kind = "segment"
			row.State = "accepted"
		})
		statusTestSeedSegment(t, env, "train/main/urgent-fix", func(row *segmentRow) {
			row.Kind = "urgent"
			row.State = "accepted"
		})
		failing := []FailureCheck{
			{Check: "unit", AppID: 15368, Source: "check_run"},
			{Check: "lint", Source: "check_run"},
		}
		env.svc.statusSource = &statusTestSource{
			target: func(targetRow) (targetRuntimeInfo, error) {
				return targetRuntimeInfo{Failing: failing}, nil
			},
		}

		resp, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("status: %v", err)
		}
		if resp.Broken == nil {
			t.Fatal("broken = nil, want breakage object")
		}
		if !resp.Broken.Since.Equal(brokenAt) || resp.Broken.LastPassed != "good-head" {
			t.Errorf("broken fields = %+v", resp.Broken)
		}
		if !reflect.DeepEqual(resp.Broken.Failing, failing) {
			t.Errorf("broken failing = %+v, want %+v", resp.Broken.Failing, failing)
		}
		normal := resp.Segments[0]
		if normal.BlockedBy != "breakage" || normal.BlockedDetail == nil || *normal.BlockedDetail != "broken since 2026-12-14T08:40:00Z: failing unit, lint" {
			t.Errorf("normal segment block = %s/%v", normal.BlockedBy, normal.BlockedDetail)
		}
		urgent := resp.Segments[1]
		if urgent.BlockedBy != "none" || urgent.BlockedDetail != nil {
			t.Errorf("urgent segment block = %s/%v, want none/null", urgent.BlockedBy, urgent.BlockedDetail)
		}
		doc := statusTestDecodeJSON(t, resp)
		broken, ok := doc["broken"].(map[string]any)
		if !ok {
			t.Fatalf("broken JSON = %#v, want object", doc["broken"])
		}
		if broken["since"] != "2026-12-14T08:40:00Z" || broken["last_passed"] != "good-head" {
			t.Errorf("broken JSON fields = %#v", broken)
		}
		if failingJSON, ok := broken["failing"].([]any); !ok || len(failingJSON) != 2 {
			t.Errorf("broken JSON failing = %#v, want two entries", broken["failing"])
		}
	})

	t.Run("breakage detail from status source", func(t *testing.T) {
		brokenAt := time.Date(2026, 12, 14, 8, 40, 0, 0, time.UTC)
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, func(row *targetRow) {
			row.BrokenAt = statusTestTimePtr(brokenAt)
			row.BrokenLastPassed = "good-head"
		})
		statusTestSeedSegment(t, env, "train/main/seg-normal", func(row *segmentRow) {
			row.State = "accepted"
		})
		env.svc.statusSource = &statusTestSource{
			target: func(targetRow) (targetRuntimeInfo, error) {
				return targetRuntimeInfo{BreakageDetail: "protected branch rule main rejected the update"}, nil
			},
		}
		resp, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("status: %v", err)
		}
		if resp.Broken == nil || resp.Broken.Failing == nil || len(resp.Broken.Failing) != 0 {
			t.Errorf("broken = %+v, want empty non-nil failing list", resp.Broken)
		}
		seg := resp.Segments[0]
		if seg.BlockedBy != "breakage" || seg.BlockedDetail == nil || *seg.BlockedDetail != "protected branch rule main rejected the update" {
			t.Errorf("breakage block = %s/%v", seg.BlockedBy, seg.BlockedDetail)
		}
	})

	t.Run("healthy target ignores runtime failing checks", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, nil)
		statusTestSeedSegment(t, env, "train/main/seg-normal", nil)
		env.svc.statusSource = &statusTestSource{
			target: func(targetRow) (targetRuntimeInfo, error) {
				return targetRuntimeInfo{Failing: []FailureCheck{{Check: "unit"}}, BreakageDetail: "should not appear"}, nil
			},
		}
		resp, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("status: %v", err)
		}
		if resp.Broken != nil {
			t.Errorf("broken = %+v, want nil", resp.Broken)
		}
		if resp.Segments[0].BlockedBy != "none" || resp.Segments[0].BlockedDetail != nil {
			t.Errorf("segment block = %s/%v, want none/null", resp.Segments[0].BlockedBy, resp.Segments[0].BlockedDetail)
		}
	})
}

// TestStatusErrors checks validation, conflict and GitHub/internal error mapping.
func TestStatusErrors(t *testing.T) {
	t.Run("max targets returns conflict", func(t *testing.T) {
		env := newStatusTestEnv(t, func(cfg *Config, gh *statusTestGitHub) {
			cfg.MaxTargets = 1
			gh.setBranch("main", "head-main")
			gh.setBranch("integ/x", "head-x")
		})
		statusTestSeedTarget(t, env, nil)
		_, err := env.svc.Status(context.Background(), StatusRequest{Target: "integ/x"})
		perr := statusTestRequireProblem(t, err, http.StatusConflict, apperr.ProblemType(errorCodeConflict), "max targets reached", "registered targets have reached max_targets")
		if perr.Extensions["max_targets"] != 1 {
			t.Errorf("max_targets extension = %v, want 1", perr.Extensions["max_targets"])
		}
		if calls := env.gh.branchHeadCalls("integ/x"); calls != 0 {
			t.Errorf("BranchHead calls for rejected new target = %d, want 0", calls)
		}
	})

	t.Run("github context deadline maps to github-error", func(t *testing.T) {
		env := newStatusTestEnv(t, func(_ *Config, gh *statusTestGitHub) {
			gh.setBranchError("integ/slow", context.DeadlineExceeded)
		})
		_, err := env.svc.Status(context.Background(), StatusRequest{Target: "integ/slow"})
		perr := statusTestRequireProblem(t, err, http.StatusBadGateway, apperr.ProblemType(errorCodeGitHubError), "GitHub request failed", "GitHub request timed out")
		if strings.Contains(perr.Detail, "deadline") {
			t.Errorf("problem detail leaks the context error: %q", perr.Detail)
		}
	})

	t.Run("nil service returns internal problem", func(t *testing.T) {
		var svc *Service
		_, err := svc.Status(context.Background(), StatusRequest{Target: "main"})
		statusTestRequireBaseProblem(t, err)
	})

	t.Run("storage error logs and returns base problem", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, nil)
		capture := &statusTestLogHandler{}
		env.svc.logger = slog.New(capture)
		env.svc.statusSource = &statusTestSource{
			target: func(targetRow) (targetRuntimeInfo, error) {
				return targetRuntimeInfo{}, errors.New("snapshot broke")
			},
		}
		_, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		statusTestRequireBaseProblem(t, err)
		records := capture.snapshot()
		if len(records) != 1 {
			t.Fatalf("storage error logged %d records, want 1: %+v", len(records), records)
		}
		record := records[0]
		if record.level != slog.LevelError || record.msg != "train storage error" {
			t.Errorf("storage error log = %+v", record)
		}
		if record.attrs["action"] != "reading status snapshot" {
			t.Errorf("storage error action = %v, want reading status snapshot", record.attrs["action"])
		}
		if !statusTestErrorAttr(record.attrs, "snapshot broke") {
			t.Errorf("storage error attr = %v", record.attrs["error"])
		}
	})
}

func statusTestErrorAttr(attrs map[string]any, want string) bool {
	err, ok := attrs["error"].(error)
	return ok && strings.Contains(err.Error(), want)
}

// TestStatusContextCancelAndError checks cancellation and context errors map to
// base problems and log the reference messages.
func TestStatusContextCancelAndError(t *testing.T) {
	t.Run("canceled request logs info", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, nil)
		statusTestSeedSegment(t, env, "train/main/cancel", nil)
		capture := &statusTestLogHandler{}
		env.svc.logger = slog.New(capture)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		env.svc.statusSource = &statusTestSource{
			segment: func(segmentRow) (segmentRuntimeInfo, error) {
				cancel()
				return segmentRuntimeInfo{}, nil
			},
		}
		_, err := env.svc.Status(ctx, StatusRequest{Target: "main"})
		statusTestRequireBaseProblem(t, err)
		records := capture.snapshot()
		if len(records) != 1 {
			t.Fatalf("canceled status logged %d records, want 1: %+v", len(records), records)
		}
		record := records[0]
		if record.level != slog.LevelInfo || record.msg != "train request canceled by caller" {
			t.Errorf("canceled log = %+v", record)
		}
		if !statusTestErrorAttr(record.attrs, "context canceled") {
			t.Errorf("canceled error attr = %v, want context canceled", record.attrs["error"])
		}
	})

	t.Run("context error from source logs context ended", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, nil)
		statusTestSeedSegment(t, env, "train/main/timeout", nil)
		capture := &statusTestLogHandler{}
		env.svc.logger = slog.New(capture)
		env.svc.statusSource = &statusTestSource{
			segment: func(segmentRow) (segmentRuntimeInfo, error) {
				return segmentRuntimeInfo{}, fmt.Errorf("interrupted: %w", context.DeadlineExceeded)
			},
		}
		_, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		statusTestRequireBaseProblem(t, err)
		records := capture.snapshot()
		if len(records) != 1 {
			t.Fatalf("context error logged %d records, want 1: %+v", len(records), records)
		}
		record := records[0]
		if record.level != slog.LevelError || record.msg != "train request context ended" {
			t.Errorf("context error log = %+v", record)
		}
		if !statusTestErrorAttr(record.attrs, "deadline exceeded") {
			t.Errorf("context error attr = %v, want deadline exceeded", record.attrs["error"])
		}
	})

	t.Run("expired deadline maps to base problem", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, nil)
		ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		defer cancel()
		_, err := env.svc.Status(ctx, StatusRequest{Target: "main"})
		statusTestRequireBaseProblem(t, err)
	})
}

// TestStatusReadOnlySnapshot checks the snapshot runs in a read-only
// transaction: reads succeed and writes are rejected and rolled back.
func TestStatusReadOnlySnapshot(t *testing.T) {
	t.Run("reads inside snapshot", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, nil)
		statusTestSeedSegment(t, env, "train/main/read", nil)
		env.svc.statusSource = &statusTestSource{
			targetTx: func(tx *gorm.DB, row targetRow) (targetRuntimeInfo, error) {
				if tx == nil {
					t.Error("TargetRuntime received nil tx")
				}
				var count int64
				if err := tx.Table("train_segments").Where("repo = ? AND target = ?", env.repo, row.Target).Count(&count).Error; err != nil {
					return targetRuntimeInfo{}, err
				}
				if count != 1 {
					return targetRuntimeInfo{}, fmt.Errorf("segment count inside snapshot = %d, want 1", count)
				}
				return targetRuntimeInfo{}, nil
			},
		}
		resp, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("Status with read query inside snapshot: %v", err)
		}
		if len(resp.Segments) != 1 {
			t.Errorf("segments = %+v, want one", resp.Segments)
		}
	})

	t.Run("write attempt is rejected and rolled back", func(t *testing.T) {
		env := newStatusTestEnv(t, nil)
		statusTestSeedTarget(t, env, func(row *targetRow) {
			row.TargetHead = "original-head"
		})
		statusTestSeedSegment(t, env, "train/main/readonly", nil)
		env.svc.statusSource = &statusTestSource{
			segmentTx: func(tx *gorm.DB, seg segmentRow) (segmentRuntimeInfo, error) {
				if err := tx.Table("train_targets").
					Where("repo = ? AND target = ?", env.repo, "main").
					UpdateColumn("target_head", "mutated-head").Error; err != nil {
					return segmentRuntimeInfo{}, err
				}
				return segmentRuntimeInfo{}, nil
			},
		}
		_, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
		statusTestRequireBaseProblem(t, err)
		row, found, err := env.svc.store.targetByKey(env.db, env.repo, "main")
		if err != nil || !found {
			t.Fatalf("loading target after rejected write: found=%v err=%v", found, err)
		}
		if row.TargetHead != "original-head" {
			t.Errorf("target_head = %q, want original-head (write must roll back)", row.TargetHead)
		}
	})
}

// TestStatusProjectIsolation checks two Services for different projects with
// the same target name never mix target, segment, action or resource state.
func TestStatusProjectIsolation(t *testing.T) {
	db := newStoreTestDB(t)
	gh := newStatusTestGitHub()
	clk := &statusTestClock{now: statusTestNow}
	cfgA := statusTestConfig()
	cfgA.SelfHostedLabels = []string{"linux-a"}
	cfgB := statusTestConfig()
	cfgB.SelfHostedLabels = []string{"linux-b"}
	envA := newStatusTestEnvOn(t, db, external.Project{ID: 101, Name: "acme/one", Target: "main"}, cfgA, gh, clk)
	envB := newStatusTestEnvOn(t, db, external.Project{ID: 102, Name: "acme/two", Target: "main"}, cfgB, gh, clk)
	envA.svc.statusSource = &serviceStatusSource{svc: envA.svc}
	envB.svc.statusSource = &serviceStatusSource{svc: envB.svc}

	statusTestSeedTarget(t, envA, func(row *targetRow) {
		row.TargetHead = "head-a"
		row.NextBase = "head-a"
		row.LastLandedHead = "head-a"
	})
	statusTestSeedTarget(t, envB, func(row *targetRow) {
		row.TargetHead = "head-b"
		row.NextBase = "head-b"
		row.LastLandedHead = "head-b"
	})
	segA := statusTestSeedSegment(t, envA, "train/main/shared", func(row *segmentRow) {
		row.Head = "seg-a-head"
		row.State = "passed"
	})
	statusTestSeedSegment(t, envB, "train/main/shared", func(row *segmentRow) {
		row.Head = "seg-b-head"
		row.State = "passed"
	})
	statusTestSeedLandAction(t, envA, "main", actionIntent{
		Target:    "main",
		SegmentID: segA.ID,
		Head:      segA.Head,
	}, actionFailed, actionResult{Error: "protected rule for A", ErrorKind: "branch-protected"})

	respA, err := envA.svc.Status(context.Background(), StatusRequest{Target: "main", Project: "acme/two"})
	if err != nil {
		t.Fatalf("Status project A: %v", err)
	}
	if respA.TargetHead != "head-a" || len(respA.Segments) != 1 || respA.Segments[0].Head != "seg-a-head" {
		t.Errorf("project A snapshot = %+v, want head-a and seg-a-head", respA)
	}
	if got := respA.Segments[0]; got.BlockedBy != "branch_protected" || got.BlockedDetail == nil || *got.BlockedDetail != "protected rule for A" {
		t.Errorf("project A passed segment block = %s/%v, want branch_protected", got.BlockedBy, got.BlockedDetail)
	}
	if _, ok := respA.Resources["linux-a"]; !ok {
		t.Errorf("project A resources = %+v, want linux-a", respA.Resources)
	}
	if _, ok := respA.Resources["linux-b"]; ok {
		t.Errorf("project A resources leaked project B pool: %+v", respA.Resources)
	}

	respB, err := envB.svc.Status(context.Background(), StatusRequest{Target: "main", Project: "acme/one"})
	if err != nil {
		t.Fatalf("Status project B: %v", err)
	}
	if respB.TargetHead != "head-b" || len(respB.Segments) != 1 || respB.Segments[0].Head != "seg-b-head" {
		t.Errorf("project B snapshot = %+v, want head-b and seg-b-head", respB)
	}
	if got := respB.Segments[0]; got.BlockedBy != "none" || got.BlockedDetail != nil {
		t.Errorf("project B passed segment block = %s/%v, want none", got.BlockedBy, got.BlockedDetail)
	}
	if _, ok := respB.Resources["linux-b"]; !ok {
		t.Errorf("project B resources = %+v, want linux-b", respB.Resources)
	}
	if _, ok := respB.Resources["linux-a"]; ok {
		t.Errorf("project B resources leaked project A pool: %+v", respB.Resources)
	}
	if calls := gh.totalBranchHeadCalls(); calls != 0 {
		t.Errorf("BranchHead calls for existing isolated targets = %d, want 0", calls)
	}
}

// TestStatusSourceHookInjection checks Service construction wires the status
// source hook and Status consumes it, restoring runtimeSeams afterwards.
func TestStatusSourceHookInjection(t *testing.T) {
	saved := runtimeSeams
	t.Cleanup(func() { runtimeSeams = saved })
	seams := runtimeTestSkeletonSeams()
	var hooked *Service
	fake := &statusTestSource{
		resources: map[string]ResourceStatus{"custom": {Pending: 2, Available: statusTestIntPtr(1)}},
		segment: func(segmentRow) (segmentRuntimeInfo, error) {
			return segmentRuntimeInfo{WaitingForCheck: "hook pending"}, nil
		},
		target: func(targetRow) (targetRuntimeInfo, error) {
			return targetRuntimeInfo{BreakageDetail: "hook broken"}, nil
		},
	}
	seams.newStatusSource = func(s *Service) statusSource {
		hooked = s
		return fake
	}
	runtimeSeams = seams

	db := newStoreTestDB(t)
	gh := newStatusTestGitHub()
	clk := &statusTestClock{now: statusTestNow}
	svc, err := New(Options{
		Project:  statusTestProject(),
		Config:   statusTestConfig(),
		DB:       db,
		External: &statusTestExternal{},
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		Clock:    clk,
		GitHub:   gh,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), statusTestHang)
		defer cancel()
		_ = svc.Stop(ctx)
	})
	if hooked != svc {
		t.Errorf("newStatusSource service = %v, want %v", hooked, svc)
	}
	if svc.statusSource != statusSource(fake) {
		t.Fatalf("statusSource = %v, want injected fake", svc.statusSource)
	}
	env := &statusTestEnv{
		svc: svc, db: db, gh: gh, clk: clk,
		cfg: statusTestConfig(), project: statusTestProject(), repo: svc.repoKey(), now: statusTestNow,
	}
	statusTestSeedTarget(t, env, func(row *targetRow) {
		row.BrokenAt = statusTestTimePtr(statusTestNow)
		row.BrokenLastPassed = "good-head"
	})
	statusTestSeedSegment(t, env, "train/main/checking", func(row *segmentRow) {
		row.State = "checking"
	})
	resp, err := svc.Status(context.Background(), StatusRequest{Target: "main"})
	if err != nil {
		t.Fatalf("Status with injected hook source: %v", err)
	}
	if _, ok := resp.Resources["custom"]; !ok {
		t.Errorf("resources = %+v, want custom from hook source", resp.Resources)
	}
	if resp.Segments[0].BlockedBy != "waiting_for_check" || resp.Segments[0].BlockedDetail == nil || *resp.Segments[0].BlockedDetail != "hook pending" {
		t.Errorf("segment block = %s/%v, want hook waiting detail", resp.Segments[0].BlockedBy, resp.Segments[0].BlockedDetail)
	}
	if resp.Segments[0].BlockedBy != "waiting_for_check" || resp.Broken == nil {
		t.Errorf("broken/segment = %+v/%+v", resp.Broken, resp.Segments[0])
	}
}

// TestStatusConcurrentReads checks concurrent snapshot reads remain race-free.
func TestStatusConcurrentReads(t *testing.T) {
	env := newStatusTestEnv(t, nil)
	statusTestSeedTarget(t, env, func(row *targetRow) {
		row.TargetHead = "head-main"
		row.NextBase = "head-main"
		row.LastLandedHead = "head-main"
	})
	statusTestSeedSegment(t, env, "train/main/one", func(row *segmentRow) {
		row.State = "passed"
	})
	env.svc.statusSource = &serviceStatusSource{svc: env.svc}

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				resp, err := env.svc.Status(context.Background(), StatusRequest{Target: "main"})
				if err != nil {
					errs <- err
					return
				}
				if resp.TargetHead != "head-main" || len(resp.Segments) != 1 {
					errs <- fmt.Errorf("unexpected snapshot %+v", resp)
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent Status: %v", err)
	}
}
