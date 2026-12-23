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
	"strconv"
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
	resp EventsResponse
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

	resp, err := env.svc.Events(context.Background(), EventsRequest{
		Target: "main",
		Since:  strconv.FormatInt(latest, 10),
	})
	if err != nil {
		t.Fatalf("Events at latest cursor: %v", err)
	}
	if resp.Events == nil || len(resp.Events) != 0 {
		t.Errorf("events = %#v, want non-nil empty slice", resp.Events)
	}
	if resp.NextCursor != latest || resp.HasMore {
		t.Errorf("next_cursor=%d has_more=%v, want %d false", resp.NextCursor, resp.HasMore, latest)
	}
	raw, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("encoding response: %v", err)
	}
	if !strings.Contains(string(raw), `"events":[]`) {
		t.Errorf("response JSON = %s, want empty events array", raw)
	}

	resp, err = env.svc.Events(context.Background(), EventsRequest{Target: "main"})
	if err != nil {
		t.Fatalf("Events with omitted since: %v", err)
	}
	if len(resp.Events) != 0 || resp.NextCursor != latest || resp.HasMore {
		t.Errorf("omitted since = %+v, want empty at latest %d", resp, latest)
	}

	resp, err = env.svc.Events(context.Background(), EventsRequest{Target: "main", Since: "0"})
	if err != nil {
		t.Fatalf("Events from zero: %v", err)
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
			until       string
			wantIDs     []int64
			wantNext    int64
			wantHasMore bool
		}{
			{"limit stops page", 0, 2, "", ids(e1, e2), e2, true},
			{"until excludes later events", e2, 2, strconv.FormatInt(e4, 10), ids(e3, e4), e4, false},
			{"until reached with empty page", e4, 2, strconv.FormatInt(e4, 10), nil, e4, false},
			{"until caps single event", e2, 10, strconv.FormatInt(e3, 10), ids(e3), e3, false},
			{"continuation completes window", e2, 10, strconv.FormatInt(e5, 10), ids(e3, e4, e5), e5, false},
			{"last event", e5, 10, "", nil, e5, false},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				resp, err := env.svc.Events(context.Background(), EventsRequest{
					Target: "main",
					Since:  strconv.FormatInt(tc.since, 10),
					Limit:  strconv.Itoa(tc.limit),
					Until:  tc.until,
				})
				if err != nil {
					t.Fatalf("Events: %v", err)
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

		resp, err := env.svc.Events(context.Background(), EventsRequest{Target: "main", Since: "0"})
		if err != nil {
			t.Fatalf("Events default limit: %v", err)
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

		next, err := env.svc.Events(context.Background(), EventsRequest{
			Target: "main",
			Since:  strconv.FormatInt(resp.NextCursor, 10),
		})
		if err != nil {
			t.Fatalf("Events continuation: %v", err)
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

	resp, err := env.svc.Events(context.Background(), EventsRequest{Target: "main", Since: "0"})
	if err != nil {
		t.Fatalf("Events with large events: %v", err)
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

	limited, err := env.svc.Events(context.Background(), EventsRequest{
		Target: "main",
		Since:  "0",
		Limit:  "1",
	})
	if err != nil {
		t.Fatalf("Events with limit 1: %v", err)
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

// TestEventsParameterValidation checks that invalid wait, limit, until and
// since values are rejected with invalid-argument.
func TestEventsParameterValidation(t *testing.T) {
	env := newEventsTestEnv(t, nil)
	seeded := eventsTestSeed(t, env, 2)
	latest := seeded[len(seeded)-1].ID

	invalidCases := []struct {
		name  string
		req   EventsRequest
		check func(t *testing.T, ext map[string]any)
	}{
		{"negative since", EventsRequest{Target: "main", Since: "-1"}, func(t *testing.T, ext map[string]any) {
			if ext["latest_cursor"] != latest {
				t.Errorf("latest_cursor ext = %v, want %d", ext["latest_cursor"], latest)
			}
		}},
		{"since above latest", EventsRequest{Target: "main", Since: strconv.FormatInt(latest+1, 10)}, func(t *testing.T, ext map[string]any) {
			if ext["latest_cursor"] != latest {
				t.Errorf("latest_cursor ext = %v, want %d", ext["latest_cursor"], latest)
			}
		}},
		{"malformed since", EventsRequest{Target: "main", Since: "abc"}, func(t *testing.T, ext map[string]any) {
			if ext["latest_cursor"] != latest {
				t.Errorf("latest_cursor ext = %v, want %d", ext["latest_cursor"], latest)
			}
		}},
		{"negative wait", EventsRequest{Target: "main", Wait: "-1"}, nil},
		{"wait above maximum", EventsRequest{Target: "main", Wait: "31"}, nil},
		{"malformed wait", EventsRequest{Target: "main", Wait: "abc"}, nil},
		{"zero limit", EventsRequest{Target: "main", Since: "0", Limit: "0"}, nil},
		{"limit above maximum", EventsRequest{Target: "main", Since: "0", Limit: "1001"}, nil},
		{"malformed limit", EventsRequest{Target: "main", Since: "0", Limit: "abc"}, nil},
		{"negative until", EventsRequest{Target: "main", Until: "-1"}, nil},
		{"malformed until", EventsRequest{Target: "main", Until: "abc"}, nil},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := env.svc.Events(context.Background(), tc.req)
			code, status, ext := eventsTestProblem(t, err)
			if code != "urn:devflow:invalid-argument" || status != 400 {
				t.Fatalf("error = %s status %d, want invalid-argument 400", code, status)
			}
			if tc.check != nil {
				tc.check(t, map[string]any(ext))
			}
		})
	}

	validCases := []EventsRequest{
		{Target: "main", Since: "0", Limit: "1"},
		{Target: "main", Since: "0", Limit: "1000"},
		{Target: "main", Since: "0", Wait: "0"},
		{Target: "main", Since: "0", Wait: "30"},
		{Target: "main", Since: "0", Until: strconv.FormatInt(latest, 10)},
	}
	for _, req := range validCases {
		resp, err := env.svc.Events(context.Background(), req)
		if err != nil {
			t.Errorf("Events(%+v) error = %v, want nil", req, err)
			continue
		}
		if req.Limit == "1" && (len(resp.Events) != 1 || !resp.HasMore) {
			t.Errorf("limit 1 = %+v, want one event and has_more", resp)
		}
	}
}

// TestEventsTargetValidation checks that events require an allowed, registered
// and valid target.
func TestEventsTargetValidation(t *testing.T) {
	env := newEventsTestEnv(t, nil)

	_, err := env.svc.Events(context.Background(), EventsRequest{Target: "dev"})
	code, status, ext := eventsTestProblem(t, err)
	if code != "urn:devflow:invalid-argument" || status != 400 {
		t.Fatalf("disallowed target error = %s status %d, want invalid-argument 400", code, status)
	}
	if ext["target"] != "dev" {
		t.Errorf("target ext = %v, want dev", ext["target"])
	}
	allowed, ok := ext["allowed_targets"].([]string)
	if !ok || !slices.Equal(allowed, []string{"main", "integ/*"}) {
		t.Errorf("allowed_targets ext = %#v", ext["allowed_targets"])
	}

	_, err = env.svc.Events(context.Background(), EventsRequest{Target: "integ/unregistered"})
	code, status, _ = eventsTestProblem(t, err)
	if code != "urn:devflow:not-found" || status != 404 {
		t.Errorf("unregistered target error = %s status %d, want not-found 404", code, status)
	}

	row, found, err := env.svc.store.targetByKey(env.db, env.repo, "main")
	if err != nil || !found {
		t.Fatalf("loading target row: found=%v err=%v", found, err)
	}
	invalidAt := env.now
	row.InvalidAt = &invalidAt
	row.Updated = env.now
	if updateErr := env.svc.store.updateTarget(env.db, row); updateErr != nil {
		t.Fatalf("marking target invalid: %v", updateErr)
	}
	_, err = env.svc.Events(context.Background(), EventsRequest{Target: "main"})
	code, status, _ = eventsTestProblem(t, err)
	if code != "urn:devflow:not-found" || status != 404 {
		t.Errorf("invalid target error = %s status %d, want not-found 404", code, status)
	}
}

// TestEventsCursorExpired checks cursor-expired responses for trimmed and fully
// deleted event history.
func TestEventsCursorExpired(t *testing.T) {
	env := newEventsTestEnv(t, nil)
	seeded := eventsTestSeed(t, env, 4)
	e3, e4 := seeded[2].ID, seeded[3].ID
	latest := e4
	oldestSupported := seeded[1].ID
	eventsTestDeleteEventsThrough(t, env.db, env.svc.store, env.repo, "main", seeded[1].ID)

	expiredCases := []int64{0, oldestSupported - 1}
	for _, since := range expiredCases {
		_, err := env.svc.Events(context.Background(), EventsRequest{
			Target: "main",
			Since:  strconv.FormatInt(since, 10),
		})
		code, status, ext := eventsTestProblem(t, err)
		if code != "urn:devflow:cursor-expired" || status != 410 {
			t.Fatalf("since %d error = %s status %d, want cursor-expired 410", since, code, status)
		}
		if ext["oldest_supported_cursor"] != oldestSupported || ext["latest_cursor"] != latest {
			t.Errorf("since %d extensions = %v, want oldest %d latest %d", since, ext, oldestSupported, latest)
		}
	}

	boundary, err := env.svc.Events(context.Background(), EventsRequest{
		Target: "main",
		Since:  strconv.FormatInt(oldestSupported, 10),
	})
	if err != nil {
		t.Fatalf("Events at oldest supported cursor: %v", err)
	}
	if got, want := eventsTestIDs(boundary.Events), []int64{e3, e4}; !slices.Equal(got, want) {
		t.Errorf("boundary ids = %v, want %v", got, want)
	}
	if boundary.NextCursor != latest || boundary.HasMore {
		t.Errorf("boundary next_cursor=%d has_more=%v", boundary.NextCursor, boundary.HasMore)
	}

	current, err := env.svc.Events(context.Background(), EventsRequest{
		Target: "main",
		Since:  strconv.FormatInt(latest, 10),
	})
	if err != nil {
		t.Fatalf("Events at current cursor: %v", err)
	}
	if len(current.Events) != 0 || current.NextCursor != latest || current.HasMore {
		t.Errorf("current cursor response = %+v, want empty at %d", current, latest)
	}

	eventsTestDeleteEventsForTarget(t, env.db, env.svc.store, env.repo, "main")
	_, err = env.svc.Events(context.Background(), EventsRequest{
		Target: "main",
		Since:  strconv.FormatInt(latest-1, 10),
	})
	code, status, ext := eventsTestProblem(t, err)
	if code != "urn:devflow:cursor-expired" || status != 410 {
		t.Fatalf("no retained events error = %s status %d, want cursor-expired 410", code, status)
	}
	if ext["oldest_supported_cursor"] != latest || ext["latest_cursor"] != latest {
		t.Errorf("no retained extensions = %v, want both %d", ext, latest)
	}
	empty, err := env.svc.Events(context.Background(), EventsRequest{
		Target: "main",
		Since:  strconv.FormatInt(latest, 10),
	})
	if err != nil {
		t.Fatalf("Events after all events removed: %v", err)
	}
	if len(empty.Events) != 0 || empty.NextCursor != latest || empty.HasMore {
		t.Errorf("empty retained response = %+v, want empty at %d", empty, latest)
	}
}

// TestEventsWaitWakesOnCommit checks that a long poll wakes when events commit
// and does not lose a wakeup that races the initial read.
func TestEventsWaitWakesOnCommit(t *testing.T) {
	t.Run("wakes on commit", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		ctx, cancel := context.WithTimeout(context.Background(), eventsTestHangTimeout)
		defer cancel()
		ch := make(chan eventsTestResult, 1)
		go func() {
			resp, err := env.svc.Events(ctx, EventsRequest{Target: "main", Wait: "30"})
			ch <- eventsTestResult{resp: resp, err: err}
		}()

		if d := env.clk.waitForAfter(t); d != 30*time.Second {
			t.Fatalf("wait timer = %v, want 30s", d)
		}
		env.clk.Advance(2 * time.Second)
		if result, err := env.actor.commit(context.Background(), func(_ *gorm.DB, _ *eventBatch) error {
			return nil
		}); err != nil || len(result.Events) != 0 {
			t.Fatalf("empty commit = %+v err=%v, want no events", result, err)
		}
		env.clk.Advance(3 * time.Second)
		committed := eventsTestCommit(t, env, eventsTestDraft(env.clk.Now(), "woke"))
		result := eventsTestWaitResult(t, ch)
		if result.err != nil {
			t.Fatalf("Events after commit: %v", result.err)
		}
		if len(result.resp.Events) != 1 || result.resp.Events[0].ID != committed[0].ID {
			t.Fatalf("response events = %+v, want committed event %d", result.resp.Events, committed[0].ID)
		}
		if result.resp.NextCursor != committed[0].ID || result.resp.HasMore {
			t.Errorf("next_cursor=%d has_more=%v, want %d false", result.resp.NextCursor, result.resp.HasMore, committed[0].ID)
		}
	})

	t.Run("commit racing initial read is not lost", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		for i := 0; i < 5; i++ {
			row, found, err := env.svc.store.targetByKey(env.db, env.repo, "main")
			if err != nil || !found {
				t.Fatalf("loading target row: found=%v err=%v", found, err)
			}
			since := strconv.FormatInt(row.LastCursor, 10)
			ctx, cancel := context.WithTimeout(context.Background(), eventsTestHangTimeout)
			ch := make(chan eventsTestResult, 1)
			go func() {
				resp, err := env.svc.Events(ctx, EventsRequest{Target: "main", Since: since, Wait: "30"})
				ch <- eventsTestResult{resp: resp, err: err}
			}()
			committed := eventsTestCommit(t, env, eventsTestDraft(env.clk.Now(), fmt.Sprintf("wake-%d", i)))
			result := eventsTestWaitResult(t, ch)
			cancel()
			if result.err != nil {
				t.Fatalf("iteration %d Events error: %v", i, result.err)
			}
			if len(result.resp.Events) != 1 || result.resp.Events[0].ID != committed[0].ID {
				t.Fatalf("iteration %d response = %+v, want event %d", i, result.resp, committed[0].ID)
			}
		}
	})
}

// TestEventsWaitContextCancel checks that canceling the context during a
// long-poll wait returns the unified problem and logs at INFO, and that an
// actor stopping ends the wait with errActorStopped.
func TestEventsWaitContextCancel(t *testing.T) {
	t.Run("context cancel", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		capture := &runtimeErrorsTestHandler{}
		env.svc.logger = slog.New(capture)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		ch := make(chan eventsTestResult, 1)
		go func() {
			resp, err := env.svc.Events(ctx, EventsRequest{Target: "main", Wait: "30"})
			ch <- eventsTestResult{resp: resp, err: err}
		}()

		env.clk.waitForAfter(t)
		env.clk.Advance(2 * time.Second)
		cancel()
		result := eventsTestWaitResult(t, ch)
		eventsTestRequireBaseProblem(t, result.err)
		eventsTestRequireLog(t, capture, slog.LevelInfo, "train request canceled by caller", "context canceled")
	})

	t.Run("actor stop ends wait", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		ch := make(chan eventsTestResult, 1)
		go func() {
			resp, err := env.svc.Events(context.Background(), EventsRequest{Target: "main", Wait: "30"})
			ch <- eventsTestResult{resp: resp, err: err}
		}()

		env.clk.waitForAfter(t)
		stopCtx, stopCancel := context.WithTimeout(context.Background(), eventsTestHangTimeout)
		defer stopCancel()
		if err := env.actor.stop(stopCtx); err != nil {
			t.Fatalf("stopping actor: %v", err)
		}
		result := eventsTestWaitResult(t, ch)
		if !errors.Is(result.err, errActorStopped) {
			t.Errorf("Events error = %v, want errActorStopped", result.err)
		}
	})
}

