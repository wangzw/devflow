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
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
)

const wi1TestHang = 5 * time.Second

var wi1TestBaseTime = time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)

type wi1TestClock struct {
	mu  sync.Mutex
	now time.Time
}

func newWI1TestClock() *wi1TestClock {
	return &wi1TestClock{now: wi1TestBaseTime}
}

func (c *wi1TestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (*wi1TestClock) After(time.Duration) <-chan time.Time {
	return nil
}

func (c *wi1TestClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

type wi1TestEnv struct {
	t    *testing.T
	db   *gorm.DB
	svc  *Service
	gh   *engineTestGitHub
	clk  *wi1TestClock
	repo string
	cfg  Config
}

func wi1TestConfig() Config {
	cfg := DefaultConfig()
	cfg.DefaultTarget = "main"
	cfg.AllowedTargets = []string{"main", "integ/*"}
	return cfg
}

func wi1TestProject() external.Project {
	return external.Project{ID: 7, Name: "acme/app", Target: "main"}
}

func wi1TestNewService(t *testing.T, db *gorm.DB, project external.Project, cfg Config, clk *wi1TestClock, gh *engineTestGitHub) *Service {
	t.Helper()
	if clk == nil {
		clk = newWI1TestClock()
	}
	if gh == nil {
		gh = newEngineTestGitHub(map[string]string{"main": "head-main", "integ/valid": "head-valid"})
	}
	svc, err := New(Options{
		Project:  project,
		Config:   cfg,
		DB:       db,
		External: &engineTestExternal{},
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		Clock:    clk,
		GitHub:   gh,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), wi1TestHang)
		defer cancel()
		if err := svc.Stop(ctx); err != nil {
			t.Errorf("Stop() error = %v", err)
		}
		if svc.workCancel != nil {
			svc.workCancel()
		}
	})
	return svc
}

func wi1NewEnv(t *testing.T, mutate func(*Config)) *wi1TestEnv {
	t.Helper()
	runtimeTestUseSkeletonSeams(t)
	db := newStoreTestDB(t)
	cfg := wi1TestConfig()
	if mutate != nil {
		mutate(&cfg)
	}
	clk := newWI1TestClock()
	gh := newEngineTestGitHub(map[string]string{"main": "head-main", "integ/valid": "head-valid"})
	svc := wi1TestNewService(t, db, wi1TestProject(), cfg, clk, gh)
	return &wi1TestEnv{t: t, db: db, svc: svc, gh: gh, clk: clk, repo: svc.repoKey(), cfg: cfg}
}

func (e *wi1TestEnv) start() {
	e.t.Helper()
	if err := e.svc.Start(context.Background()); err != nil {
		e.t.Fatalf("Start() error = %v", err)
	}
}

func (e *wi1TestEnv) now() time.Time {
	return e.clk.Now()
}

func wi1TimePtr(t time.Time) *time.Time {
	u := t.UTC()
	return &u
}

type wi1SegmentSpec struct {
	State   string
	CheckPR *int
}

func wi1TestIntPtr(value int) *int { return &value }

func wi1Problem(t *testing.T, err error) *apperr.Error {
	t.Helper()
	if err == nil {
		t.Fatal("expected a problem error, got nil")
	}
	var perr *apperr.Error
	if !errors.As(err, &perr) || perr == nil {
		t.Fatalf("error %#v is not *apperr.Error", err)
	}
	return perr
}

func wi1ProblemCode(t *testing.T, err error) (string, int, apperr.Extensions) {
	t.Helper()
	perr := wi1Problem(t, err)
	p := apperr.Problem(perr)
	return p.Type, p.Status, perr.Extensions
}

func wi1AssertProblem(t *testing.T, err error, wantType string, wantStatus int, wantTitle, wantDetail string) {
	t.Helper()
	perr := wi1Problem(t, err)
	p := apperr.Problem(perr)
	if wantType != "" && p.Type != wantType {
		t.Errorf("problem type = %q, want %q", p.Type, wantType)
	}
	if p.Status != wantStatus {
		t.Errorf("problem status = %d, want %d", p.Status, wantStatus)
	}
	if wantTitle != "" && p.Title != wantTitle {
		t.Errorf("problem title = %q, want %q", p.Title, wantTitle)
	}
	if wantDetail != "" && p.Detail != wantDetail {
		t.Errorf("problem detail = %q, want %q", p.Detail, wantDetail)
	}
}

func wi1LoadTarget(t *testing.T, env *wi1TestEnv, target string) targetRow {
	t.Helper()
	row, found, err := env.svc.store.targetByKey(env.db, env.repo, target)
	if err != nil {
		t.Fatalf("loading target %s: %v", target, err)
	}
	if !found {
		t.Fatalf("target %s not found", target)
	}
	return row
}

func wi1SeedTarget(t *testing.T, env *wi1TestEnv, target string, mutate func(*targetRow)) targetRow {
	t.Helper()
	head := "head-" + strings.ReplaceAll(target, "/", "-")
	row := targetRow{
		Repo:           env.repo,
		Target:         target,
		TargetHead:     head,
		NextBase:       head,
		LastLandedHead: head,
		Updated:        env.now(),
	}
	if mutate != nil {
		mutate(&row)
	}
	if err := env.svc.store.createTarget(env.db, row); err != nil {
		t.Fatalf("creating target %s: %v", target, err)
	}
	return wi1LoadTarget(t, env, target)
}

func wi1SetBaseline(t *testing.T, env *wi1TestEnv, target, head string, observedAt time.Time) {
	t.Helper()
	row := wi1LoadTarget(t, env, target)
	row.TargetHead = head
	row.NextBase = head
	row.LastLandedHead = head
	row.ObservedAt = wi1TimePtr(observedAt)
	if err := env.svc.store.updateTarget(env.db, row); err != nil {
		t.Fatalf("setting baseline for %s: %v", target, err)
	}
}

func wi1InsertSegment(t *testing.T, env *wi1TestEnv, row segmentRow) segmentRow {
	t.Helper()
	if row.Repo == "" {
		row.Repo = env.repo
	}
	if row.Target == "" {
		row.Target = "main"
	}
	if row.AcceptedAt.IsZero() {
		row.AcceptedAt = env.now()
	}
	if err := env.svc.store.insertSegment(env.db, &row); err != nil {
		t.Fatalf("inserting segment %s: %v", row.Branch, err)
	}
	return row
}

func wi1SeedQueue(t *testing.T, env *wi1TestEnv, targetHead string, specs []wi1SegmentSpec) (targetRow, []segmentRow) {
	t.Helper()
	row, found, err := env.svc.store.targetByKey(env.db, env.repo, "main")
	if err != nil {
		t.Fatalf("loading target main: %v", err)
	}
	observed := env.now()
	if !found {
		row = targetRow{Repo: env.repo, Target: "main"}
	}
	row.TargetHead = targetHead
	row.NextBase = targetHead
	row.LastLandedHead = targetHead
	row.ObservedAt = &observed
	row.Updated = observed
	row.InvalidAt = nil
	if found {
		err = env.svc.store.updateTarget(env.db, row)
	} else {
		err = env.svc.store.createTarget(env.db, row)
	}
	if err != nil {
		t.Fatalf("seeding target main: %v", err)
	}

	rows := make([]segmentRow, 0, len(specs))
	base := targetHead
	for i, spec := range specs {
		acceptedAt := env.now().Add(time.Duration(i) * time.Minute)
		segment := segmentRow{
			Repo:        env.repo,
			Target:      "main",
			Branch:      fmt.Sprintf("train/main/20261214-%06d", i+1),
			Kind:        "segment",
			Base:        base,
			Head:        fmt.Sprintf("%040x", i+1),
			Tag:         fmt.Sprintf("tag-%d", i+1),
			RequestedBy: fmt.Sprintf("session-%d", i+1),
			State:       spec.State,
			CheckPR:     spec.CheckPR,
			AcceptedAt:  acceptedAt,
		}
		if spec.State == "failed" {
			segment.FailedAt = wi1TimePtr(acceptedAt)
		}
		segment = wi1InsertSegment(t, env, segment)
		rows = append(rows, segment)
		base = segment.Head
	}
	updated := wi1LoadTarget(t, env, "main")
	updated.NextBase = base
	if err := env.svc.store.updateTarget(env.db, updated); err != nil {
		t.Fatalf("updating seeded target next_base: %v", err)
	}
	return updated, rows
}

func wi1SeedRun(t *testing.T, env *wi1TestEnv, segmentID, runID int64, ended bool) runRow {
	t.Helper()
	row := runRow{
		Repo:        env.repo,
		SegmentID:   segmentID,
		GitHubRunID: runID,
		RunAttempt:  1,
		URL:         fmt.Sprintf("https://example.test/runs/%d", runID),
		Started:     wi1TimePtr(env.now().Add(-time.Minute)),
	}
	if ended {
		endedAt := env.now().Add(-30 * time.Second)
		row.Ended = &endedAt
		row.Verdict = "passed"
	}
	if err := env.svc.store.insertRun(env.db, &row); err != nil {
		t.Fatalf("inserting run %d: %v", runID, err)
	}
	return row
}

