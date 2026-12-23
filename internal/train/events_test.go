package train

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
)

const eventsTestHangTimeout = 5 * time.Second

type eventsTestTimer struct {
	at time.Time
	ch chan time.Time
}

type eventsTestClock struct {
	mu      sync.Mutex
	now     time.Time
	afterCh chan time.Duration
	timers  []*eventsTestTimer
}

func newEventsTestClock() *eventsTestClock {
	return &eventsTestClock{now: storeTestBaseTime, afterCh: make(chan time.Duration, 16)}
}

func (c *eventsTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *eventsTestClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	c.mu.Lock()
	if d <= 0 {
		ch <- c.now
	} else {
		c.timers = append(c.timers, &eventsTestTimer{at: c.now.Add(d), ch: ch})
	}
	c.mu.Unlock()
	select {
	case c.afterCh <- d:
	default:
	}
	return ch
}

func (c *eventsTestClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	now := c.now
	var fire []chan time.Time
	kept := c.timers[:0]
	for _, timer := range c.timers {
		if !timer.at.After(now) {
			fire = append(fire, timer.ch)
			continue
		}
		kept = append(kept, timer)
	}
	c.timers = kept
	c.mu.Unlock()
	for _, ch := range fire {
		select {
		case ch <- now:
		default:
		}
	}
}

func (c *eventsTestClock) waitForAfter(t *testing.T) time.Duration {
	t.Helper()
	select {
	case d := <-c.afterCh:
		return d
	case <-time.After(eventsTestHangTimeout):
		t.Fatal("timed out waiting for clock.After")
		return 0
	}
}

type eventsTestEnv struct {
	svc   *Service
	db    *gorm.DB
	clk   *eventsTestClock
	actor *targetActor
	repo  string
	now   time.Time
}

type eventsTestResult struct {
	resp EventsPage
	err  error
}

type eventsTestDeadlineContext struct {
	context.Context
	done chan struct{}
	err  error
}

func newEventsTestDeadlineContext(parent context.Context) *eventsTestDeadlineContext {
	return &eventsTestDeadlineContext{Context: parent, done: make(chan struct{})}
}

func (c *eventsTestDeadlineContext) Done() <-chan struct{} { return c.done }

func (c *eventsTestDeadlineContext) Err() error {
	select {
	case <-c.done:
		return c.err
	default:
		return nil
	}
}

func (c *eventsTestDeadlineContext) expire(err error) {
	c.err = err
	close(c.done)
}

func eventsTestParts(configure func(*Config, *engineTestGitHub)) (Config, *engineTestGitHub) {
	cfg := actorTestValidConfig()
	cfg.AllowedTargets = []string{"main", "integ/*"}
	gh := newEngineTestGitHub(map[string]string{"main": "head-main"})
	if configure != nil {
		configure(&cfg, gh)
	}
	return cfg, gh
}

func eventsTestNewService(t *testing.T, db *gorm.DB, project external.Project, cfg Config, gh *engineTestGitHub, clk *eventsTestClock) *Service {
	t.Helper()
	runtimeTestUseSkeletonSeams(t)
	if gh == nil {
		gh = newEngineTestGitHub(map[string]string{"main": "head-main"})
	}
	if clk == nil {
		clk = newEventsTestClock()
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
		ctx, cancel := context.WithTimeout(context.Background(), eventsTestHangTimeout)
		defer cancel()
		_ = svc.Stop(ctx)
	})
	return svc
}

func eventsTestBuildEnv(t *testing.T, db *gorm.DB, project external.Project, cfg Config, gh *engineTestGitHub, clk *eventsTestClock) *eventsTestEnv {
	t.Helper()
	if gh == nil {
		gh = newEngineTestGitHub(map[string]string{"main": "head-main"})
	}
	if clk == nil {
		clk = newEventsTestClock()
	}
	svc := eventsTestNewService(t, db, project, cfg, gh, clk)
	actor, perr := svc.actorFor(context.Background(), "main", targetAutoRegister)
	if perr != nil {
		t.Fatalf("registering main target: %+v", perr)
	}
	return &eventsTestEnv{svc: svc, db: db, clk: clk, actor: actor, repo: svc.repoKey(), now: clk.Now()}
}