// TestEventsWaitDeadlineExceeded checks that a context deadline during a
// long-poll wait keeps the context-ended ERROR mapping, and that the wait
// timer returns an empty page when it expires.
func TestEventsWaitDeadlineExceeded(t *testing.T) {
	t.Run("context deadline", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		capture := &runtimeErrorsTestHandler{}
		env.svc.logger = slog.New(capture)
		ctx := newEventsTestDeadlineContext(context.Background())
		ch := make(chan eventsTestResult, 1)
		go func() {
			resp, err := env.svc.Events(ctx, EventsRequest{Target: "main", Wait: "30"})
			ch <- eventsTestResult{resp: resp, err: err}
		}()

		env.clk.waitForAfter(t)
		env.clk.Advance(2 * time.Second)
		ctx.expire(context.DeadlineExceeded)
		result := eventsTestWaitResult(t, ch)
		eventsTestRequireBaseProblem(t, result.err)
		eventsTestRequireLog(t, capture, slog.LevelError, "train request context ended", "deadline exceeded")
	})

	t.Run("wait timer expires", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		capture := &runtimeErrorsTestHandler{}
		env.svc.logger = slog.New(capture)
		ch := make(chan eventsTestResult, 1)
		go func() {
			resp, err := env.svc.Events(context.Background(), EventsRequest{Target: "main", Wait: "30"})
			ch <- eventsTestResult{resp: resp, err: err}
		}()

		if d := env.clk.waitForAfter(t); d != 30*time.Second {
			t.Fatalf("wait timer = %v, want 30s", d)
		}
		env.clk.Advance(30 * time.Second)
		result := eventsTestWaitResult(t, ch)
		if result.err != nil {
			t.Fatalf("Events wait timeout: %v", result.err)
		}
		if result.resp.Events == nil || len(result.resp.Events) != 0 || result.resp.NextCursor != 0 || result.resp.HasMore {
			t.Errorf("timeout response = %+v, want non-nil empty at 0", result.resp)
		}
		if records := capture.snapshot(); len(records) != 0 {
			t.Errorf("timeout logged %+v, want no logs", records)
		}
	})
}