func wi1SeedPendingLand(t *testing.T, env *wi1TestEnv, seg segmentRow) int64 {
	t.Helper()
	rawIntent, err := json.Marshal(actionIntent{
		Kind:      actionKindLand,
		Target:    seg.Target,
		SegmentID: seg.ID,
		Branch:    seg.Branch,
		Base:      seg.Base,
		Head:      seg.Head,
		SHA:       seg.Head,
	})
	if err != nil {
		t.Fatalf("encoding land intent: %v", err)
	}
	unknownAt := env.now()
	rawResult, err := json.Marshal(actionResult{UnknownAt: &unknownAt})
	if err != nil {
		t.Fatalf("encoding land result: %v", err)
	}
	id, err := env.svc.store.insertAction(env.db, actionRow{
		Repo:    env.repo,
		Target:  seg.Target,
		Kind:    actionKindLand,
		Intent:  string(rawIntent),
		Result:  string(rawResult),
		Status:  string(actionPending),
		Created: unknownAt,
	})
	if err != nil {
		t.Fatalf("inserting pending land action: %v", err)
	}
	return id
}

func wi1OpenSegmentIDs(t *testing.T, env *wi1TestEnv, target string) []int64 {
	t.Helper()
	open, err := env.svc.store.openSegments(env.db, env.repo, target)
	if err != nil {
		t.Fatalf("listing open segments for %s: %v", target, err)
	}
	ids := make([]int64, 0, len(open))
	for _, segment := range open {
		ids = append(ids, segment.ID)
	}
	return ids
}

func wi1Events(t *testing.T, env *wi1TestEnv, target string) []Event {
	t.Helper()
	events, err := env.svc.store.eventsAfter(env.db, env.repo, target, 0, 0, 0)
	if err != nil {
		t.Fatalf("reading events for %s: %v", target, err)
	}
	return events
}

func wi1Payloads(t *testing.T, env *wi1TestEnv, target string) []map[string]any {
	t.Helper()
	var rows []eventRow
	if err := env.db.Table("train_events").Where("repo = ? AND target = ?", env.repo, target).Order("id ASC").Find(&rows).Error; err != nil {
		t.Fatalf("reading event rows for %s: %v", target, err)
	}
	payloads := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		var payload map[string]any
		if err := json.Unmarshal([]byte(row.Payload), &payload); err != nil {
			t.Fatalf("decoding payload for event %d: %v", row.ID, err)
		}
		payloads = append(payloads, payload)
	}
	return payloads
}

func wi1Actions(t *testing.T, env *wi1TestEnv, target string) []actionRow {
	t.Helper()
	var rows []actionRow
	if err := env.db.Table("train_actions").Where("repo = ? AND target = ?", env.repo, target).Order("id ASC").Find(&rows).Error; err != nil {
		t.Fatalf("reading actions for %s: %v", target, err)
	}
	return rows
}

func wi1DecodeIntent(t *testing.T, raw string) map[string]any {
	t.Helper()
	var intent map[string]any
	if err := json.Unmarshal([]byte(raw), &intent); err != nil {
		t.Fatalf("decoding action intent %q: %v", raw, err)
	}
	return intent
}

func wi1TableCount(t *testing.T, db *gorm.DB, table string) int64 {
	t.Helper()
	var count int64
	if err := db.Table(table).Count(&count).Error; err != nil {
		t.Fatalf("counting %s: %v", table, err)
	}
	return count
}

func wi1WatchEventIDs(events []Event) []int64 {
	ids := make([]int64, 0, len(events))
	for _, event := range events {
		ids = append(ids, event.ID)
	}
	return ids
}

func wi1Subscribe(t *testing.T, env *wi1TestEnv, target string, max int) (*actorTestWatcher, *targetActor, watchSubscription) {
	t.Helper()
	actor, err := env.svc.ensureActor(target)
	if err != nil {
		t.Fatalf("ensuring actor %s: %v", target, err)
	}
	watcher := newActorTestWatcher(max)
	sub, ok := actor.subscribeWatch(context.Background(), watcher)
	if !ok {
		t.Fatalf("subscribeWatch for %s returned false", target)
	}
	return watcher, actor, sub
}

func wi1TimePtrEqual(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

func wi1IntPtrEqual(a, b *int) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func wi1AssertSegmentUnchanged(t *testing.T, got, want segmentRow) {
	t.Helper()
	if got.State != want.State || got.Why != want.Why || got.Branch != want.Branch || got.Head != want.Head || got.Base != want.Base || got.Kind != want.Kind {
		t.Errorf("segment %d changed: got state=%q why=%q branch=%q head=%q base=%q kind=%q, want %q/%q/%q/%q/%q/%q",
			want.ID, got.State, got.Why, got.Branch, got.Head, got.Base, got.Kind,
			want.State, want.Why, want.Branch, want.Head, want.Base, want.Kind)
	}
	if !wi1TimePtrEqual(got.Ended, want.Ended) {
		t.Errorf("segment %d ended = %v, want %v", want.ID, got.Ended, want.Ended)
	}
	if !wi1TimePtrEqual(got.FailedAt, want.FailedAt) {
		t.Errorf("segment %d failed_at = %v, want %v", want.ID, got.FailedAt, want.FailedAt)
	}
	if !got.AcceptedAt.Equal(want.AcceptedAt) {
		t.Errorf("segment %d accepted_at = %v, want %v", want.ID, got.AcceptedAt, want.AcceptedAt)
	}
	if !wi1IntPtrEqual(got.CheckPR, want.CheckPR) {
		t.Errorf("segment %d check_pr = %v, want %v", want.ID, got.CheckPR, want.CheckPR)
	}
}

func wi1AssertTargetUnchanged(t *testing.T, got, want targetRow) {
	t.Helper()
	if got.TargetHead != want.TargetHead || got.NextBase != want.NextBase || got.LastLandedHead != want.LastLandedHead || got.LastCursor != want.LastCursor {
		t.Errorf("target heads/cursor changed: got %q/%q/%q/%d, want %q/%q/%q/%d",
			got.TargetHead, got.NextBase, got.LastLandedHead, got.LastCursor,
			want.TargetHead, want.NextBase, want.LastLandedHead, want.LastCursor)
	}
	if !wi1TimePtrEqual(got.InvalidAt, want.InvalidAt) || !wi1TimePtrEqual(got.ObservedAt, want.ObservedAt) {
		t.Errorf("target timestamps changed: invalid_at=%v observed_at=%v, want %v/%v",
			got.InvalidAt, got.ObservedAt, want.InvalidAt, want.ObservedAt)
	}
	if !got.Updated.Equal(want.Updated) {
		t.Errorf("target updated = %v, want %v", got.Updated, want.Updated)
	}
}

func wi1PayloadInt64(t *testing.T, payload map[string]any, key string) int64 {
	t.Helper()
	value, ok := payload[key].(float64)
	if !ok {
		t.Fatalf("payload %s = %#v, want number", key, payload[key])
	}
	return int64(value)
}

type wi1VoidCall struct {
	Kind       string
	Target     string
	SegmentIDs []int64
	ActionIDs  []int64
}

type wi1VoidHooks struct {
	mu         sync.Mutex
	calls      []wi1VoidCall
	segmentErr error
	actionErr  error
	onCall     func(kind, target string, segmentIDs, actionIDs []int64)
}

func (h *wi1VoidHooks) SegmentsVoided(ctx context.Context, target string, segmentIDs []int64) error {
	return h.record(ctx, "segments", target, segmentIDs, nil, h.segmentErr)
}

func (h *wi1VoidHooks) PendingActions(ctx context.Context, target string, actionIDs []int64) error {
	return h.record(ctx, "actions", target, nil, actionIDs, h.actionErr)
}

func (h *wi1VoidHooks) record(_ context.Context, kind, target string, segmentIDs, actionIDs []int64, err error) error {
	segments := append([]int64(nil), segmentIDs...)
	actions := append([]int64(nil), actionIDs...)
	h.mu.Lock()
	h.calls = append(h.calls, wi1VoidCall{
		Kind:       kind,
		Target:     target,
		SegmentIDs: segments,
		ActionIDs:  actions,
	})
	callback := h.onCall
	h.mu.Unlock()
	if callback != nil {
		callback(kind, target, segments, actions)
	}
	return err
}

func (h *wi1VoidHooks) snapshotCalls() []wi1VoidCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]wi1VoidCall(nil), h.calls...)
}