func newEventsTestEnvOnDB(t *testing.T, db *gorm.DB, configure func(*Config, *engineTestGitHub)) *eventsTestEnv {
	t.Helper()
	cfg, gh := eventsTestParts(configure)
	return eventsTestBuildEnv(t, db, actorTestProject(7, "acme/app"), cfg, gh, nil)
}

func newEventsTestEnv(t *testing.T, configure func(*Config, *engineTestGitHub)) *eventsTestEnv {
	t.Helper()
	return newEventsTestEnvOnDB(t, newStoreTestDB(t), configure)
}

func eventsTestDraft(at time.Time, reason string) EventDraft {
	return EventDraft{
		Type: "target_paused",
		At:   at,
		Payload: TargetPausedPayload{
			Target:        "main",
			SchemaVersion: 1,
			Since:         at,
			Reason:        reason,
			RequestedBy:   "tester",
		},
	}
}

func eventsTestSeed(t *testing.T, env *eventsTestEnv, count int) []Event {
	t.Helper()
	drafts := make([]EventDraft, count)
	for i := range drafts {
		at := env.now.Add(time.Duration(i) * time.Second)
		drafts[i] = eventsTestDraft(at, fmt.Sprintf("pause-%d", i+1))
	}
	events, _ := storeTestAppend(t, env.db, env.svc.store, env.repo, "main", drafts...)
	return events
}