// TestEventsUntilReturnsImmediately checks that long polling returns at once
// when the latest cursor reaches until or until was already reached.
func TestEventsUntilReturnsImmediately(t *testing.T) {
	env := newEventsTestEnv(t, nil)
	seeded := eventsTestSeed(t, env, 2)
	e1, e2 := seeded[0].ID, seeded[1].ID
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	resp, err := env.svc.Events(ctx, EventsRequest{
		Target: "main",
		Since:  "0",
		Until:  strconv.FormatInt(e1, 10),
		Wait:   "30",
	})
	if err != nil {
		t.Fatalf("Events until first event: %v", err)
	}
	if len(resp.Events) != 1 || resp.Events[0].ID != e1 || resp.NextCursor != e1 || resp.HasMore {
		t.Errorf("until first event response = %+v", resp)
	}

	resp, err = env.svc.Events(ctx, EventsRequest{
		Target: "main",
		Since:  strconv.FormatInt(e2, 10),
		Until:  strconv.FormatInt(e2, 10),
		Wait:   "30",
	})
	if err != nil {
		t.Fatalf("Events at until latest: %v", err)
	}
	if len(resp.Events) != 0 || resp.NextCursor != e2 || resp.HasMore {
		t.Errorf("until latest response = %+v, want empty at %d", resp, e2)
	}

	resp, err = env.svc.Events(ctx, EventsRequest{
		Target: "main",
		Until:  strconv.FormatInt(e1, 10),
		Wait:   "30",
	})
	if err != nil {
		t.Fatalf("Events omitted since with older until: %v", err)
	}
	if len(resp.Events) != 0 || resp.NextCursor != e2 || resp.HasMore {
		t.Errorf("omitted since with older until = %+v, want empty at %d", resp, e2)
	}
}