type wi1SyncBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *wi1SyncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *wi1SyncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestCancelRequestValidation checks invalid cancellation requests and missing segments are refused without changing state.
func TestCancelRequestValidation(t *testing.T) {
	env := wi1NewEnv(t, nil)
	env.start()
	_, segs := wi1SeedQueue(t, env, "target-head", []wi1SegmentSpec{{State: "accepted"}})
	seg := segs[0]
	beforeTarget := wi1LoadTarget(t, env, "main")
	watcher, actor, _ := wi1Subscribe(t, env, "main", 10)
	signal := actor.eventSignal()

	cases := []struct {
		name       string
		in         CancelRequest
		wantTitle  string
		wantDetail string
	}{
		{
			name:       "missing requested_by",
			in:         CancelRequest{ID: seg.ID, Reason: "withdraw"},
			wantDetail: "requested_by is required",
		},
		{
			name:       "blank requested_by",
			in:         CancelRequest{ID: seg.ID, Reason: "withdraw", RequestedBy: "   "},
			wantDetail: "requested_by is required",
		},
		{
			name:       "requested_by too long",
			in:         CancelRequest{ID: seg.ID, Reason: "withdraw", RequestedBy: strings.Repeat("u", 1025)},
			wantDetail: "requested_by must be at most 1024 bytes",
		},
		{
			name:       "reason too long",
			in:         CancelRequest{ID: seg.ID, RequestedBy: "engineer/session-b", Reason: strings.Repeat("x", 1025)},
			wantDetail: "reason must be at most 1024 bytes",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := env.svc.Cancel(context.Background(), tc.in)
			if err == nil {
				t.Fatalf("Cancel succeeded with response %+v", resp)
			}
			wi1AssertProblem(t, err, apperr.ProblemType(apperr.InvalidArgument), http.StatusBadRequest, "Bad Request", tc.wantDetail)
		})
	}

	t.Run("missing segment", func(t *testing.T) {
		resp, err := env.svc.Cancel(context.Background(), CancelRequest{
			ID:          9999,
			Reason:      "withdraw",
			RequestedBy: "engineer/session-b",
		})
		if err == nil {
			t.Fatalf("Cancel on missing segment succeeded with response %+v", resp)
		}
		perr := wi1Problem(t, err)
		p := apperr.Problem(perr)
		if p.Type != apperr.ProblemType(apperr.NotFound) || p.Status != http.StatusNotFound || p.Title != "segment not found" || perr.Detail != "" {
			t.Errorf("missing segment problem = type:%q status:%d title:%q detail:%q", p.Type, p.Status, p.Title, perr.Detail)
		}
	})

	gotSeg, found, err := env.svc.store.segmentByID(env.db, env.repo, seg.ID)
	if err != nil || !found {
		t.Fatalf("loading segment after failures: found=%v err=%v", found, err)
	}
	wi1AssertSegmentUnchanged(t, gotSeg, seg)
	wi1AssertTargetUnchanged(t, wi1LoadTarget(t, env, "main"), beforeTarget)
	if count := wi1TableCount(t, env.db, "train_events"); count != 0 {
		t.Errorf("events after rejected requests = %d, want 0", count)
	}
	if count := wi1TableCount(t, env.db, "train_actions"); count != 0 {
		t.Errorf("actions after rejected requests = %d, want 0", count)
	}
	if ids := wi1OpenSegmentIDs(t, env, "main"); !reflect.DeepEqual(ids, []int64{seg.ID}) {
		t.Errorf("open segments after rejected requests = %v, want [%d]", ids, seg.ID)
	}
	if received := watcher.snapshot(); len(received) != 0 {
		t.Errorf("watcher received %d events on rejected requests, want 0", len(received))
	}
	select {
	case <-signal:
		t.Error("event waiter was woken by rejected requests")
	default:
	}
}

// TestCancelReasonBoundaries checks empty, 1024-byte and oversized cancellation reasons.
func TestCancelReasonBoundaries(t *testing.T) {
	cases := []struct {
		name       string
		reason     string
		wantAccept bool
	}{
		{"empty reason is allowed", "", true},
		{"1024 byte reason is accepted", strings.Repeat("x", 1024), true},
		{"1025 byte reason is rejected", strings.Repeat("y", 1025), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := wi1NewEnv(t, nil)
			env.start()
			target, segs := wi1SeedQueue(t, env, "target-head", []wi1SegmentSpec{{State: "accepted"}})
			seg := segs[0]
			const requestedBy = "engineer/session-b"
			resp, err := env.svc.Cancel(context.Background(), CancelRequest{
				ID:          seg.ID,
				Reason:      tc.reason,
				RequestedBy: requestedBy,
			})
			if !tc.wantAccept {
				if err == nil {
					t.Fatalf("Cancel with %d byte reason succeeded: %+v", len(tc.reason), resp)
				}
				wi1AssertProblem(t, err, apperr.ProblemType(apperr.InvalidArgument), http.StatusBadRequest, "Bad Request", "reason must be at most 1024 bytes")
				got, found, loadErr := env.svc.store.segmentByID(env.db, env.repo, seg.ID)
				if loadErr != nil || !found {
					t.Fatalf("loading segment after rejection: found=%v err=%v", found, loadErr)
				}
				wi1AssertSegmentUnchanged(t, got, seg)
				if count := wi1TableCount(t, env.db, "train_events"); count != 0 {
					t.Errorf("events after rejection = %d, want 0", count)
				}
				if count := wi1TableCount(t, env.db, "train_actions"); count != 0 {
					t.Errorf("actions after rejection = %d, want 0", count)
				}
				if ids := wi1OpenSegmentIDs(t, env, "main"); !reflect.DeepEqual(ids, []int64{seg.ID}) {
					t.Errorf("open segments after rejection = %v, want [%d]", ids, seg.ID)
				}
				return
			}
			if err != nil {
				t.Fatalf("Cancel with %d byte reason: %v", len(tc.reason), err)
			}
			if !reflect.DeepEqual(resp.VoidedSegments, []int64{seg.ID}) || resp.NextBase != target.TargetHead || resp.Cursor == 0 {
				t.Errorf("response = %+v, want voided [%d] next_base %s cursor > 0", resp, seg.ID, target.TargetHead)
			}
			got, found, err := env.svc.store.segmentByID(env.db, env.repo, seg.ID)
			if err != nil || !found {
				t.Fatalf("loading voided segment: found=%v err=%v", found, err)
			}
			if got.State != "voided" || got.Why != tc.reason || got.Ended == nil || !got.Ended.Equal(env.now()) {
				t.Errorf("voided segment state=%q why=%q ended=%v, want voided/%q/%v", got.State, got.Why, got.Ended, tc.reason, env.now())
			}
			events := wi1Events(t, env, "main")
			if len(events) != 1 {
				t.Fatalf("events = %d, want 1", len(events))
			}
			event := events[0]
			if event.Type != "segment_voided" || event.Reason != "cancelled" || event.ReasonDetail != tc.reason || event.By != requestedBy || event.NextBase != target.TargetHead {
				t.Errorf("event = %+v, want cancelled by %s detail %q next_base %s", event, requestedBy, tc.reason, target.TargetHead)
			}
			payloads := wi1Payloads(t, env, "main")
			if len(payloads) != 1 {
				t.Fatalf("stored payloads = %d, want 1", len(payloads))
			}
			detail, ok := payloads[0]["reason_detail"]
			if !ok || detail != tc.reason {
				t.Errorf("payload reason_detail = %v (present=%v), want %q", detail, ok, tc.reason)
			}
		})
	}
}