func eventsTestCommit(t *testing.T, env *eventsTestEnv, drafts ...EventDraft) []Event {
	t.Helper()
	result, err := env.actor.commit(context.Background(), func(_ *gorm.DB, b *eventBatch) error {
		for _, draft := range drafts {
			b.Add(draft)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("committing events: %v", err)
	}
	return result.Events
}

func eventsTestWaitResult(t *testing.T, ch <-chan eventsTestResult) eventsTestResult {
	t.Helper()
	select {
	case result := <-ch:
		return result
	case <-time.After(eventsTestHangTimeout):
		t.Fatal("timed out waiting for Events result")
		return eventsTestResult{}
	}
}

func eventsTestIDs(events []Event) []int64 {
	ids := make([]int64, len(events))
	for i, event := range events {
		ids[i] = event.ID
	}
	return ids
}

func eventsTestProblem(t *testing.T, err error) (string, int, apperr.Extensions) {
	t.Helper()
	if err == nil {
		t.Fatal("error = nil, want *apperr.Error")
	}
	var perr *apperr.Error
	if !errors.As(err, &perr) || perr == nil {
		t.Fatalf("error %v (%T) is not *apperr.Error", err, err)
	}
	wire := apperr.Problem(perr)
	return wire.Type, wire.Status, perr.Extensions
}

func eventsTestRequireBaseProblem(t *testing.T, err error) *apperr.Error {
	t.Helper()
	if err == nil {
		t.Fatal("error = nil, want base internal server problem")
	}
	var perr *apperr.Error
	if !errors.As(err, &perr) || perr == nil {
		t.Fatalf("error %v (%T) is not *apperr.Error", err, err)
	}
	wire := apperr.Problem(perr)
	if perr.Code != apperr.Internal ||
		wire.Status != http.StatusInternalServerError ||
		wire.Type != "urn:devflow:internal" ||
		perr.Title != http.StatusText(http.StatusInternalServerError) ||
		wire.Title != http.StatusText(http.StatusInternalServerError) ||
		perr.Detail != "internal server error" ||
		perr.Extensions != nil || perr.Headers != nil {
		t.Errorf("problem = %+v (problem %+v), want base internal server problem", perr, wire)
	}
	return perr
}

func eventsTestRequireLog(t *testing.T, capture *runtimeErrorsTestHandler, wantLevel slog.Level, wantMsg, wantErrSubstr string) {
	t.Helper()
	records := capture.snapshot()
	if len(records) != 1 {
		t.Fatalf("logged %d records, want 1: %+v", len(records), records)
	}
	record := records[0]
	if record.level != wantLevel || record.msg != wantMsg {
		t.Errorf("log = %s %q, want %s %q", record.level, record.msg, wantLevel, wantMsg)
	}
	errValue, ok := record.attrs["error"].(error)
	if !ok || errValue == nil || !strings.Contains(errValue.Error(), wantErrSubstr) {
		t.Errorf("log error attribute = %v, want substring %q", record.attrs["error"], wantErrSubstr)
	}
}

func eventsTestDeleteEventsThrough(t *testing.T, db *gorm.DB, st *store, repo, target string, maxID int64) {
	t.Helper()
	if err := st.deleteEventsThrough(db, repo, target, maxID); err != nil {
		t.Fatalf("deleting events through %d for %s: %v", maxID, target, err)
	}
}

func eventsTestDeleteEventsForTarget(t *testing.T, db *gorm.DB, st *store, repo, target string) {
	t.Helper()
	if err := st.deleteEventsForTarget(db, repo, target); err != nil {
		t.Fatalf("deleting events for %s: %v", target, err)
	}
}

// TestEventsEmptyPageAndOmittedSince checks that an empty page keeps the
// requested cursor and omitted since starts at the latest cursor.
func TestEventsEmptyPageAndOmittedSince(t *testing.T) {
	env := newEventsTestEnv(t, nil)
	seeded := eventsTestSeed(t, env, 3)
	latest := seeded[len(seeded)-1].ID

	resp, err := env.svc.ReadEvents(context.Background(), EventsQuery{
		Target: "main",
		Since:  readEventsInt64Ptr(latest),
	})
	if err != nil {
		t.Fatalf("ReadEvents at latest cursor: %v", err)
	}
	if resp.Events == nil || len(resp.Events) != 0 {
		t.Errorf("events = %#v, want non-nil empty slice", resp.Events)
	}
	if resp.NextCursor != latest || resp.HasMore {
		t.Errorf("next_cursor=%d has_more=%v, want %d false", resp.NextCursor, resp.HasMore, latest)
	}

	resp, err = env.svc.ReadEvents(context.Background(), EventsQuery{Target: "main"})
	if err != nil {
		t.Fatalf("ReadEvents with omitted since: %v", err)
	}
	if len(resp.Events) != 0 || resp.NextCursor != latest || resp.HasMore {
		t.Errorf("omitted since = %+v, want empty at latest %d", resp, latest)
	}

	resp, err = env.svc.ReadEvents(context.Background(), EventsQuery{Target: "main", Since: readEventsInt64Ptr(0)})
	if err != nil {
		t.Fatalf("ReadEvents from zero: %v", err)
	}
	if got, want := eventsTestIDs(resp.Events), eventsTestIDs(seeded); !slices.Equal(got, want) {
		t.Errorf("events ids = %v, want %v", got, want)
	}
	if resp.NextCursor != latest || resp.HasMore {
		t.Errorf("next_cursor=%d has_more=%v, want %d false", resp.NextCursor, resp.HasMore, latest)
	}
}

// TestEventsPaginationUntilAndHasMore checks limit, until and has_more handling
// across pages, including the default limit.
func TestEventsPaginationUntilAndHasMore(t *testing.T) {
	t.Run("limit until and has_more", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		seeded := eventsTestSeed(t, env, 5)
		e1, e2, e3, e4, e5 := seeded[0].ID, seeded[1].ID, seeded[2].ID, seeded[3].ID, seeded[4].ID
		ids := func(values ...int64) []int64 { return values }

		cases := []struct {
			name        string
			since       int64
			limit       int
			until       *int64
			wantIDs     []int64
			wantNext    int64
			wantHasMore bool
		}{
			{"limit stops page", 0, 2, nil, ids(e1, e2), e2, true},
			{"until excludes later events", e2, 2, readEventsInt64Ptr(e4), ids(e3, e4), e4, false},
			{"until reached with empty page", e4, 2, readEventsInt64Ptr(e4), nil, e4, false},
			{"until caps single event", e2, 10, readEventsInt64Ptr(e3), ids(e3), e3, false},
			{"continuation completes window", e2, 10, readEventsInt64Ptr(e5), ids(e3, e4, e5), e5, false},
			{"last event", e5, 10, nil, nil, e5, false},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				resp, err := env.svc.ReadEvents(context.Background(), EventsQuery{
					Target: "main",
					Since:  readEventsInt64Ptr(tc.since),
					Limit:  tc.limit,
					Until:  tc.until,
				})
				if err != nil {
					t.Fatalf("ReadEvents: %v", err)
				}
				if got := eventsTestIDs(resp.Events); !slices.Equal(got, tc.wantIDs) {
					t.Errorf("event ids = %v, want %v", got, tc.wantIDs)
				}
				if resp.NextCursor != tc.wantNext || resp.HasMore != tc.wantHasMore {
					t.Errorf("next_cursor=%d has_more=%v, want %d %v", resp.NextCursor, resp.HasMore, tc.wantNext, tc.wantHasMore)
				}
			})
		}
	})

	t.Run("default limit", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		seeded := eventsTestSeed(t, env, eventsDefaultLimit+1)

		resp, err := env.svc.ReadEvents(context.Background(), EventsQuery{Target: "main", Since: readEventsInt64Ptr(0)})
		if err != nil {
			t.Fatalf("ReadEvents default limit: %v", err)
		}
		if len(resp.Events) != eventsDefaultLimit {
			t.Fatalf("event count = %d, want %d", len(resp.Events), eventsDefaultLimit)
		}
		if resp.NextCursor != seeded[eventsDefaultLimit-1].ID || !resp.HasMore {
			t.Errorf("first page next_cursor=%d has_more=%v", resp.NextCursor, resp.HasMore)
		}
		if resp.Events[0].ID != seeded[0].ID || resp.Events[199].ID != seeded[199].ID {
			t.Errorf("first page endpoints = %d..%d", resp.Events[0].ID, resp.Events[199].ID)
		}

		next, err := env.svc.ReadEvents(context.Background(), EventsQuery{
			Target: "main",
			Since:  readEventsInt64Ptr(resp.NextCursor),
		})
		if err != nil {
			t.Fatalf("ReadEvents continuation: %v", err)
		}
		if len(next.Events) != 1 || next.Events[0].ID != seeded[200].ID || next.NextCursor != seeded[200].ID || next.HasMore {
			t.Errorf("continuation = %+v, want final event %d", next, seeded[200].ID)
		}
	})
}