// TestEventsProjectIsolation checks two projects with the same target name and
// interleaved global cursors never read each other's events.
func TestEventsProjectIsolation(t *testing.T) {
	db := newStoreTestDB(t)
	cfg, gh := eventsTestParts(nil)
	envA := eventsTestBuildEnv(t, db, actorTestProject(7, "acme/one"), cfg, gh, nil)
	envB := eventsTestBuildEnv(t, db, actorTestProject(8, "acme/two"), cfg, gh, nil)
	if envA.repo == envB.repo {
		t.Fatalf("project keys = %q and %q, want distinct", envA.repo, envB.repo)
	}

	a1, _ := storeTestAppend(t, db, envA.svc.store, envA.repo, "main", eventsTestDraft(envA.now, "a-1"))
	b1, _ := storeTestAppend(t, db, envB.svc.store, envB.repo, "main", eventsTestDraft(envB.now, "b-1"))
	a2, _ := storeTestAppend(t, db, envA.svc.store, envA.repo, "main", eventsTestDraft(envA.now.Add(time.Second), "a-2"))
	b2, _ := storeTestAppend(t, db, envB.svc.store, envB.repo, "main", eventsTestDraft(envB.now.Add(time.Second), "b-2"))
	if got, want := []int64{a1[0].ID, b1[0].ID, a2[0].ID, b2[0].ID}, []int64{1, 2, 3, 4}; !slices.Equal(got, want) {
		t.Fatalf("interleaved global event ids = %v, want %v", got, want)
	}

	eventsFor := func(env *eventsTestEnv, req EventsRequest) EventsResponse {
		t.Helper()
		resp, err := env.svc.Events(context.Background(), req)
		if err != nil {
			t.Fatalf("Events(%+v): %v", req, err)
		}
		return resp
	}

	respA := eventsFor(envA, EventsRequest{Target: "main", Since: "0"})
	if got, want := eventsTestIDs(respA.Events), []int64{a1[0].ID, a2[0].ID}; !slices.Equal(got, want) {
		t.Errorf("project A events = %v, want %v", got, want)
	}
	if respA.NextCursor != a2[0].ID || respA.HasMore {
		t.Errorf("project A next_cursor=%d has_more=%v", respA.NextCursor, respA.HasMore)
	}
	if len(respA.Events) != 2 || respA.Events[0].Reason != "a-1" || respA.Events[1].Reason != "a-2" {
		t.Errorf("project A payloads = %+v, want a-1 and a-2", respA.Events)
	}

	respB := eventsFor(envB, EventsRequest{Target: "main", Since: "0"})
	if got, want := eventsTestIDs(respB.Events), []int64{b1[0].ID, b2[0].ID}; !slices.Equal(got, want) {
		t.Errorf("project B events = %v, want %v", got, want)
	}
	if respB.NextCursor != b2[0].ID || respB.HasMore {
		t.Errorf("project B next_cursor=%d has_more=%v", respB.NextCursor, respB.HasMore)
	}
	if len(respB.Events) != 2 || respB.Events[0].Reason != "b-1" || respB.Events[1].Reason != "b-2" {
		t.Errorf("project B payloads = %+v, want b-1 and b-2", respB.Events)
	}

	respAGap := eventsFor(envA, EventsRequest{Target: "main", Since: strconv.FormatInt(b1[0].ID, 10)})
	if got, want := eventsTestIDs(respAGap.Events), []int64{a2[0].ID}; !slices.Equal(got, want) {
		t.Errorf("project A events after shared cursor %d = %v, want %v", b1[0].ID, got, want)
	}

	respBGap := eventsFor(envB, EventsRequest{Target: "main", Since: strconv.FormatInt(a1[0].ID, 10)})
	if got, want := eventsTestIDs(respBGap.Events), []int64{b1[0].ID, b2[0].ID}; !slices.Equal(got, want) {
		t.Errorf("project B events after shared cursor %d = %v, want %v", a1[0].ID, got, want)
	}

	omittedB := eventsFor(envB, EventsRequest{Target: "main"})
	if len(omittedB.Events) != 0 || omittedB.NextCursor != b2[0].ID || omittedB.HasMore {
		t.Errorf("project B omitted since = %+v, want empty at %d", omittedB, b2[0].ID)
	}

	eventsTestDeleteEventsThrough(t, db, envA.svc.store, envA.repo, "main", a2[0].ID)
	_, err := envA.svc.Events(context.Background(), EventsRequest{Target: "main", Since: "0"})
	code, status, ext := eventsTestProblem(t, err)
	if code != "urn:devflow:cursor-expired" || status != 410 {
		t.Fatalf("project A expired cursor error = %s status %d, want cursor-expired 410", code, status)
	}
	if ext["oldest_supported_cursor"] != a2[0].ID || ext["latest_cursor"] != a2[0].ID {
		t.Errorf("project A expired extensions = %v, want oldest and latest %d", ext, a2[0].ID)
	}
	respBAfterDelete := eventsFor(envB, EventsRequest{Target: "main", Since: "0"})
	if got, want := eventsTestIDs(respBAfterDelete.Events), []int64{b1[0].ID, b2[0].ID}; !slices.Equal(got, want) {
		t.Errorf("project B events after project A cleanup = %v, want %v", got, want)
	}
	respAEmpty := eventsFor(envA, EventsRequest{Target: "main", Since: strconv.FormatInt(a2[0].ID, 10)})
	if len(respAEmpty.Events) != 0 || respAEmpty.NextCursor != a2[0].ID || respAEmpty.HasMore {
		t.Errorf("project A at latest after cleanup = %+v, want empty at %d", respAEmpty, a2[0].ID)
	}
}