// TestCancelCascadeFirstMiddleLastAndFailed checks first, middle, last and failed segment cancellations roll back next_base and emit cascade events.
func TestCancelCascadeFirstMiddleLastAndFailed(t *testing.T) {
	type scenario struct {
		name         string
		specs        []wi1SegmentSpec
		cancelIndex  int
		nextBaseFunc func(targetHead string, segs []segmentRow) string
		subscribe    bool
	}
	scenarios := []scenario{
		{
			name:         "cancel first segment falls back to target head",
			specs:        []wi1SegmentSpec{{State: "accepted"}, {State: "checking"}, {State: "passed"}, {State: "failed"}},
			cancelIndex:  0,
			nextBaseFunc: func(targetHead string, _ []segmentRow) string { return targetHead },
			subscribe:    true,
		},
		{
			name:         "cancel middle segment rolls back to previous open head",
			specs:        []wi1SegmentSpec{{State: "accepted"}, {State: "checking"}, {State: "passed"}},
			cancelIndex:  1,
			nextBaseFunc: func(_ string, segs []segmentRow) string { return segs[0].Head },
			subscribe:    true,
		},
		{
			name:         "cancel last segment supersedes only itself",
			specs:        []wi1SegmentSpec{{State: "accepted"}, {State: "checking"}, {State: "passed"}},
			cancelIndex:  2,
			nextBaseFunc: func(_ string, segs []segmentRow) string { return segs[1].Head },
			subscribe:    false,
		},
		{
			name:         "cancel failed segment voids it and later segments",
			specs:        []wi1SegmentSpec{{State: "accepted"}, {State: "failed"}, {State: "checking"}, {State: "passed"}},
			cancelIndex:  1,
			nextBaseFunc: func(_ string, segs []segmentRow) string { return segs[0].Head },
			subscribe:    true,
		},
	}
	const (
		targetHead  = "target-head"
		reason      = "target moved; rebuilding against new next_base"
		requestedBy = "engineer/session-b"
	)
	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			env := wi1NewEnv(t, nil)
			env.start()
			beforeTarget, segs := wi1SeedQueue(t, env, targetHead, sc.specs)
			targetSeg := segs[sc.cancelIndex]
			wantNextBase := sc.nextBaseFunc(targetHead, segs)
			wantVoided := make([]int64, 0, len(segs)-sc.cancelIndex)
			for _, segment := range segs[sc.cancelIndex:] {
				wantVoided = append(wantVoided, segment.ID)
			}
			wantOpen := make([]int64, 0, sc.cancelIndex)
			for _, segment := range segs[:sc.cancelIndex] {
				wantOpen = append(wantOpen, segment.ID)
			}

			var watcher *actorTestWatcher
			var signal <-chan struct{}
			if sc.subscribe {
				var actor *targetActor
				var sub watchSubscription
				watcher, actor, sub = wi1Subscribe(t, env, "main", 32)
				if sub.Cursor != 0 {
					t.Fatalf("subscription cursor = %d, want 0", sub.Cursor)
				}
				signal = actor.eventSignal()
			}

			resp, err := env.svc.Cancel(context.Background(), CancelRequest{
				ID:          targetSeg.ID,
				Reason:      reason,
				RequestedBy: requestedBy,
			})
			if err != nil {
				t.Fatalf("Cancel: %v", err)
			}
			if !reflect.DeepEqual(resp.VoidedSegments, wantVoided) {
				t.Errorf("voided_segments = %v, want %v", resp.VoidedSegments, wantVoided)
			}
			if resp.NextBase != wantNextBase {
				t.Errorf("response next_base = %q, want %q", resp.NextBase, wantNextBase)
			}

			events := wi1Events(t, env, "main")
			if len(events) != len(wantVoided) {
				t.Fatalf("events = %d, want %d", len(events), len(wantVoided))
			}
			if resp.Cursor != events[len(events)-1].ID {
				t.Errorf("response cursor = %d, want last event id %d", resp.Cursor, events[len(events)-1].ID)
			}
			payloads := wi1Payloads(t, env, "main")
			if len(payloads) != len(wantVoided) {
				t.Fatalf("stored payloads = %d, want %d", len(payloads), len(wantVoided))
			}
			for i, segment := range segs[sc.cancelIndex:] {
				wantReason := "superseded"
				if i == 0 {
					wantReason = "cancelled"
				}
				event := events[i]
				if event.Type != "segment_voided" || event.Target != "main" || event.SchemaVersion != 1 {
					t.Errorf("event %d header = %+v", i, event)
				}
				if event.SegmentID != segment.ID || event.Branch != segment.Branch || event.Head != segment.Head {
					t.Errorf("event %d locator = %+v, want segment %+v", i, event, segment)
				}
				if event.Reason != wantReason || event.ReasonDetail != reason || event.By != requestedBy || event.NextBase != wantNextBase {
					t.Errorf("event %d reason/detail/by/next_base = %q/%q/%q/%q, want %q/%q/%q/%q",
						i, event.Reason, event.ReasonDetail, event.By, event.NextBase,
						wantReason, reason, requestedBy, wantNextBase)
				}
				if !event.At.Equal(env.now()) {
					t.Errorf("event %d at = %v, want %v", i, event.At, env.now())
				}
				if i > 0 && event.ID <= events[i-1].ID {
					t.Errorf("event ids not ascending: %d then %d", events[i-1].ID, event.ID)
				}

				payload := payloads[i]
				for _, key := range []string{"target", "schema_version", "segment_id", "branch", "head", "reason", "reason_detail", "by", "next_base"} {
					if _, ok := payload[key]; !ok {
						t.Errorf("payload %d missing key %q: %v", i, key, payload)
					}
				}
				if payload["target"] != "main" || payload["schema_version"] != float64(1) {
					t.Errorf("payload %d header = %v", i, payload)
				}
				if wi1PayloadInt64(t, payload, "segment_id") != segment.ID {
					t.Errorf("payload %d segment_id = %v, want %d", i, payload["segment_id"], segment.ID)
				}
				if payload["branch"] != segment.Branch || payload["head"] != segment.Head {
					t.Errorf("payload %d branch/head = %v/%v, want %q/%q", i, payload["branch"], payload["head"], segment.Branch, segment.Head)
				}
				if payload["reason"] != wantReason || payload["reason_detail"] != reason || payload["by"] != requestedBy || payload["next_base"] != wantNextBase {
					t.Errorf("payload %d fields = %v", i, payload)
				}

				got, found, err := env.svc.store.segmentByID(env.db, env.repo, segment.ID)
				if err != nil || !found {
					t.Fatalf("loading voided segment %d: found=%v err=%v", segment.ID, found, err)
				}
				if got.State != "voided" || got.Why != reason {
					t.Errorf("voided segment %d state/why = %q/%q, want voided/%q", segment.ID, got.State, got.Why, reason)
				}
				if got.Ended == nil || !got.Ended.Equal(env.now()) || got.Ended.Location() != time.UTC {
					t.Errorf("voided segment %d ended = %v, want %v UTC", segment.ID, got.Ended, env.now())
				}
				if got.Branch != segment.Branch || got.Head != segment.Head || got.Base != segment.Base || got.Kind != segment.Kind || got.RequestedBy != segment.RequestedBy || !got.AcceptedAt.Equal(segment.AcceptedAt) {
					t.Errorf("voided segment %d lost immutable fields: got %+v want %+v", segment.ID, got, segment)
				}
			}

			for _, segment := range segs[:sc.cancelIndex] {
				got, found, err := env.svc.store.segmentByID(env.db, env.repo, segment.ID)
				if err != nil || !found {
					t.Fatalf("loading surviving segment %d: found=%v err=%v", segment.ID, found, err)
				}
				wi1AssertSegmentUnchanged(t, got, segment)
			}
			if ids := wi1OpenSegmentIDs(t, env, "main"); !reflect.DeepEqual(ids, wantOpen) {
				t.Errorf("open segments = %v, want %v", ids, wantOpen)
			}

			gotTarget := wi1LoadTarget(t, env, "main")
			if gotTarget.NextBase != wantNextBase || gotTarget.LastCursor != resp.Cursor {
				t.Errorf("target next_base/cursor = %q/%d, want %q/%d", gotTarget.NextBase, gotTarget.LastCursor, wantNextBase, resp.Cursor)
			}
			if gotTarget.TargetHead != beforeTarget.TargetHead || gotTarget.LastLandedHead != beforeTarget.LastLandedHead {
				t.Errorf("target heads = %q/%q, want %q/%q", gotTarget.TargetHead, gotTarget.LastLandedHead, beforeTarget.TargetHead, beforeTarget.LastLandedHead)
			}
			if !wi1TimePtrEqual(gotTarget.ObservedAt, beforeTarget.ObservedAt) {
				t.Errorf("target observed_at = %v, want unchanged %v", gotTarget.ObservedAt, beforeTarget.ObservedAt)
			}
			if gotTarget.InvalidAt != nil {
				t.Errorf("target invalid_at = %v, want nil", gotTarget.InvalidAt)
			}

			if count := wi1TableCount(t, env.db, "train_actions"); count != 0 {
				t.Errorf("actions = %d for segments without checks, want 0", count)
			}
			if calls := env.gh.totalCalls(); calls != 0 {
				t.Errorf("GitHub calls = %d, want 0", calls)
			}

			if sc.subscribe {
				if watcher.isClosed() {
					t.Error("watcher was closed by cancel")
				}
				received := watcher.snapshot()
				if !reflect.DeepEqual(wi1WatchEventIDs(received), wi1WatchEventIDs(events)) {
					t.Errorf("watcher event ids = %v, want %v", wi1WatchEventIDs(received), wi1WatchEventIDs(events))
				}
				for i := range received {
					if received[i].Type != events[i].Type || received[i].SegmentID != events[i].SegmentID || received[i].Reason != events[i].Reason || received[i].NextBase != events[i].NextBase {
						t.Errorf("watcher event %d = %+v, want %+v", i, received[i], events[i])
					}
				}
				select {
				case <-signal:
				default:
					t.Error("event waiter was not woken by cancel commit")
				}
			}
		})
	}
}