// TestEventsPageByteBudget checks that pages stop before the 512 KiB budget
// while returning at least one event.
func TestEventsPageByteBudget(t *testing.T) {
	env := newEventsTestEnv(t, nil)
	big := strings.Repeat("x", 230000)
	drafts := make([]EventDraft, 3)
	for i := range drafts {
		drafts[i] = EventDraft{
			Type: "segment_failed",
			At:   env.now.Add(time.Duration(i) * time.Second),
			Payload: SegmentFailedPayload{
				Target:        "main",
				SchemaVersion: 1,
				SegmentID:     int64(i + 1),
				RunIDs:        []int64{int64(900 + i)},
				Failure: FailureEvidence{
					Checks:        []FailureCheck{},
					DiffFiles:     []string{big},
					DiffFileCount: 1,
					Attempts:      1,
				},
			},
		}
	}
	seeded, _ := storeTestAppend(t, env.db, env.svc.store, env.repo, "main", drafts...)

	resp, err := env.svc.ReadEvents(context.Background(), EventsQuery{Target: "main", Since: readEventsInt64Ptr(0)})
	if err != nil {
		t.Fatalf("ReadEvents with large events: %v", err)
	}
	if len(resp.Events) != 2 {
		t.Fatalf("returned %d events, want 2 within the page budget", len(resp.Events))
	}
	if resp.Events[0].ID != seeded[0].ID || resp.Events[1].ID != seeded[1].ID {
		t.Errorf("returned ids = %v", eventsTestIDs(resp.Events))
	}
	if resp.NextCursor != seeded[1].ID || !resp.HasMore {
		t.Errorf("next_cursor=%d has_more=%v, want %d true", resp.NextCursor, resp.HasMore, seeded[1].ID)
	}
	first, err := json.Marshal(resp.Events[0])
	if err != nil {
		t.Fatalf("encoding first event: %v", err)
	}
	second, err := json.Marshal(resp.Events[1])
	if err != nil {
		t.Fatalf("encoding second event: %v", err)
	}
	used := len(first) + 1 + len(second)
	if used > eventsPageBudget {
		t.Errorf("page used %d bytes, exceeds budget %d", used, eventsPageBudget)
	}
	nextEvents, err := env.svc.store.eventsAfter(env.db, env.repo, "main", resp.NextCursor, 0, 1)
	if err != nil || len(nextEvents) != 1 {
		t.Fatalf("loading next event: len=%d err=%v", len(nextEvents), err)
	}
	nextRaw, err := json.Marshal(nextEvents[0])
	if err != nil {
		t.Fatalf("encoding next event: %v", err)
	}
	if used+1+len(nextRaw) <= eventsPageBudget {
		t.Errorf("page with next event would be %d bytes, want over budget %d", used+1+len(nextRaw), eventsPageBudget)
	}

	limited, err := env.svc.ReadEvents(context.Background(), EventsQuery{
		Target: "main",
		Since:  readEventsInt64Ptr(0),
		Limit:  1,
	})
	if err != nil {
		t.Fatalf("ReadEvents with limit 1: %v", err)
	}
	if len(limited.Events) != 1 || limited.NextCursor != seeded[0].ID || !limited.HasMore {
		t.Errorf("limit 1 = %+v, want first event and has_more", limited)
	}
}