// TestEventsReadOnlyTransaction checks that event reads run in read-only
// transactions without writes and can proceed while another connection holds a
// write lock.
func TestEventsReadOnlyTransaction(t *testing.T) {
	t.Run("queries run in a transaction without writes", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		seeded := eventsTestSeed(t, env, 2)

		var (
			mu                        sync.Mutex
			insideTarget, insideEvent int
			outsideEvent              int
			writes                    []string
			removeOnce                sync.Once
		)
		recordQuery := func(queryDB *gorm.DB) {
			statement := queryDB.Statement.SQL.String()
			table := queryDB.Statement.Table
			isTarget := strings.Contains(table, "train_targets") || strings.Contains(statement, "train_targets")
			isEvent := strings.Contains(table, "train_events") || strings.Contains(statement, "train_events")
			if !isTarget && !isEvent {
				return
			}
			_, inTx := queryDB.Statement.ConnPool.(gorm.TxCommitter)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case isEvent && inTx:
				insideEvent++
			case isEvent && !inTx:
				outsideEvent++
			case isTarget && inTx:
				insideTarget++
			}
		}
		recordWrite := func(queryDB *gorm.DB) {
			mu.Lock()
			writes = append(writes, queryDB.Statement.Table)
			mu.Unlock()
		}
		const (
			queryCallback  = "test:events-readonly-query"
			createCallback = "test:events-readonly-create"
			updateCallback = "test:events-readonly-update"
			deleteCallback = "test:events-readonly-delete"
		)
		env.db.Callback().Query().After("gorm:query").Register(queryCallback, recordQuery)
		env.db.Callback().Create().Before("gorm:create").Register(createCallback, recordWrite)
		env.db.Callback().Update().Before("gorm:update").Register(updateCallback, recordWrite)
		env.db.Callback().Delete().Before("gorm:delete").Register(deleteCallback, recordWrite)
		remove := func() {
			removeOnce.Do(func() {
				env.db.Callback().Query().Remove(queryCallback)
				env.db.Callback().Create().Remove(createCallback)
				env.db.Callback().Update().Remove(updateCallback)
				env.db.Callback().Delete().Remove(deleteCallback)
			})
		}
		t.Cleanup(remove)

		resp, err := env.svc.Events(context.Background(), EventsRequest{Target: "main", Since: "0"})
		if err != nil {
			t.Fatalf("Events: %v", err)
		}
		if got, want := eventsTestIDs(resp.Events), eventsTestIDs(seeded); !slices.Equal(got, want) {
			t.Errorf("events ids = %v, want %v", got, want)
		}
		remove()

		mu.Lock()
		gotInsideTarget, gotInsideEvent := insideTarget, insideEvent
		gotOutsideEvent := outsideEvent
		gotWrites := append([]string(nil), writes...)
		mu.Unlock()
		if gotInsideTarget < 2 {
			t.Errorf("target queries inside transaction = %d, want at least 2", gotInsideTarget)
		}
		if gotInsideEvent < 1 {
			t.Errorf("event queries inside transaction = %d, want at least 1", gotInsideEvent)
		}
		if gotOutsideEvent != 0 {
			t.Errorf("event queries outside transaction = %d, want 0", gotOutsideEvent)
		}
		if len(gotWrites) != 0 {
			t.Errorf("write callbacks = %v, want none", gotWrites)
		}

		row, found, err := env.svc.store.targetByKey(env.db, env.repo, "main")
		if err != nil || !found {
			t.Fatalf("loading target after Events: found=%v err=%v", found, err)
		}
		if row.LastCursor != seeded[len(seeded)-1].ID {
			t.Errorf("persisted last_cursor = %d, want %d", row.LastCursor, seeded[len(seeded)-1].ID)
		}
		var count int64
		if err := env.db.Table("train_events").Where("repo = ? AND target = ?", env.repo, "main").Count(&count).Error; err != nil {
			t.Fatalf("counting events after Events: %v", err)
		}
		if count != int64(len(seeded)) {
			t.Errorf("persisted event count = %d, want %d", count, len(seeded))
		}
	})

	t.Run("reads while another connection holds write lock", func(t *testing.T) {
		env := newEventsTestEnvOnDB(t, newWALStoreTestDB(t), nil)
		seeded := eventsTestSeed(t, env, 1)

		pool, err := env.db.DB()
		if err != nil {
			t.Fatalf("reaching test connection pool: %v", err)
		}
		connCtx, connCancel := context.WithTimeout(context.Background(), eventsTestHangTimeout)
		defer connCancel()
		conn, err := pool.Conn(connCtx)
		if err != nil {
			t.Fatalf("taking holder connection: %v", err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		if _, execErr := conn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); execErr != nil {
			t.Fatalf("starting holder write transaction: %v", execErr)
		}
		t.Cleanup(func() {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		})
		if _, execErr := conn.ExecContext(context.Background(),
			"UPDATE train_targets SET updated = ? WHERE repo = ? AND target = ?",
			"2000-01-01T00:00:00Z", env.repo, "main"); execErr != nil {
			t.Fatalf("holder taking write lock: %v", execErr)
		}

		callCtx, callCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer callCancel()
		started := time.Now()
		resp, err := env.svc.Events(callCtx, EventsRequest{Target: "main", Since: "0"})
		elapsed := time.Since(started)
		if err != nil {
			t.Fatalf("Events while another connection holds write lock: %v", err)
		}
		if elapsed >= 2*time.Second {
			t.Errorf("Events took %s while another connection holds write lock, want under 2s", elapsed)
		}
		if len(resp.Events) != 1 || resp.Events[0].ID != seeded[0].ID {
			t.Errorf("events = %+v, want one event %d", resp.Events, seeded[0].ID)
		}
		if resp.NextCursor != seeded[0].ID || resp.HasMore {
			t.Errorf("next_cursor=%d has_more=%v, want %d false", resp.NextCursor, resp.HasMore, seeded[0].ID)
		}
	})
}