// TestCancelQueuesPendingActionsWithoutBranchDeletion checks pending close and cancel intents are written without GitHub calls or branch deletion.
func TestCancelQueuesPendingActionsWithoutBranchDeletion(t *testing.T) {
	env := wi1NewEnv(t, nil)
	env.start()
	env.svc.pendingActionHook = &wi1VoidHooks{}
	const (
		targetHead  = "target-head"
		reason      = "withdrawing the queued work"
		requestedBy = "engineer/session-a"
	)
	_, segs := wi1SeedQueue(t, env, targetHead, []wi1SegmentSpec{
		{State: "accepted"},
		{State: "checking", CheckPR: wi1TestIntPtr(101)},
		{State: "passed", CheckPR: wi1TestIntPtr(202)},
		{State: "failed"},
		{State: "accepted"},
	})
	wi1SeedRun(t, env, segs[1].ID, 9000, true)
	wi1SeedRun(t, env, segs[1].ID, 9001, false)
	wi1SeedRun(t, env, segs[1].ID, 9002, false)
	wi1SeedRun(t, env, segs[2].ID, 9003, true)
	wi1SeedRun(t, env, segs[3].ID, 9004, false)

	resp, err := env.svc.Cancel(context.Background(), CancelRequest{
		ID:          segs[0].ID,
		Reason:      reason,
		RequestedBy: requestedBy,
	})
	if err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	wantVoided := []int64{segs[0].ID, segs[1].ID, segs[2].ID, segs[3].ID, segs[4].ID}
	if !reflect.DeepEqual(resp.VoidedSegments, wantVoided) {
		t.Errorf("voided_segments = %v, want %v", resp.VoidedSegments, wantVoided)
	}
	if resp.NextBase != targetHead {
		t.Errorf("next_base = %q, want %q", resp.NextBase, targetHead)
	}

	type expectedAction struct {
		kind   string
		intent string
	}
	wantActions := []expectedAction{
		{"close_check_request", fmt.Sprintf(`{"number":101,"branch":%q,"head":%q}`, segs[1].Branch, segs[1].Head)},
		{"cancel_run", fmt.Sprintf(`{"run_id":9001,"segment_id":%d}`, segs[1].ID)},
		{"cancel_run", fmt.Sprintf(`{"run_id":9002,"segment_id":%d}`, segs[1].ID)},
		{"close_check_request", fmt.Sprintf(`{"number":202,"branch":%q,"head":%q}`, segs[2].Branch, segs[2].Head)},
		{"cancel_run", fmt.Sprintf(`{"run_id":9004,"segment_id":%d}`, segs[3].ID)},
	}
	actions := wi1Actions(t, env, "main")
	if len(actions) != len(wantActions) {
		t.Fatalf("actions = %d (%+v), want %d", len(actions), actions, len(wantActions))
	}
	for i, action := range actions {
		want := wantActions[i]
		if action.Kind != want.kind || action.Intent != want.intent {
			t.Errorf("action %d = kind %q intent %q, want kind %q intent %q", i, action.Kind, action.Intent, want.kind, want.intent)
		}
		if action.Repo != env.repo || action.Target != "main" {
			t.Errorf("action %d target = %s/%s, want %s/main", i, action.Repo, action.Target, env.repo)
		}
		if action.Status != "pending" || action.Result != "" || action.Finished != nil {
			t.Errorf("action %d status/result/finished = %q/%q/%v, want pending/\"\"/nil", i, action.Status, action.Result, action.Finished)
		}
		if !action.Created.Equal(env.now()) || action.Created.Location() != time.UTC {
			t.Errorf("action %d created = %v, want %v UTC", i, action.Created, env.now())
		}
		intent := wi1DecodeIntent(t, action.Intent)
		switch action.Kind {
		case "close_check_request":
			if intent["branch"] == nil || intent["head"] == nil || intent["number"] == nil {
				t.Errorf("close intent %d = %v, want number, branch and head", i, intent)
			}
			if _, ok := intent["check_pr"]; ok {
				t.Errorf("close intent %d = %v, want no check_pr field", i, intent)
			}
		case "cancel_run":
			if intent["run_id"] == nil || intent["segment_id"] == nil {
				t.Errorf("cancel intent %d = %v, want run_id and segment_id", i, intent)
			}
		default:
			t.Errorf("action %d has unexpected kind %q", i, action.Kind)
		}
		if action.Kind == "delete_branch" {
			t.Errorf("action %d is delete_branch, want no branch deletion on cancel", i)
		}
	}
	var deleteActions int64
	if err := env.db.Table("train_actions").Where("kind = ?", "delete_branch").Count(&deleteActions).Error; err != nil {
		t.Fatalf("counting delete_branch actions: %v", err)
	}
	if deleteActions != 0 {
		t.Errorf("delete_branch actions = %d, want 0", deleteActions)
	}

	events := wi1Events(t, env, "main")
	if len(events) != len(wantVoided) {
		t.Fatalf("events = %d, want %d", len(events), len(wantVoided))
	}
	for i, event := range events {
		wantReason := "superseded"
		if i == 0 {
			wantReason = "cancelled"
		}
		if event.Type != "segment_voided" || event.SegmentID != segs[i].ID || event.Reason != wantReason || event.ReasonDetail != reason || event.By != requestedBy || event.NextBase != targetHead {
			t.Errorf("event %d = %+v, want %s segment %d by %s next_base %s", i, event, wantReason, segs[i].ID, requestedBy, targetHead)
		}
		if event.Target != "main" || event.Branch != segs[i].Branch || event.Head != segs[i].Head {
			t.Errorf("event %d locator = %+v, want segment %d fields", i, event, segs[i].ID)
		}
	}
	if resp.Cursor != events[len(events)-1].ID {
		t.Errorf("response cursor = %d, want %d", resp.Cursor, events[len(events)-1].ID)
	}
	if calls := env.gh.totalCalls(); calls != 0 {
		t.Errorf("GitHub calls = %d, want 0", calls)
	}
	if ids := wi1OpenSegmentIDs(t, env, "main"); len(ids) != 0 {
		t.Errorf("open segments after full cancel = %v, want none", ids)
	}
}

// TestCancelPostCommitHooks checks that void hooks run after commit with the committed state and event order.
func TestCancelPostCommitHooks(t *testing.T) {
	t.Run("hooks run after commit and observe committed state", func(t *testing.T) {
		env := wi1NewEnv(t, nil)
		env.start()
		_, segs := wi1SeedQueue(t, env, "target-head", []wi1SegmentSpec{
			{State: "accepted"},
			{State: "checking", CheckPR: wi1TestIntPtr(101)},
		})
		wi1SeedRun(t, env, segs[1].ID, 9301, false)
		watcher, _, _ := wi1Subscribe(t, env, "main", 10)

		var obs []string
		var errs []error
		var hookActions []actionRow
		hooks := &wi1VoidHooks{}
		hooks.onCall = func(kind, target string, segmentIDs, actionIDs []int64) {
			obs = append(obs, kind)
			if target != "main" {
				errs = append(errs, fmt.Errorf("hook target = %q, want main", target))
			}
			if received := watcher.snapshot(); len(received) != 2 || received[0].Type != "segment_voided" || received[1].Type != "segment_voided" {
				errs = append(errs, fmt.Errorf("watcher events at %s hook = %+v, want two segment_voided", kind, received))
			}
			targetAfterHook := wi1LoadTarget(t, env, "main")
			if targetAfterHook.NextBase != "target-head" {
				errs = append(errs, fmt.Errorf("target at %s hook = %+v", kind, targetAfterHook))
			}
			open, openErr := env.svc.store.openSegments(env.db, env.repo, "main")
			if openErr != nil || len(open) != 0 {
				errs = append(errs, fmt.Errorf("open segments at %s hook = %+v: %w", kind, open, openErr))
			}
			actions := wi1Actions(t, env, "main")
			if len(actions) != 2 {
				errs = append(errs, fmt.Errorf("actions at %s hook = %d, want 2", kind, len(actions)))
			} else if kind == "segments" {
				hookActions = actions
				if len(segmentIDs) != 2 || segmentIDs[0] != segs[0].ID || segmentIDs[1] != segs[1].ID {
					errs = append(errs, fmt.Errorf("segment hook IDs = %v, want [%d %d]", segmentIDs, segs[0].ID, segs[1].ID))
				}
			} else if len(actionIDs) != 2 || actionIDs[0] != actions[0].ID || actionIDs[1] != actions[1].ID {
				errs = append(errs, fmt.Errorf("action hook IDs = %v, want [%d %d]", actionIDs, actions[0].ID, actions[1].ID))
			}
		}
		env.svc.voidSegmentHook = hooks
		env.svc.pendingActionHook = hooks

		resp, err := env.svc.Cancel(context.Background(), CancelRequest{
			ID:          segs[0].ID,
			Reason:      "withdraw",
			RequestedBy: "engineer/session-a",
		})
		if err != nil {
			t.Fatalf("Cancel: %v", err)
		}
		if len(errs) != 0 {
			t.Errorf("hook observations: %v", errs)
		}
		if len(obs) != 2 || obs[0] != "segments" || obs[1] != "actions" {
			t.Errorf("hook order = %v, want [segments actions]", obs)
		}
		if !reflect.DeepEqual(resp.VoidedSegments, []int64{segs[0].ID, segs[1].ID}) {
			t.Errorf("voided_segments = %v", resp.VoidedSegments)
		}
		if len(hookActions) != 2 || hookActions[0].Kind != "close_check_request" || hookActions[1].Kind != "cancel_run" {
			t.Errorf("hook observed actions = %+v", hookActions)
		}
		calls := hooks.snapshotCalls()
		if len(calls) != 2 || len(calls[0].SegmentIDs) != 2 || len(calls[1].ActionIDs) != 2 {
			t.Errorf("recorded hook calls = %+v", calls)
		}
	})

	t.Run("hook error does not roll back commit", func(t *testing.T) {
		env := wi1NewEnv(t, nil)
		logs := &wi1SyncBuffer{}
		env.svc.logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		env.start()
		_, segs := wi1SeedQueue(t, env, "target-head", []wi1SegmentSpec{
			{State: "checking", CheckPR: wi1TestIntPtr(101)},
		})
		wi1SeedRun(t, env, segs[0].ID, 9302, false)
		hooks := &wi1VoidHooks{segmentErr: errors.New("segment hook failed"), actionErr: errors.New("action hook failed")}
		env.svc.voidSegmentHook = hooks
		env.svc.pendingActionHook = hooks

		resp, err := env.svc.Cancel(context.Background(), CancelRequest{
			ID:          segs[0].ID,
			Reason:      "withdraw",
			RequestedBy: "engineer/session-a",
		})
		if err != nil {
			t.Fatalf("Cancel returned error after hook failure: %v", err)
		}
		if !reflect.DeepEqual(resp.VoidedSegments, []int64{segs[0].ID}) {
			t.Errorf("voided_segments = %v, want [%d]", resp.VoidedSegments, segs[0].ID)
		}
		seg, found, err := env.svc.store.segmentByID(env.db, env.repo, segs[0].ID)
		if err != nil || !found || seg.State != "voided" || seg.Ended == nil {
			t.Errorf("committed segment = %+v found=%v err=%v", seg, found, err)
		}
		events := wi1Events(t, env, "main")
		if len(events) != 1 || events[0].Type != "segment_voided" || events[0].ID != resp.Cursor {
			t.Errorf("committed events = %+v, want segment_voided at cursor %d", events, resp.Cursor)
		}
		actions := wi1Actions(t, env, "main")
		if len(actions) != 2 || actions[0].Kind != "close_check_request" || actions[1].Kind != "cancel_run" {
			t.Errorf("committed actions = %+v, want two pending actions", actions)
		}
		if row := wi1LoadTarget(t, env, "main"); row.NextBase != "target-head" {
			t.Errorf("committed target = %+v", row)
		}
		calls := hooks.snapshotCalls()
		if len(calls) != 2 || calls[0].Kind != "segments" || calls[1].Kind != "actions" {
			t.Errorf("hook calls after first error = %+v, want both segments and actions", calls)
		}
		if !strings.Contains(logs.String(), "train post-commit hook failed") {
			t.Errorf("hook failures were not logged: %q", logs.String())
		}
	})

	t.Run("failed cancellation does not invoke hooks", func(t *testing.T) {
		env := wi1NewEnv(t, nil)
		env.start()
		wi1SeedQueue(t, env, "target-head", []wi1SegmentSpec{{State: "accepted"}})
		hooks := &wi1VoidHooks{}
		env.svc.voidSegmentHook = hooks
		env.svc.pendingActionHook = hooks
		_, err := env.svc.Cancel(context.Background(), CancelRequest{
			ID:          9999,
			RequestedBy: "engineer/session-a",
		})
		wi1AssertProblem(t, err, apperr.ProblemType(apperr.NotFound), http.StatusNotFound, "segment not found", "")
		if calls := hooks.snapshotCalls(); len(calls) != 0 {
			t.Errorf("hooks invoked on failed cancel: %+v", calls)
		}
	})
}