func TestPageBudget(t *testing.T) {
	t.Run("first event allowed over budget", func(t *testing.T) {
		budget := pageBudget{limit: 8}
		if !budget.tryAppend(10) {
			t.Fatal("first oversized event was rejected")
		}
		if budget.used != 10 || budget.count != 1 {
			t.Errorf("used=%d count=%d, want 10 1", budget.used, budget.count)
		}
		if budget.tryAppend(1) {
			t.Fatal("event after oversized first event was admitted")
		}
		if budget.used != 10 || budget.count != 1 {
			t.Errorf("rejected append changed used=%d count=%d, want 10 1", budget.used, budget.count)
		}
	})

	t.Run("separator accounting at boundary", func(t *testing.T) {
		budget := pageBudget{limit: 10}
		if !budget.tryAppend(5) {
			t.Fatal("first event rejected")
		}
		if budget.tryAppend(5) {
			t.Fatal("5+1+5 exceeded budget but was admitted")
		}
		if !budget.tryAppend(4) {
			t.Fatal("5+1+4 fits budget but was rejected")
		}
		if budget.used != 10 || budget.count != 2 {
			t.Errorf("used=%d count=%d, want 10 2", budget.used, budget.count)
		}
		if budget.tryAppend(0) {
			t.Fatal("separator-only append over budget was admitted")
		}
	})

	t.Run("cumulative separators", func(t *testing.T) {
		budget := pageBudget{limit: 10}
		for i := 0; i < 3; i++ {
			if !budget.tryAppend(2) {
				t.Fatalf("event %d rejected", i+1)
			}
		}
		if budget.used != 8 {
			t.Fatalf("used=%d, want 8", budget.used)
		}
		if budget.tryAppend(2) {
			t.Fatal("event exceeding cumulative budget was admitted")
		}
		if !budget.tryAppend(1) {
			t.Fatal("event fitting cumulative budget was rejected")
		}
		if budget.used != 10 || budget.count != 4 {
			t.Errorf("used=%d count=%d, want 10 4", budget.used, budget.count)
		}
	})
}