// TestEventsWrapperValidationBoundaries checks that the legacy Events wrapper
// keeps the string query parameter validation rules while delegating to
// ReadEvents.
func TestEventsWrapperValidationBoundaries(t *testing.T) {
	env := newEventsTestEnv(t, nil)
	seeded := eventsTestSeed(t, env, 2)
	latest := seeded[len(seeded)-1].ID

	invalidCases := []struct {
		name        string
		req         EventsRequest
		wantDetail  string
		wantLatest  bool
		wantExtKeys int
	}{
		{"limit zero", EventsRequest{Target: "main", Since: "0", Limit: "0"}, "limit must be an integer between 1 and 1000", false, 0},
		{"limit negative", EventsRequest{Target: "main", Since: "0", Limit: "-1"}, "limit must be an integer between 1 and 1000", false, 0},
		{"limit above maximum", EventsRequest{Target: "main", Since: "0", Limit: "1001"}, "limit must be an integer between 1 and 1000", false, 0},
		{"malformed since", EventsRequest{Target: "main", Since: "abc"}, "since must be an integer cursor", true, 1},
		{"negative since", EventsRequest{Target: "main", Since: "-1"}, "since is outside the cursor range", true, 1},
		{"since above latest", EventsRequest{Target: "main", Since: strconv.FormatInt(latest+1, 10)}, "since is outside the cursor range", true, 1},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := env.svc.Events(context.Background(), tc.req)
			code, status, ext := eventsTestProblem(t, err)
			if code != "urn:devflow:invalid-argument" || status != 400 {
				t.Fatalf("error = %s status %d, want invalid-argument 400", code, status)
			}
			var perr *apperr.Error
			if errors.As(err, &perr) && perr.Detail != tc.wantDetail {
				t.Errorf("detail = %q, want %q", perr.Detail, tc.wantDetail)
			}
			if tc.wantLatest {
				if ext["latest_cursor"] != latest {
					t.Errorf("latest_cursor ext = %v, want %d", ext["latest_cursor"], latest)
				}
			}
			if len(ext) != tc.wantExtKeys {
				t.Errorf("extensions = %v, want %d keys", ext, tc.wantExtKeys)
			}
		})
	}

	t.Run("until zero returns empty page", func(t *testing.T) {
		resp, err := env.svc.Events(context.Background(), EventsRequest{Target: "main", Since: "0", Until: "0"})
		if err != nil {
			t.Fatalf("Events until zero: %v", err)
		}
		if resp.Events == nil || len(resp.Events) != 0 || resp.NextCursor != 0 || resp.HasMore {
			t.Errorf("until zero response = %+v, want non-nil empty at 0", resp)
		}
		resp, err = env.svc.Events(context.Background(), EventsRequest{Target: "main", Until: "0"})
		if err != nil {
			t.Fatalf("Events omitted since until zero: %v", err)
		}
		if resp.Events == nil || len(resp.Events) != 0 || resp.NextCursor != latest || resp.HasMore {
			t.Errorf("omitted since until zero response = %+v, want non-nil empty at %d", resp, latest)
		}
	})

	t.Run("wait boundaries", func(t *testing.T) {
		resp, err := env.svc.Events(context.Background(), EventsRequest{Target: "main", Wait: "0"})
		if err != nil {
			t.Fatalf("Events wait zero: %v", err)
		}
		if resp.Events == nil || len(resp.Events) != 0 || resp.NextCursor != latest || resp.HasMore {
			t.Errorf("wait zero response = %+v, want non-nil empty at %d", resp, latest)
		}
		resp, err = env.svc.Events(context.Background(), EventsRequest{Target: "main", Since: "0", Wait: "30"})
		if err != nil {
			t.Fatalf("Events wait thirty: %v", err)
		}
		if got, want := eventsTestIDs(resp.Events), eventsTestIDs(seeded); !slices.Equal(got, want) {
			t.Errorf("wait thirty event ids = %v, want %v", got, want)
		}
	})

	t.Run("project is ignored", func(t *testing.T) {
		withoutProject, err := env.svc.Events(context.Background(), EventsRequest{Target: "main", Since: "0"})
		if err != nil {
			t.Fatalf("Events without project: %v", err)
		}
		withProject, err := env.svc.Events(context.Background(), EventsRequest{
			Target:  "main",
			Since:   "0",
			Project: "other/project",
		})
		if err != nil {
			t.Fatalf("Events with project: %v", err)
		}
		if got, want := eventsTestIDs(withProject.Events), eventsTestIDs(withoutProject.Events); !slices.Equal(got, want) {
			t.Errorf("project events ids = %v, want %v", got, want)
		}
		if withProject.NextCursor != withoutProject.NextCursor || withProject.HasMore != withoutProject.HasMore {
			t.Errorf("project response = %+v, want %+v", withProject, withoutProject)
		}
	})
}