// TestCancelInvalidStatesAndTargetInvalid checks landed, voided, ended, unknown landing and invalid-target segments are refused without mutation.
func TestCancelInvalidStatesAndTargetInvalid(t *testing.T) {
	t.Run("landed segment is rejected without mutation", func(t *testing.T) {
		env := wi1NewEnv(t, nil)
		env.start()
		target := wi1LoadTarget(t, env, "main")
		endedAt := env.now().Add(-time.Hour)
		row := segmentRow{
			Repo:        env.repo,
			Target:      "main",
			Branch:      "train/main/landed",
			Kind:        "segment",
			Base:        "target-head",
			Head:        "landed-head",
			Tag:         "tag-landed",
			RequestedBy: "session-a",
			State:       "landed",
			CheckPR:     wi1TestIntPtr(301),
			AcceptedAt:  env.now().Add(-2 * time.Hour),
			Ended:       &endedAt,
		}
		seg := wi1InsertSegment(t, env, row)
		watcher, actor, _ := wi1Subscribe(t, env, "main", 10)
		signal := actor.eventSignal()

		resp, err := env.svc.Cancel(context.Background(), CancelRequest{ID: seg.ID, RequestedBy: "engineer/session-b"})
		if err == nil {
			t.Fatalf("Cancel on landed segment succeeded with %+v", resp)
		}
		wi1AssertProblem(t, err, apperr.ProblemType(apperr.InvalidState), http.StatusConflict, "segment already landed", "a landed segment cannot be cancelled")

		got, found, err := env.svc.store.segmentByID(env.db, env.repo, seg.ID)
		if err != nil || !found {
			t.Fatalf("loading landed segment: found=%v err=%v", found, err)
		}
		wi1AssertSegmentUnchanged(t, got, seg)
		wi1AssertTargetUnchanged(t, wi1LoadTarget(t, env, "main"), target)
		if count := wi1TableCount(t, env.db, "train_events"); count != 0 {
			t.Errorf("events = %d, want 0", count)
		}
		if count := wi1TableCount(t, env.db, "train_actions"); count != 0 {
			t.Errorf("actions = %d, want 0", count)
		}
		if received := watcher.snapshot(); len(received) != 0 {
			t.Errorf("watcher received %d events, want 0", len(received))
		}
		select {
		case <-signal:
			t.Error("event waiter woken by rejected cancel")
		default:
		}
	})

	t.Run("voided segment is rejected without mutation", func(t *testing.T) {
		env := wi1NewEnv(t, nil)
		env.start()
		target := wi1LoadTarget(t, env, "main")
		endedAt := env.now().Add(-time.Hour)
		row := segmentRow{
			Repo:        env.repo,
			Target:      "main",
			Branch:      "train/main/voided",
			Kind:        "segment",
			Base:        "target-head",
			Head:        "voided-head",
			RequestedBy: "session-a",
			State:       "voided",
			AcceptedAt:  env.now().Add(-2 * time.Hour),
			Ended:       &endedAt,
			Why:         "cancelled earlier",
		}
		seg := wi1InsertSegment(t, env, row)
		resp, err := env.svc.Cancel(context.Background(), CancelRequest{ID: seg.ID, RequestedBy: "engineer/session-b", Reason: "again"})
		if err == nil {
			t.Fatalf("Cancel on voided segment succeeded with %+v", resp)
		}
		wi1AssertProblem(t, err, apperr.ProblemType(apperr.InvalidState), http.StatusConflict, "segment already voided", "a voided segment cannot be cancelled")

		got, found, err := env.svc.store.segmentByID(env.db, env.repo, seg.ID)
		if err != nil || !found {
			t.Fatalf("loading voided segment: found=%v err=%v", found, err)
		}
		wi1AssertSegmentUnchanged(t, got, seg)
		wi1AssertTargetUnchanged(t, wi1LoadTarget(t, env, "main"), target)
		if count := wi1TableCount(t, env.db, "train_events"); count != 0 {
			t.Errorf("events = %d, want 0", count)
		}
		if count := wi1TableCount(t, env.db, "train_actions"); count != 0 {
			t.Errorf("actions = %d, want 0", count)
		}
	})

	t.Run("ended segment is rejected as not open", func(t *testing.T) {
		env := wi1NewEnv(t, nil)
		env.start()
		endedAt := env.now().Add(-time.Hour)
		row := segmentRow{
			Repo:        env.repo,
			Target:      "main",
			Branch:      "train/main/ended",
			Kind:        "segment",
			Base:        "target-head",
			Head:        "ended-head",
			RequestedBy: "session-a",
			State:       "accepted",
			AcceptedAt:  env.now().Add(-2 * time.Hour),
			Ended:       &endedAt,
		}
		seg := wi1InsertSegment(t, env, row)
		_, err := env.svc.Cancel(context.Background(), CancelRequest{ID: seg.ID, RequestedBy: "engineer/session-b"})
		if err == nil {
			t.Fatal("Cancel on ended segment succeeded")
		}
		wi1AssertProblem(t, err, apperr.ProblemType(apperr.InvalidState), http.StatusConflict, "segment is not open", "an ended segment cannot be cancelled")
	})

	t.Run("invalid target rejects open segment", func(t *testing.T) {
		env := wi1NewEnv(t, nil)
		env.start()
		target, segs := wi1SeedQueue(t, env, "target-head", []wi1SegmentSpec{{State: "accepted"}})
		seg := segs[0]
		invalidAt := env.now()
		target.InvalidAt = &invalidAt
		if err := env.svc.store.updateTarget(env.db, target); err != nil {
			t.Fatalf("marking target invalid: %v", err)
		}
		beforeTarget := wi1LoadTarget(t, env, "main")

		resp, err := env.svc.Cancel(context.Background(), CancelRequest{ID: seg.ID, RequestedBy: "engineer/session-b", Reason: "withdraw"})
		if err == nil {
			t.Fatalf("Cancel on invalid target succeeded with %+v", resp)
		}
		wi1AssertProblem(t, err, apperr.ProblemType(apperr.InvalidState), http.StatusConflict, "target is invalid", "the target is invalid; the segment cannot be cancelled")

		got, found, err := env.svc.store.segmentByID(env.db, env.repo, seg.ID)
		if err != nil || !found {
			t.Fatalf("loading segment on invalid target: found=%v err=%v", found, err)
		}
		wi1AssertSegmentUnchanged(t, got, seg)
		wi1AssertTargetUnchanged(t, wi1LoadTarget(t, env, "main"), beforeTarget)
		if count := wi1TableCount(t, env.db, "train_events"); count != 0 {
			t.Errorf("events = %d, want 0", count)
		}
		if count := wi1TableCount(t, env.db, "train_actions"); count != 0 {
			t.Errorf("actions = %d, want 0", count)
		}
	})

	t.Run("unknown landing rejects passed segment", func(t *testing.T) {
		env := wi1NewEnv(t, nil)
		env.start()
		beforeTarget, segs := wi1SeedQueue(t, env, "target-head", []wi1SegmentSpec{{State: "passed"}})
		seg := segs[0]
		rawIntent, err := json.Marshal(actionIntent{
			Kind:      actionKindLand,
			Target:    "main",
			SegmentID: seg.ID,
			Branch:    seg.Branch,
			Base:      seg.Base,
			Head:      seg.Head,
			SHA:       seg.Head,
		})
		if err != nil {
			t.Fatalf("encoding land intent: %v", err)
		}
		unknownAt := env.now()
		rawResult, err := json.Marshal(actionResult{UnknownAt: &unknownAt})
		if err != nil {
			t.Fatalf("encoding land result: %v", err)
		}
		if _, insertErr := env.svc.store.insertAction(env.db, actionRow{
			Repo:    env.repo,
			Target:  "main",
			Kind:    actionKindLand,
			Intent:  string(rawIntent),
			Result:  string(rawResult),
			Status:  string(actionPending),
			Created: unknownAt,
		}); insertErr != nil {
			t.Fatalf("inserting pending land action: %v", insertErr)
		}

		resp, err := env.svc.Cancel(context.Background(), CancelRequest{ID: seg.ID, RequestedBy: "ops", Reason: "stop"})
		if err == nil {
			t.Fatalf("Cancel with unknown landing succeeded with %+v", resp)
		}
		perr := wi1Problem(t, err)
		p := apperr.Problem(perr)
		if p.Type != apperr.ProblemType(apperr.InvalidState) || p.Status != http.StatusConflict || p.Title != "landing result is unknown" {
			t.Errorf("unknown landing problem = type:%q status:%d title:%q", p.Type, p.Status, p.Title)
		}
		if got := perr.Extensions["landing_segment_id"]; got != seg.ID {
			t.Errorf("landing_segment_id = %#v, want %d", got, seg.ID)
		}
		if !strings.Contains(perr.Detail, fmt.Sprintf("the landing of segment %d may already have been pushed", seg.ID)) {
			t.Errorf("detail = %q, want landing unknown detail", perr.Detail)
		}
		got, found, err := env.svc.store.segmentByID(env.db, env.repo, seg.ID)
		if err != nil || !found {
			t.Fatalf("loading passed segment: found=%v err=%v", found, err)
		}
		wi1AssertSegmentUnchanged(t, got, seg)
		wi1AssertTargetUnchanged(t, wi1LoadTarget(t, env, "main"), beforeTarget)
		if count := wi1TableCount(t, env.db, "train_events"); count != 0 {
			t.Errorf("events = %d, want 0", count)
		}
		if count := wi1TableCount(t, env.db, "train_actions"); count != 1 {
			t.Errorf("actions = %d, want the seeded pending land action only", count)
		}
	})
}