// TestEventsWrapperMatchesReadEvents checks that the legacy Events response
// mirrors the page returned by ReadEvents for equivalent queries.
func TestEventsWrapperMatchesReadEvents(t *testing.T) {
	env := newEventsTestEnv(t, nil)
	seeded := eventsTestSeed(t, env, 5)
	e1, e3, e4 := seeded[0].ID, seeded[2].ID, seeded[3].ID

	cases := []struct {
		name  string
		req   EventsRequest
		query EventsQuery
	}{
		{
			name:  "empty page omitted since",
			req:   EventsRequest{Target: "main"},
			query: EventsQuery{Target: "main"},
		},
		{
			name:  "first page limited",
			req:   EventsRequest{Target: "main", Since: "0", Limit: "2"},
			query: EventsQuery{Target: "main", Since: func() *int64 { v := int64(0); return &v }(), Limit: 2},
		},
		{
			name:  "until window",
			req:   EventsRequest{Target: "main", Since: "0", Limit: "10", Until: strconv.FormatInt(e3, 10)},
			query: EventsQuery{Target: "main", Since: func() *int64 { v := int64(0); return &v }(), Limit: 10, Until: func() *int64 { v := e3; return &v }()},
		},
		{
			name:  "until reached empty page",
			req:   EventsRequest{Target: "main", Since: strconv.FormatInt(e3, 10), Until: strconv.FormatInt(e3, 10)},
			query: EventsQuery{Target: "main", Since: func() *int64 { v := e3; return &v }(), Until: func() *int64 { v := e3; return &v }()},
		},
		{
			name:  "until zero",
			req:   EventsRequest{Target: "main", Since: strconv.FormatInt(e1, 10), Until: "0"},
			query: EventsQuery{Target: "main", Since: func() *int64 { v := e1; return &v }(), Until: func() *int64 { v := int64(0); return &v }()},
		},
		{
			name:  "continuation after event",
			req:   EventsRequest{Target: "main", Since: strconv.FormatInt(e4, 10)},
			query: EventsQuery{Target: "main", Since: func() *int64 { v := e4; return &v }()},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := env.svc.Events(context.Background(), tc.req)
			if err != nil {
				t.Fatalf("Events: %v", err)
			}
			page, err := env.svc.ReadEvents(context.Background(), tc.query)
			if err != nil {
				t.Fatalf("ReadEvents: %v", err)
			}
			if resp.Events == nil {
				t.Fatal("EventsResponse.Events = nil, want non-nil slice")
			}
			if got, want := eventsTestIDs(resp.Events), eventsTestIDs(page.Events); !slices.Equal(got, want) {
				t.Errorf("event ids = %v, want %v", got, want)
			}
			if resp.NextCursor != page.NextCursor || resp.HasMore != page.HasMore {
				t.Errorf("response next_cursor=%d has_more=%v, page next_cursor=%d has_more=%v",
					resp.NextCursor, resp.HasMore, page.NextCursor, page.HasMore)
			}
		})
	}
}

// TestEventsWaitActorStopIsStopping checks that an actor stopping during a
// legacy Events wait returns the stopping problem wrapping errActorStopped.
func TestEventsWaitActorStopIsStopping(t *testing.T) {
	env := newEventsTestEnv(t, nil)
	ch := make(chan eventsTestResult, 1)
	go func() {
		resp, err := env.svc.Events(context.Background(), EventsRequest{Target: "main", Wait: "30"})
		ch <- eventsTestResult{resp: resp, err: err}
	}()
	if d := env.clk.waitForAfter(t); d != 30*time.Second {
		t.Fatalf("wait timer = %v, want 30s", d)
	}
	stopCtx, stopCancel := context.WithTimeout(context.Background(), eventsTestHangTimeout)
	defer stopCancel()
	if err := env.actor.stop(stopCtx); err != nil {
		t.Fatalf("stopping actor: %v", err)
	}
	result := eventsTestWaitResult(t, ch)
	if result.err == nil {
		t.Fatal("Events after actor stop returned nil error")
	}
	if !errors.Is(result.err, errActorStopped) {
		t.Errorf("errors.Is(error, errActorStopped) = false, error = %v", result.err)
	}
	var perr *apperr.Error
	if !errors.As(result.err, &perr) || perr == nil {
		t.Fatalf("error %T %v is not *apperr.Error", result.err, result.err)
	}
	if perr.Code != apperr.Stopping {
		t.Errorf("problem code = %s, want stopping", perr.Code)
	}
	wire := apperr.Problem(perr)
	if wire.Status != 503 || wire.Type != "urn:devflow:stopping" {
		t.Errorf("problem = %+v, want 503 urn:devflow:stopping", wire)
	}
	if !errors.Is(perr.Cause, errActorStopped) {
		t.Errorf("cause = %v, want errActorStopped", perr.Cause)
	}
}