// TestCancelRollbackOnCommitFailure checks a failed event insert rolls back segment, target, action and watcher effects.
func TestCancelRollbackOnCommitFailure(t *testing.T) {
	env := wi1NewEnv(t, nil)
	logs := &wi1SyncBuffer{}
	env.svc.logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	env.start()
	target, segs := wi1SeedQueue(t, env, "target-head", []wi1SegmentSpec{
		{State: "checking", CheckPR: wi1TestIntPtr(101)},
	})
	seg := segs[0]
	wi1SeedRun(t, env, seg.ID, 9100, false)
	watcher, actor, _ := wi1Subscribe(t, env, "main", 10)
	signal := actor.eventSignal()

	if err := env.db.Exec("CREATE TRIGGER cancel_test_fail_events BEFORE INSERT ON train_events BEGIN SELECT RAISE(ABORT, 'event insert failed'); END;").Error; err != nil {
		t.Fatalf("creating failing event trigger: %v", err)
	}

	resp, err := env.svc.Cancel(context.Background(), CancelRequest{
		ID:          seg.ID,
		Reason:      "withdraw during rollback test",
		RequestedBy: "engineer/session-b",
	})
	if err == nil {
		t.Fatalf("Cancel with failing event insert succeeded: %+v", resp)
	}
	wi1AssertProblem(t, err, apperr.ProblemType(apperr.Internal), http.StatusInternalServerError, "Internal Server Error", "internal server error")
	perr := wi1Problem(t, err)
	if len(perr.Extensions) != 0 || strings.Contains(perr.Detail, "event insert failed") || strings.Contains(string(perr.Code), "internal-error") {
		t.Errorf("base 500 problem leaked internal detail or code: %+v", perr)
	}
	if logText := logs.String(); !strings.Contains(logText, "train storage error") || !strings.Contains(logText, "event insert failed") {
		t.Errorf("underlying store failure was not logged: %q", logText)
	}

	got, found, err := env.svc.store.segmentByID(env.db, env.repo, seg.ID)
	if err != nil || !found {
		t.Fatalf("loading segment after rollback: found=%v err=%v", found, err)
	}
	wi1AssertSegmentUnchanged(t, got, seg)
	wi1AssertTargetUnchanged(t, wi1LoadTarget(t, env, "main"), target)
	if count := wi1TableCount(t, env.db, "train_events"); count != 0 {
		t.Errorf("events after rollback = %d, want 0", count)
	}
	if count := wi1TableCount(t, env.db, "train_actions"); count != 0 {
		t.Errorf("actions after rollback = %d, want 0", count)
	}
	if ids := wi1OpenSegmentIDs(t, env, "main"); !reflect.DeepEqual(ids, []int64{seg.ID}) {
		t.Errorf("open segments after rollback = %v, want [%d]", ids, seg.ID)
	}
	if received := watcher.snapshot(); len(received) != 0 {
		t.Errorf("watcher received %d events after rollback, want 0", len(received))
	}
	select {
	case <-signal:
		t.Error("event waiter woken by failed commit")
	default:
	}
}

// TestCancelConcurrentRequests checks concurrent cancellations of one segment allow exactly one cascade.
func TestCancelConcurrentRequests(t *testing.T) {
	env := wi1NewEnv(t, nil)
	env.start()
	target, segs := wi1SeedQueue(t, env, "target-head", []wi1SegmentSpec{
		{State: "accepted"},
		{State: "checking"},
		{State: "passed"},
	})
	const workers = 2
	req := CancelRequest{
		ID:          segs[1].ID,
		Reason:      "concurrent withdraw",
		RequestedBy: "engineer/session-a",
	}
	begin := make(chan struct{})
	var wg sync.WaitGroup
	responses := make([]CancelResponse, workers)
	errs := make([]error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-begin
			responses[i], errs[i] = env.svc.Cancel(context.Background(), req)
		}(i)
	}
	close(begin)
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(wi1TestHang):
		t.Fatal("concurrent Cancel calls did not finish")
	}

	successes := 0
	conflicts := 0
	var successResp CancelResponse
	for i := 0; i < workers; i++ {
		if errs[i] == nil {
			successes++
			successResp = responses[i]
			continue
		}
		conflicts++
		wi1AssertProblem(t, errs[i], apperr.ProblemType(apperr.InvalidState), http.StatusConflict, "segment already voided", "a voided segment cannot be cancelled")
	}
	if successes != 1 || conflicts != workers-1 {
		t.Fatalf("successes=%d conflicts=%d, want 1 and %d", successes, conflicts, workers-1)
	}
	wantVoided := []int64{segs[1].ID, segs[2].ID}
	if !reflect.DeepEqual(successResp.VoidedSegments, wantVoided) {
		t.Errorf("voided_segments = %v, want %v", successResp.VoidedSegments, wantVoided)
	}
	if successResp.NextBase != segs[0].Head {
		t.Errorf("next_base = %q, want %q", successResp.NextBase, segs[0].Head)
	}

	events := wi1Events(t, env, "main")
	if len(events) != 2 {
		t.Fatalf("events = %d, want 2", len(events))
	}
	if successResp.Cursor != events[len(events)-1].ID {
		t.Errorf("response cursor = %d, want %d", successResp.Cursor, events[len(events)-1].ID)
	}
	if ids := wi1OpenSegmentIDs(t, env, "main"); !reflect.DeepEqual(ids, []int64{segs[0].ID}) {
		t.Errorf("open segments = %v, want [%d]", ids, segs[0].ID)
	}
	gotTarget := wi1LoadTarget(t, env, "main")
	if gotTarget.NextBase != segs[0].Head || gotTarget.LastCursor != successResp.Cursor {
		t.Errorf("target next_base/cursor = %q/%d, want %q/%d", gotTarget.NextBase, gotTarget.LastCursor, segs[0].Head, successResp.Cursor)
	}
	if gotTarget.TargetHead != target.TargetHead {
		t.Errorf("target head = %q, want unchanged %q", gotTarget.TargetHead, target.TargetHead)
	}
	for i, id := range wantVoided {
		got, found, err := env.svc.store.segmentByID(env.db, env.repo, id)
		if err != nil || !found {
			t.Fatalf("loading voided segment %d: found=%v err=%v", id, found, err)
		}
		if got.State != "voided" || got.Why != req.Reason || got.Ended == nil || !got.Ended.Equal(env.now()) {
			t.Errorf("segment %d = state %q why %q ended %v", id, got.State, got.Why, got.Ended)
		}
		wantReason := "superseded"
		if i == 0 {
			wantReason = "cancelled"
		}
		if events[i].SegmentID != id || events[i].Reason != wantReason || events[i].NextBase != segs[0].Head {
			t.Errorf("event %d = %+v, want segment %d reason %s next_base %s", i, events[i], id, wantReason, segs[0].Head)
		}
	}
}

// TestCancelNextBaseFallsBackToLastLandedHead checks that cancelling the first segment rolls back to the last landed head, or target head when empty.
func TestCancelNextBaseFallsBackToLastLandedHead(t *testing.T) {
	t.Run("prefers last landed head over stale target head", func(t *testing.T) {
		env := wi1NewEnv(t, nil)
		env.start()
		target, segs := wi1SeedQueue(t, env, "stale-target-head", []wi1SegmentSpec{{State: "accepted"}})
		target.LastLandedHead = "landed-head"
		if err := env.svc.store.updateTarget(env.db, target); err != nil {
			t.Fatalf("seeding last_landed_head: %v", err)
		}
		resp, err := env.svc.Cancel(context.Background(), CancelRequest{
			ID:          segs[0].ID,
			Reason:      "rollback",
			RequestedBy: "ops",
		})
		if err != nil {
			t.Fatalf("Cancel: %v", err)
		}
		if resp.NextBase != "landed-head" {
			t.Errorf("response next_base = %q, want landed-head", resp.NextBase)
		}
		events := wi1Events(t, env, "main")
		if len(events) != 1 || events[0].NextBase != "landed-head" {
			t.Errorf("events = %+v, want next_base landed-head", events)
		}
		if row := wi1LoadTarget(t, env, "main"); row.NextBase != "landed-head" {
			t.Errorf("target next_base = %q, want landed-head", row.NextBase)
		}
	})

	t.Run("falls back to target head when last landed head is empty", func(t *testing.T) {
		env := wi1NewEnv(t, nil)
		env.start()
		target, segs := wi1SeedQueue(t, env, "target-head", []wi1SegmentSpec{{State: "accepted"}})
		target.LastLandedHead = ""
		if err := env.svc.store.updateTarget(env.db, target); err != nil {
			t.Fatalf("clearing last_landed_head: %v", err)
		}
		resp, err := env.svc.Cancel(context.Background(), CancelRequest{
			ID:          segs[0].ID,
			Reason:      "rollback",
			RequestedBy: "ops",
		})
		if err != nil {
			t.Fatalf("Cancel: %v", err)
		}
		if resp.NextBase != "target-head" {
			t.Errorf("response next_base = %q, want target-head", resp.NextBase)
		}
	})
}

// TestCancelProjectIsolation checks two projects with the same target and branch names do not see or cancel each other's segments.
func TestCancelProjectIsolation(t *testing.T) {
	runtimeTestUseSkeletonSeams(t)
	db := newStoreTestDB(t)
	clkA := newWI1TestClock()
	clkB := newWI1TestClock()
	cfgA := wi1TestConfig()
	cfgB := wi1TestConfig()
	svcA := wi1TestNewService(t, db, external.Project{ID: 7, Name: "acme/a", Target: "main"}, cfgA, clkA, nil)
	svcB := wi1TestNewService(t, db, external.Project{ID: 8, Name: "acme/b", Target: "main"}, cfgB, clkB, nil)
	envA := &wi1TestEnv{t: t, db: db, svc: svcA, clk: clkA, repo: svcA.repoKey(), cfg: cfgA}
	envB := &wi1TestEnv{t: t, db: db, svc: svcB, clk: clkB, repo: svcB.repoKey(), cfg: cfgB}
	envA.start()
	envB.start()

	_, segsA := wi1SeedQueue(t, envA, "head-a", []wi1SegmentSpec{{State: "accepted"}})
	beforeB, segsB := wi1SeedQueue(t, envB, "head-b", []wi1SegmentSpec{{State: "accepted"}})
	segA := segsA[0]
	segB := segsB[0]

	resp, err := svcA.Cancel(context.Background(), CancelRequest{
		ID:          segA.ID,
		Reason:      "cancel A",
		RequestedBy: "ops",
	})
	if err != nil {
		t.Fatalf("Cancel A: %v", err)
	}
	if !reflect.DeepEqual(resp.VoidedSegments, []int64{segA.ID}) || resp.NextBase != "head-a" {
		t.Errorf("Cancel A response = %+v", resp)
	}
	gotA, found, err := svcA.store.segmentByID(db, envA.repo, segA.ID)
	if err != nil || !found || gotA.State != "voided" {
		t.Errorf("segment A = %+v found=%v err=%v, want voided", gotA, found, err)
	}
	gotB, found, err := svcB.store.segmentByID(db, envB.repo, segB.ID)
	if err != nil || !found {
		t.Fatalf("loading segment B: found=%v err=%v", found, err)
	}
	wi1AssertSegmentUnchanged(t, gotB, segB)
	wi1AssertTargetUnchanged(t, wi1LoadTarget(t, envB, "main"), beforeB)
	if events := wi1Events(t, envB, "main"); len(events) != 0 {
		t.Errorf("project B events = %+v, want none", events)
	}
	if actions := wi1Actions(t, envB, "main"); len(actions) != 0 {
		t.Errorf("project B actions = %+v, want none", actions)
	}
	if events := wi1Events(t, envA, "main"); len(events) != 1 || events[0].SegmentID != segA.ID {
		t.Errorf("project A events = %+v, want one for segment %d", events, segA.ID)
	}

	crossResp, err := svcB.Cancel(context.Background(), CancelRequest{
		ID:          segA.ID,
		Reason:      "cross project",
		RequestedBy: "ops",
	})
	if err == nil {
		t.Fatalf("Cancel of project A segment through project B succeeded with %+v", crossResp)
	}
	wi1AssertProblem(t, err, apperr.ProblemType(apperr.NotFound), http.StatusNotFound, "segment not found", "")
	if gotA, found, err = svcA.store.segmentByID(db, envA.repo, segA.ID); err != nil || !found || gotA.State != "voided" {
		t.Errorf("segment A after cross-project cancel = %+v found=%v err=%v", gotA, found, err)
	}
	gotB, found, err = svcB.store.segmentByID(db, envB.repo, segB.ID)
	if err != nil || !found {
		t.Fatalf("loading segment B after cross-project cancel: found=%v err=%v", found, err)
	}
	wi1AssertSegmentUnchanged(t, gotB, segB)
}

// TestCancelContextEndedReturnsBase500 checks that a canceled or expired context returns the base 500 problem.
func TestCancelContextEndedReturnsBase500(t *testing.T) {
	cases := []struct {
		name string
		ctx  func() (context.Context, context.CancelFunc)
	}{
		{
			name: "canceled",
			ctx: func() (context.Context, context.CancelFunc) {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				return ctx, cancel
			},
		},
		{
			name: "deadline exceeded",
			ctx: func() (context.Context, context.CancelFunc) {
				ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
				return ctx, cancel
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := wi1NewEnv(t, nil)
			env.start()
			_, segs := wi1SeedQueue(t, env, "target-head", []wi1SegmentSpec{{State: "checking"}})
			ctx, cancel := tc.ctx()
			defer cancel()
			_, err := env.svc.Cancel(ctx, CancelRequest{ID: segs[0].ID, RequestedBy: "engineer/session-a"})
			if err == nil {
				t.Fatal("Cancel with an ended context succeeded")
			}
			code, status, ext := wi1ProblemCode(t, err)
			if code != apperr.ProblemType(apperr.Internal) || status != http.StatusInternalServerError {
				t.Errorf("problem = %q/%d, want base 500", code, status)
			}
			if len(ext) != 0 {
				t.Errorf("base 500 problem extensions = %v, want none", ext)
			}
		})
	}
}

// TestCancelProblemFromErrorMapping checks Cancel error mapping and logging preserve the base cancel contract.
func TestCancelProblemFromErrorMapping(t *testing.T) {
	t.Run("problem passthrough", func(t *testing.T) {
		capture := &runtimeErrorsTestHandler{}
		svc := &Service{logger: slog.New(capture)}
		original := newConflictProblem("conflict title", "conflict detail", nil)
		cases := map[string]error{
			"direct":  original,
			"wrapped": errors.Join(errors.New("outer"), original),
		}
		for name, err := range cases {
			t.Run(name, func(t *testing.T) {
				got := cancelProblemFromError(svc, err)
				if got != original {
					t.Errorf("cancelProblemFromError() = %+v, want original problem %+v", got, original)
				}
				if records := capture.snapshot(); len(records) != 0 {
					t.Errorf("logged %+v, want no log for problem passthrough", records)
				}
			})
		}
	})

	t.Run("context", func(t *testing.T) {
		cases := []struct {
			name      string
			err       error
			wantLevel slog.Level
			wantMsg   string
		}{
			{name: "canceled", err: context.Canceled, wantLevel: slog.LevelInfo, wantMsg: "train request canceled by caller"},
			{name: "deadline exceeded", err: context.DeadlineExceeded, wantLevel: slog.LevelError, wantMsg: "train request context ended"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				capture := &runtimeErrorsTestHandler{}
				svc := &Service{logger: slog.New(capture)}
				got := cancelProblemFromError(svc, tc.err)
				runtimeErrorsTestRequireBaseProblem(t, got)
				records := capture.snapshot()
				if len(records) != 1 || records[0].level != tc.wantLevel || records[0].msg != tc.wantMsg ||
					!runtimeErrorsTestErrorAttr(records[0].attrs, tc.err) {
					t.Errorf("context log = %+v, want %s %q", records, tc.wantLevel, tc.wantMsg)
				}
				if len(records) == 1 {
					if _, ok := records[0].attrs["action"]; ok {
						t.Errorf("context log has action attribute: %+v", records[0])
					}
				}
			})
		}
	})

	t.Run("actor stopped uses store logging", func(t *testing.T) {
		capture := &runtimeErrorsTestHandler{}
		svc := &Service{logger: slog.New(capture)}
		got := cancelProblemFromError(svc, errActorStopped)
		runtimeErrorsTestRequireBaseProblem(t, got)
		records := capture.snapshot()
		if len(records) != 1 || records[0].level != slog.LevelError || records[0].msg != "train storage error" ||
			records[0].attrs["action"] != "cancelling segment" || !runtimeErrorsTestErrorAttr(records[0].attrs, errActorStopped) {
			t.Errorf("actor stopped log = %+v, want storage error action cancelling segment", records)
		}
	})

	t.Run("store error", func(t *testing.T) {
		capture := &runtimeErrorsTestHandler{}
		svc := &Service{logger: slog.New(capture)}
		sentinel := errors.New("disk full")
		got := cancelProblemFromError(svc, sentinel)
		runtimeErrorsTestRequireBaseProblem(t, got)
		records := capture.snapshot()
		if len(records) != 1 || records[0].level != slog.LevelError || records[0].msg != "train storage error" ||
			records[0].attrs["action"] != "cancelling segment" || !runtimeErrorsTestErrorAttr(records[0].attrs, sentinel) {
			t.Errorf("store log = %+v, want storage error action cancelling segment", records)
		}
	})
}
