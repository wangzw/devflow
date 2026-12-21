package train

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
)

func wi1AssertAppError(t *testing.T, err error, wantCode apperr.Code, wantStatus int, wantTitle, wantDetail string) *apperr.Error {
	t.Helper()
	if err == nil {
		t.Fatalf("expected an *apperr.Error %s, got nil", wantCode)
	}
	var aerr *apperr.Error
	if !errors.As(err, &aerr) || aerr == nil {
		t.Fatalf("error %#v (%T) is not *apperr.Error", err, err)
	}
	p := apperr.Problem(err)
	if aerr.Code != wantCode || p.Type != apperr.ProblemType(wantCode) {
		t.Errorf("error code/type = %q/%q, want %q/%q", aerr.Code, p.Type, wantCode, apperr.ProblemType(wantCode))
	}
	if p.Status != wantStatus || aerr.StatusCode() != wantStatus {
		t.Errorf("error status = %d/%d, want %d", p.Status, aerr.StatusCode(), wantStatus)
	}
	if p.Title != wantTitle {
		t.Errorf("error title = %q, want %q", p.Title, wantTitle)
	}
	if p.Detail != wantDetail {
		t.Errorf("error detail = %q, want %q", p.Detail, wantDetail)
	}
	return aerr
}

// TestPauseValidationAndTargetErrors checks pause request validation and target lookup failures without state changes.
func TestPauseValidationAndTargetErrors(t *testing.T) {
	env := wi1NewEnv(t, nil)
	env.start()
	ctx := context.Background()

	invalidAt := env.now().Add(-time.Minute)
	wi1SeedTarget(t, env, "integ/invalid", func(row *targetRow) {
		row.InvalidAt = &invalidAt
	})
	wi1SeedTarget(t, env, "integ/valid", nil)
	segment := wi1InsertSegment(t, env, segmentRow{
		Target:      "main",
		Branch:      "train/main/validation",
		Kind:        "segment",
		Base:        "base-main",
		Head:        "head-validation",
		RequestedBy: "tester",
		State:       "accepted",
		AcceptedAt:  env.now(),
	})
	openBefore, openErr := env.svc.store.openSegments(env.db, env.repo, "main")
	if openErr != nil {
		t.Fatalf("reading open segments: %v", openErr)
	}
	mainBefore := wi1LoadTarget(t, env, "main")

	longASCII := strings.Repeat("a", 1025)
	longMultibyte := strings.Repeat("界", 342)
	cases := []struct {
		name       string
		req        PauseRequest
		wantCode   apperr.Code
		wantStatus int
		wantTitle  string
		wantDetail string
		targetExt  bool
	}{
		{
			name:       "disallowed target",
			req:        PauseRequest{Target: "feature/x", Reason: "r", RequestedBy: "op"},
			wantCode:   apperr.InvalidArgument,
			wantStatus: 400,
			wantTitle:  "Bad Request",
			wantDetail: "target is not allowed",
			targetExt:  true,
		},
		{
			name:       "unregistered target",
			req:        PauseRequest{Target: "integ/unknown", Reason: "r", RequestedBy: "op"},
			wantCode:   apperr.NotFound,
			wantStatus: 404,
			wantTitle:  "target not found",
			wantDetail: "target is not registered or is invalid",
		},
		{
			name:       "invalid target",
			req:        PauseRequest{Target: "integ/invalid", Reason: "r", RequestedBy: "op"},
			wantCode:   apperr.NotFound,
			wantStatus: 404,
			wantTitle:  "target not found",
			wantDetail: "target is not registered or is invalid",
		},
		{
			name:       "missing requested_by",
			req:        PauseRequest{Target: "main", Reason: "r"},
			wantCode:   apperr.InvalidArgument,
			wantStatus: 400,
			wantTitle:  "Bad Request",
			wantDetail: "requested_by is required",
		},
		{
			name:       "blank requested_by",
			req:        PauseRequest{Target: "main", Reason: "r", RequestedBy: "   "},
			wantCode:   apperr.InvalidArgument,
			wantStatus: 400,
			wantTitle:  "Bad Request",
			wantDetail: "requested_by is required",
		},
		{
			name:       "requested_by over 1024 bytes",
			req:        PauseRequest{Target: "main", Reason: "r", RequestedBy: longASCII},
			wantCode:   apperr.InvalidArgument,
			wantStatus: 400,
			wantTitle:  "Bad Request",
			wantDetail: "requested_by must be at most 1024 bytes",
		},
		{
			name:       "multibyte requested_by over 1024 bytes",
			req:        PauseRequest{Target: "main", Reason: "r", RequestedBy: longMultibyte},
			wantCode:   apperr.InvalidArgument,
			wantStatus: 400,
			wantTitle:  "Bad Request",
			wantDetail: "requested_by must be at most 1024 bytes",
		},
		{
			name:       "reason over 1024 bytes",
			req:        PauseRequest{Target: "main", Reason: longASCII, RequestedBy: "op"},
			wantCode:   apperr.InvalidArgument,
			wantStatus: 400,
			wantTitle:  "Bad Request",
			wantDetail: "reason must be at most 1024 bytes",
		},
		{
			name:       "multibyte reason over 1024 bytes",
			req:        PauseRequest{Target: "main", Reason: longMultibyte, RequestedBy: "op"},
			wantCode:   apperr.InvalidArgument,
			wantStatus: 400,
			wantTitle:  "Bad Request",
			wantDetail: "reason must be at most 1024 bytes",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, pauseErr := env.svc.Pause(ctx, tc.req)
			aerr := wi1AssertAppError(t, pauseErr, tc.wantCode, tc.wantStatus, tc.wantTitle, tc.wantDetail)
			if tc.targetExt {
				ext := aerr.Extensions
				if ext["target"] != tc.req.Target {
					t.Errorf("target extension = %#v, want %q", ext["target"], tc.req.Target)
				}
				allowed, ok := ext["allowed_targets"].([]string)
				if !ok || !reflect.DeepEqual(allowed, env.cfg.AllowedTargets) {
					t.Errorf("allowed_targets extension = %#v, want %#v", ext["allowed_targets"], env.cfg.AllowedTargets)
				}
			}
		})
	}

	mainAfter := wi1LoadTarget(t, env, "main")
	if mainAfter.Paused || mainAfter.PausedSince != nil || mainAfter.PausedReason != "" {
		t.Errorf("failed pause validation changed pause fields: %+v", mainAfter)
	}
	if !mainAfter.Updated.Equal(mainBefore.Updated) {
		t.Errorf("failed pause validation changed updated: %v, want %v", mainAfter.Updated, mainBefore.Updated)
	}
	if events := wi1Events(t, env, "main"); len(events) != 0 {
		t.Errorf("failed pause validation appended events: %+v", events)
	}
	openAfter, err := env.svc.store.openSegments(env.db, env.repo, "main")
	if err != nil {
		t.Fatalf("reading open segments after failures: %v", err)
	}
	if !reflect.DeepEqual(openAfter, openBefore) || len(openAfter) != 1 || openAfter[0].ID != segment.ID {
		t.Errorf("open segments changed after failures: %+v, want %+v", openAfter, openBefore)
	}
	if calls := env.gh.totalCalls(); calls != 0 {
		t.Errorf("GitHub calls = %d, want 0", calls)
	}

	reasonAtLimit := strings.Repeat("a", 1024)
	resp, err := env.svc.Pause(ctx, PauseRequest{Target: "main", Reason: reasonAtLimit, RequestedBy: "op-limit"})
	if err != nil {
		t.Fatalf("Pause with 1024-byte reason: %v", err)
	}
	if resp.State != "paused" || !resp.Since.Equal(env.now()) || resp.Reason != reasonAtLimit {
		t.Errorf("Pause at limit response = %+v", resp)
	}
	if events := wi1Events(t, env, "main"); len(events) != 1 {
		t.Errorf("events for main = %d, want 1", len(events))
	}

	emptyResp, err := env.svc.Pause(ctx, PauseRequest{Target: "integ/valid", Reason: "", RequestedBy: "op-empty"})
	if err != nil {
		t.Fatalf("Pause with empty reason: %v", err)
	}
	if emptyResp.State != "paused" || !emptyResp.Since.Equal(env.now()) || emptyResp.Reason != "" {
		t.Errorf("Pause with empty reason response = %+v", emptyResp)
	}
	if events := wi1Events(t, env, "integ/valid"); len(events) != 1 {
		t.Errorf("events for integ/valid = %d, want 1", len(events))
	}
	if calls := env.gh.totalCalls(); calls != 0 {
		t.Errorf("GitHub calls after valid pauses = %d, want 0", calls)
	}
}

// TestPauseFirstWritesStateAndEventWithoutTouchingSegments checks the first pause records target fields and one event while leaving segments and actions unchanged.
func TestPauseFirstWritesStateAndEventWithoutTouchingSegments(t *testing.T) {
	t.Run("writes paused state and event only", func(t *testing.T) {
		env := wi1NewEnv(t, nil)
		env.start()
		ctx := context.Background()
		observedAt := env.now().Add(-30 * time.Minute)
		wi1SetBaseline(t, env, "main", "head-0", observedAt)

		checkPR := 101
		segmentA := wi1InsertSegment(t, env, segmentRow{
			Target: "main", Branch: "train/main/a", Kind: "segment", Base: "base-a", Head: "head-a",
			RequestedBy: "tester", State: "accepted", AcceptedAt: env.now(),
		})
		segmentB := wi1InsertSegment(t, env, segmentRow{
			Target: "main", Branch: "train/main/b", Kind: "segment", Base: "base-b", Head: "head-b",
			RequestedBy: "tester", State: "checking", CheckPR: &checkPR, AcceptedAt: env.now(),
		})
		wi1SeedRun(t, env, segmentB.ID, 9001, false)
		wi1InsertSegment(t, env, segmentRow{
			Target: "main", Branch: "train/main/c", Kind: "segment", Base: "base-c", Head: "head-c",
			RequestedBy: "tester", State: "passed", AcceptedAt: env.now(),
		})
		wi1InsertSegment(t, env, segmentRow{
			Target: "main", Branch: "train/main/d", Kind: "segment", Base: "base-d", Head: "head-d",
			RequestedBy: "tester", State: "failed", AcceptedAt: env.now(),
		})

		openBefore, err := env.svc.store.openSegments(env.db, env.repo, "main")
		if err != nil {
			t.Fatalf("reading open segments before pause: %v", err)
		}
		if len(openBefore) != 4 {
			t.Fatalf("seeded open segments = %d, want 4", len(openBefore))
		}
		rowBefore := wi1LoadTarget(t, env, "main")
		actor, ok := env.svc.actorByTarget("main")
		if !ok || actor == nil {
			t.Fatal("actor for main is not running")
		}
		watcher := newActorTestWatcher(10)
		if _, ok := actor.subscribeWatch(ctx, watcher); !ok {
			t.Fatal("subscribeWatch returned false")
		}

		resp, err := env.svc.Pause(ctx, PauseRequest{Target: "main", Reason: "GitHub incident", RequestedBy: "operator/one"})
		if err != nil {
			t.Fatalf("Pause: %v", err)
		}
		if resp.State != "paused" || !resp.Since.Equal(env.now()) || resp.Reason != "GitHub incident" {
			t.Errorf("Pause response = %+v", resp)
		}

		rowAfter := wi1LoadTarget(t, env, "main")
		if !rowAfter.Paused || rowAfter.PausedSince == nil || !rowAfter.PausedSince.Equal(env.now()) || rowAfter.PausedReason != "GitHub incident" {
			t.Errorf("paused fields = paused:%v since:%v reason:%q", rowAfter.Paused, rowAfter.PausedSince, rowAfter.PausedReason)
		}
		if !rowAfter.Updated.Equal(env.now()) {
			t.Errorf("Updated = %v, want %v", rowAfter.Updated, env.now())
		}
		if rowAfter.TargetHead != rowBefore.TargetHead || rowAfter.NextBase != rowBefore.NextBase || rowAfter.LastLandedHead != rowBefore.LastLandedHead {
			t.Errorf("pause changed heads: after=%+v before=%+v", rowAfter, rowBefore)
		}
		if rowAfter.ObservedAt == nil || !rowAfter.ObservedAt.Equal(observedAt) {
			t.Errorf("ObservedAt = %v, want %v", rowAfter.ObservedAt, observedAt)
		}
		if rowAfter.BrokenAt != nil || rowAfter.BrokenHead != "" || rowAfter.BrokenDetail != "" || rowAfter.FixSegmentID != nil {
			t.Errorf("pause changed breakage fields: %+v", rowAfter)
		}

		events := wi1Events(t, env, "main")
		if len(events) != 1 {
			t.Fatalf("events = %d, want 1: %+v", len(events), events)
		}
		event := events[0]
		if event.Type != "target_paused" || event.Target != "main" || !event.At.Equal(env.now()) || event.SchemaVersion != 1 {
			t.Errorf("paused event = %+v", event)
		}
		if event.Since.IsZero() || !event.Since.Equal(env.now()) || event.Reason != "GitHub incident" || event.RequestedBy != "operator/one" {
			t.Errorf("paused event payload fields = %+v", event)
		}
		if rowAfter.LastCursor != event.ID {
			t.Errorf("last_cursor = %d, want event id %d", rowAfter.LastCursor, event.ID)
		}
		payloads := wi1Payloads(t, env, "main")
		if len(payloads) != 1 {
			t.Fatalf("stored event payloads = %d, want 1", len(payloads))
		}
		payload := payloads[0]
		if payload["target"] != "main" || payload["reason"] != "GitHub incident" || payload["requested_by"] != "operator/one" {
			t.Errorf("stored payload = %#v", payload)
		}
		if payload["since"] != env.now().Format(time.RFC3339) {
			t.Errorf("stored since = %#v, want %s", payload["since"], env.now().Format(time.RFC3339))
		}
		if payload["schema_version"] != float64(1) {
			t.Errorf("stored schema_version = %#v, want 1", payload["schema_version"])
		}

		openAfter, err := env.svc.store.openSegments(env.db, env.repo, "main")
		if err != nil {
			t.Fatalf("reading open segments after pause: %v", err)
		}
		if !reflect.DeepEqual(openAfter, openBefore) {
			t.Errorf("open segments changed by pause:\nafter  %+v\nbefore %+v", openAfter, openBefore)
		}
		if openAfter[0].ID != segmentA.ID || openAfter[1].ID != segmentB.ID {
			t.Errorf("segment ids changed: %+v", openAfter)
		}
		runs, err := env.svc.store.runsForSegment(env.db, env.repo, segmentB.ID)
		if err != nil || len(runs) != 1 || runs[0].Ended != nil {
			t.Errorf("runs after pause = %+v, err=%v, want one running run", runs, err)
		}
		if actions := wi1Actions(t, env, "main"); len(actions) != 0 {
			t.Errorf("pause wrote actions: %+v", actions)
		}
		if delivered := watcher.snapshot(); len(delivered) != 1 || delivered[0].ID != event.ID || delivered[0].Type != "target_paused" {
			t.Errorf("watcher events = %+v, want the paused event", delivered)
		}
		if watcher.isClosed() {
			t.Error("watcher closed by pause")
		}
		if calls := env.gh.totalCalls(); calls != 0 {
			t.Errorf("GitHub calls = %d, want 0", calls)
		}
	})

	t.Run("reports landing_segment_id on first and repeated pause", func(t *testing.T) {
		env := wi1NewEnv(t, nil)
		env.start()
		ctx := context.Background()
		wi1SeedTarget(t, env, "integ/landing", func(row *targetRow) {
			row.TargetHead = "head-base"
			row.NextBase = "head-base"
			row.LastLandedHead = "head-base"
		})
		seg := wi1InsertSegment(t, env, segmentRow{
			Target: "integ/landing", Branch: "train/integ/landing/1", Kind: "segment", Base: "head-base", Head: "head-1",
			RequestedBy: "tester", State: "passed", AcceptedAt: env.now(),
		})
		wi1SeedPendingLand(t, env, seg)

		resp, err := env.svc.Pause(ctx, PauseRequest{Target: "integ/landing", Reason: "maintenance", RequestedBy: "ops"})
		if err != nil {
			t.Fatalf("Pause: %v", err)
		}
		if resp.State != "paused" || resp.LandingSegmentID != seg.ID {
			t.Errorf("first Pause response = %+v, want paused with landing_segment_id %d", resp, seg.ID)
		}
		repeat, err := env.svc.Pause(ctx, PauseRequest{Target: "integ/landing", Reason: "other", RequestedBy: "ops2"})
		if err != nil {
			t.Fatalf("repeat Pause: %v", err)
		}
		if repeat.State != "paused" || repeat.LandingSegmentID != seg.ID || repeat.Reason != "maintenance" || !repeat.Since.Equal(resp.Since) {
			t.Errorf("repeat Pause response = %+v, want idempotent with landing_segment_id %d", repeat, seg.ID)
		}
		if events := wi1Events(t, env, "integ/landing"); len(events) != 1 {
			t.Errorf("events = %d, want 1", len(events))
		}
	})
}

// TestPauseAlreadyPausedIsIdempotent checks a repeated pause returns the existing pause without another event or state update.
func TestPauseAlreadyPausedIsIdempotent(t *testing.T) {
	env := wi1NewEnv(t, func(cfg *Config) {
		cfg.PollInterval = 24 * time.Hour
	})
	env.start()
	ctx := context.Background()
	actor, ok := env.svc.actorByTarget("main")
	if !ok || actor == nil {
		t.Fatal("actor for main is not running")
	}
	watcher := newActorTestWatcher(10)
	if _, ok := actor.subscribeWatch(ctx, watcher); !ok {
		t.Fatal("subscribeWatch returned false")
	}

	first, err := env.svc.Pause(ctx, PauseRequest{Target: "main", Reason: "first reason", RequestedBy: "op-one"})
	if err != nil {
		t.Fatalf("first Pause: %v", err)
	}
	rowFirst := wi1LoadTarget(t, env, "main")
	eventsFirst := wi1Events(t, env, "main")
	if len(eventsFirst) != 1 {
		t.Fatalf("events after first pause = %d, want 1", len(eventsFirst))
	}

	env.clk.Advance(10 * time.Minute)
	second, err := env.svc.Pause(ctx, PauseRequest{Target: "main", Reason: "second reason", RequestedBy: "op-two"})
	if err != nil {
		t.Fatalf("second Pause: %v", err)
	}
	if second.State != "paused" || !second.Since.Equal(first.Since) || second.Reason != "first reason" {
		t.Errorf("second Pause response = %+v, want existing pause %+v", second, first)
	}
	if !second.Since.Equal(first.Since) || second.Reason != first.Reason {
		t.Errorf("second Pause = %+v, want same since and reason as %+v", second, first)
	}

	rowSecond := wi1LoadTarget(t, env, "main")
	if !rowSecond.Paused || rowSecond.PausedSince == nil || !rowSecond.PausedSince.Equal(*rowFirst.PausedSince) || rowSecond.PausedReason != "first reason" {
		t.Errorf("pause fields changed on repeat: %+v", rowSecond)
	}
	if !rowSecond.Updated.Equal(rowFirst.Updated) || rowSecond.LastCursor != rowFirst.LastCursor {
		t.Errorf("repeat pause changed updated=%v last_cursor=%d, want %v/%d", rowSecond.Updated, rowSecond.LastCursor, rowFirst.Updated, rowFirst.LastCursor)
	}
	eventsSecond := wi1Events(t, env, "main")
	if len(eventsSecond) != 1 || !reflect.DeepEqual(eventsSecond, eventsFirst) {
		t.Errorf("events after repeat = %+v, want unchanged %+v", eventsSecond, eventsFirst)
	}
	if delivered := watcher.snapshot(); len(delivered) != 1 {
		t.Errorf("watcher received %d events after repeat pause, want 1", len(delivered))
	}
	if actions := wi1Actions(t, env, "main"); len(actions) != 0 {
		t.Errorf("repeat pause wrote actions: %+v", actions)
	}
}

// TestPauseConcurrentCallsAppendSingleEvent checks concurrent pauses serialize and only the first appends an event.
func TestPauseConcurrentCallsAppendSingleEvent(t *testing.T) {
	env := wi1NewEnv(t, nil)
	env.start()
	ctx := context.Background()

	const callers = 8
	responses := make([]PauseResponse, callers)
	errs := make([]error, callers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			<-start
			responses[index], errs[index] = env.svc.Pause(ctx, PauseRequest{
				Target:      "main",
				Reason:      fmt.Sprintf("reason-%d", index),
				RequestedBy: fmt.Sprintf("op-%d", index),
			})
		}(i)
	}
	close(start)
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(wi1TestHang):
		t.Fatal("concurrent Pause calls did not finish")
	}

	winner := responses[0]
	if winner.State != "paused" || !winner.Since.Equal(env.now()) {
		t.Fatalf("first response = %+v", winner)
	}
	for i, resp := range responses {
		if errs[i] != nil {
			t.Fatalf("Pause caller %d error: %v", i, errs[i])
		}
		if resp.State != "paused" || !resp.Since.Equal(winner.Since) || resp.Reason != winner.Reason {
			t.Errorf("caller %d response = %+v, want %+v", i, resp, winner)
		}
	}

	events := wi1Events(t, env, "main")
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1: %+v", len(events), events)
	}
	if events[0].Reason != winner.Reason || !events[0].At.Equal(env.now()) {
		t.Errorf("event = %+v, want winner reason %q", events[0], winner.Reason)
	}
	row := wi1LoadTarget(t, env, "main")
	if !row.Paused || row.PausedReason != winner.Reason || row.PausedSince == nil || !row.PausedSince.Equal(env.now()) {
		t.Errorf("target row = %+v, want paused with winner reason", row)
	}
	if row.LastCursor != events[0].ID {
		t.Errorf("last_cursor = %d, want %d", row.LastCursor, events[0].ID)
	}
	if calls := env.gh.totalCalls(); calls != 0 {
		t.Errorf("GitHub calls = %d, want 0", calls)
	}
}

// TestPauseProjectIsolation checks pause events and state are isolated between two projects using the same target name.
func TestPauseProjectIsolation(t *testing.T) {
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
	ctx := context.Background()

	respA, err := svcA.Pause(ctx, PauseRequest{Target: "main", Reason: "project A", RequestedBy: "ops-a"})
	if err != nil {
		t.Fatalf("Pause A: %v", err)
	}
	if respA.State != "paused" || respA.Reason != "project A" {
		t.Errorf("Pause A response = %+v", respA)
	}
	rowA := wi1LoadTarget(t, envA, "main")
	if !rowA.Paused || rowA.PausedReason != "project A" {
		t.Errorf("project A target = %+v, want paused by project A", rowA)
	}
	if eventsA := wi1Events(t, envA, "main"); len(eventsA) != 1 || eventsA[0].Reason != "project A" {
		t.Errorf("project A events = %+v, want one project A event", eventsA)
	}
	rowB := wi1LoadTarget(t, envB, "main")
	if rowB.Paused || rowB.PausedSince != nil || rowB.PausedReason != "" {
		t.Errorf("project B target = %+v, want unpaused", rowB)
	}
	if eventsB := wi1Events(t, envB, "main"); len(eventsB) != 0 {
		t.Errorf("project B events = %+v, want none", eventsB)
	}

	_, err = svcB.Resume(ctx, ResumeRequest{Target: "main", RequestedBy: "ops-b"})
	if err == nil {
		t.Fatal("Resume B on unpaused project succeeded")
	}
	wi1AssertAppError(t, err, apperr.InvalidState, http.StatusConflict, "target is not paused", "target is not paused")

	respB, err := svcB.Pause(ctx, PauseRequest{Target: "main", Reason: "project B", RequestedBy: "ops-b"})
	if err != nil {
		t.Fatalf("Pause B: %v", err)
	}
	if respB.State != "paused" || respB.Reason != "project B" {
		t.Errorf("Pause B response = %+v", respB)
	}
	rowA = wi1LoadTarget(t, envA, "main")
	if !rowA.Paused || rowA.PausedReason != "project A" {
		t.Errorf("project A target changed after project B pause: %+v", rowA)
	}
	eventsA := wi1Events(t, envA, "main")
	if len(eventsA) != 1 || eventsA[0].Reason != "project A" {
		t.Errorf("project A events changed after project B pause: %+v", eventsA)
	}
	eventsB := wi1Events(t, envB, "main")
	if len(eventsB) != 1 || eventsB[0].Reason != "project B" {
		t.Errorf("project B events = %+v, want one project B event", eventsB)
	}
}

// TestResumeValidationAndTargetErrors checks resume request validation and target lookup failures without clearing a pause.
func TestResumeValidationAndTargetErrors(t *testing.T) {
	env := wi1NewEnv(t, nil)
	env.start()
	ctx := context.Background()

	if _, err := env.svc.Pause(ctx, PauseRequest{Target: "main", Reason: "maintenance", RequestedBy: "op"}); err != nil {
		t.Fatalf("setup Pause: %v", err)
	}
	wi1SeedTarget(t, env, "integ/valid", func(row *targetRow) {
		since := env.now()
		row.Paused = true
		row.PausedSince = &since
		row.PausedReason = "seed pause"
		row.Updated = env.now()
	})
	invalidAt := env.now().Add(-time.Minute)
	wi1SeedTarget(t, env, "integ/invalid", func(row *targetRow) {
		since := env.now()
		row.Paused = true
		row.PausedSince = &since
		row.PausedReason = "seed pause"
		row.InvalidAt = &invalidAt
	})
	mainBefore := wi1LoadTarget(t, env, "main")
	eventsBefore := wi1Events(t, env, "main")

	longASCII := strings.Repeat("a", 1025)
	longMultibyte := strings.Repeat("界", 342)
	cases := []struct {
		name       string
		req        ResumeRequest
		wantCode   apperr.Code
		wantStatus int
		wantTitle  string
		wantDetail string
		targetExt  bool
	}{
		{
			name:       "disallowed target",
			req:        ResumeRequest{Target: "feature/x", RequestedBy: "op"},
			wantCode:   apperr.InvalidArgument,
			wantStatus: 400,
			wantTitle:  "Bad Request",
			wantDetail: "target is not allowed",
			targetExt:  true,
		},
		{
			name:       "unregistered target",
			req:        ResumeRequest{Target: "integ/unknown", RequestedBy: "op"},
			wantCode:   apperr.NotFound,
			wantStatus: 404,
			wantTitle:  "target not found",
			wantDetail: "target is not registered or is invalid",
		},
		{
			name:       "invalid target",
			req:        ResumeRequest{Target: "integ/invalid", RequestedBy: "op"},
			wantCode:   apperr.NotFound,
			wantStatus: 404,
			wantTitle:  "target not found",
			wantDetail: "target is not registered or is invalid",
		},
		{
			name:       "missing requested_by",
			req:        ResumeRequest{Target: "main"},
			wantCode:   apperr.InvalidArgument,
			wantStatus: 400,
			wantTitle:  "Bad Request",
			wantDetail: "requested_by is required",
		},
		{
			name:       "blank requested_by",
			req:        ResumeRequest{Target: "main", RequestedBy: "  "},
			wantCode:   apperr.InvalidArgument,
			wantStatus: 400,
			wantTitle:  "Bad Request",
			wantDetail: "requested_by is required",
		},
		{
			name:       "requested_by over 1024 bytes",
			req:        ResumeRequest{Target: "main", RequestedBy: longASCII},
			wantCode:   apperr.InvalidArgument,
			wantStatus: 400,
			wantTitle:  "Bad Request",
			wantDetail: "requested_by must be at most 1024 bytes",
		},
		{
			name:       "multibyte requested_by over 1024 bytes",
			req:        ResumeRequest{Target: "main", RequestedBy: longMultibyte},
			wantCode:   apperr.InvalidArgument,
			wantStatus: 400,
			wantTitle:  "Bad Request",
			wantDetail: "requested_by must be at most 1024 bytes",
		},
		{
			name:       "reason over 1024 bytes",
			req:        ResumeRequest{Target: "main", Reason: longASCII, RequestedBy: "op"},
			wantCode:   apperr.InvalidArgument,
			wantStatus: 400,
			wantTitle:  "Bad Request",
			wantDetail: "reason must be at most 1024 bytes",
		},
		{
			name:       "multibyte reason over 1024 bytes",
			req:        ResumeRequest{Target: "main", Reason: longMultibyte, RequestedBy: "op"},
			wantCode:   apperr.InvalidArgument,
			wantStatus: 400,
			wantTitle:  "Bad Request",
			wantDetail: "reason must be at most 1024 bytes",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := env.svc.Resume(ctx, tc.req)
			aerr := wi1AssertAppError(t, err, tc.wantCode, tc.wantStatus, tc.wantTitle, tc.wantDetail)
			if tc.targetExt {
				ext := aerr.Extensions
				if ext["target"] != tc.req.Target {
					t.Errorf("target extension = %#v, want %q", ext["target"], tc.req.Target)
				}
				allowed, ok := ext["allowed_targets"].([]string)
				if !ok || !reflect.DeepEqual(allowed, env.cfg.AllowedTargets) {
					t.Errorf("allowed_targets extension = %#v, want %#v", ext["allowed_targets"], env.cfg.AllowedTargets)
				}
			}
		})
	}

	mainAfter := wi1LoadTarget(t, env, "main")
	if !mainAfter.Paused || mainAfter.PausedSince == nil || !mainAfter.PausedSince.Equal(*mainBefore.PausedSince) || mainAfter.PausedReason != "maintenance" {
		t.Errorf("failed resume validation changed pause fields: %+v", mainAfter)
	}
	if !mainAfter.Updated.Equal(mainBefore.Updated) {
		t.Errorf("failed resume validation changed updated: %v, want %v", mainAfter.Updated, mainBefore.Updated)
	}
	if events := wi1Events(t, env, "main"); !reflect.DeepEqual(events, eventsBefore) {
		t.Errorf("failed resume validation changed events: %+v, want %+v", events, eventsBefore)
	}
	invalidRow := wi1LoadTarget(t, env, "integ/invalid")
	if !invalidRow.Paused || invalidRow.PausedReason != "seed pause" {
		t.Errorf("failed resume on invalid target changed row: %+v", invalidRow)
	}

	emptyResp, err := env.svc.Resume(ctx, ResumeRequest{Target: "integ/valid", Reason: "", RequestedBy: "op-empty"})
	if err != nil {
		t.Fatalf("Resume with empty reason: %v", err)
	}
	if emptyResp.State != "running" {
		t.Errorf("Resume with empty reason state = %q, want running", emptyResp.State)
	}
	validRow := wi1LoadTarget(t, env, "integ/valid")
	if validRow.Paused || validRow.PausedSince != nil || validRow.PausedReason != "" {
		t.Errorf("resume did not clear pause fields: %+v", validRow)
	}
	validEvents := wi1Events(t, env, "integ/valid")
	if len(validEvents) != 1 || validEvents[0].Type != "target_resumed" || validEvents[0].RequestedBy != "op-empty" || !validEvents[0].Since.Equal(env.now()) {
		t.Errorf("events for integ/valid = %+v", validEvents)
	}
	if calls := env.gh.totalCalls(); calls != 0 {
		t.Errorf("GitHub calls = %d, want 0", calls)
	}
}

// TestResumeNotPausedInvalidState checks resuming an unpaused or broken-but-unpaused target returns invalid-state without changes.
func TestResumeNotPausedInvalidState(t *testing.T) {
	env := wi1NewEnv(t, nil)
	env.start()
	ctx := context.Background()
	wi1InsertSegment(t, env, segmentRow{
		Target: "main", Branch: "train/main/keep", Kind: "segment", Base: "base-main", Head: "head-keep",
		RequestedBy: "tester", State: "accepted", AcceptedAt: env.now(),
	})
	openBefore, openErr := env.svc.store.openSegments(env.db, env.repo, "main")
	if openErr != nil {
		t.Fatalf("reading open segments: %v", openErr)
	}
	rowBefore := wi1LoadTarget(t, env, "main")

	if _, resumeErr := env.svc.Resume(ctx, ResumeRequest{Target: "main", RequestedBy: "op"}); resumeErr == nil {
		t.Fatal("Resume on unpaused target succeeded")
	} else {
		wi1AssertAppError(t, resumeErr, apperr.InvalidState, http.StatusConflict, "target is not paused", "target is not paused")
	}

	brokenRow := rowBefore
	brokenAt := env.now().Add(-5 * time.Minute)
	brokenRow.BrokenAt = &brokenAt
	brokenRow.BrokenHead = "broken-head"
	brokenRow.BrokenDetail = "unit failed"
	brokenRow.Updated = env.now()
	if updateErr := env.svc.store.updateTarget(env.db, brokenRow); updateErr != nil {
		t.Fatalf("seeding broken target: %v", updateErr)
	}
	if _, resumeErr := env.svc.Resume(ctx, ResumeRequest{Target: "main", RequestedBy: "op"}); resumeErr == nil {
		t.Fatal("Resume on broken but unpaused target succeeded")
	} else {
		wi1AssertAppError(t, resumeErr, apperr.InvalidState, http.StatusConflict, "target is not paused", "target is not paused")
	}

	rowAfter := wi1LoadTarget(t, env, "main")
	if rowAfter.Paused || rowAfter.BrokenAt == nil || !rowAfter.BrokenAt.Equal(brokenAt) || rowAfter.BrokenHead != "broken-head" || rowAfter.BrokenDetail != "unit failed" {
		t.Errorf("resume failed-state row = %+v", rowAfter)
	}
	if events := wi1Events(t, env, "main"); len(events) != 0 {
		t.Errorf("failed resume appended events: %+v", events)
	}
	if actions := wi1Actions(t, env, "main"); len(actions) != 0 {
		t.Errorf("failed resume wrote actions: %+v", actions)
	}
	openAfter, err := env.svc.store.openSegments(env.db, env.repo, "main")
	if err != nil {
		t.Fatalf("reading open segments after failure: %v", err)
	}
	if !reflect.DeepEqual(openAfter, openBefore) {
		t.Errorf("open segments changed by failed resume: %+v", openAfter)
	}
	if calls := env.gh.totalCalls(); calls != 0 {
		t.Errorf("GitHub calls = %d, want 0", calls)
	}
}

// TestResumeClearsPauseAppendsEventAndReturnsRunning checks resume clears the pause, appends target_resumed with the original start time, and returns running.
func TestResumeClearsPauseAppendsEventAndReturnsRunning(t *testing.T) {
	env := wi1NewEnv(t, func(cfg *Config) {
		cfg.PollInterval = 24 * time.Hour
	})
	env.start()
	ctx := context.Background()
	observedAt := env.now().Add(-45 * time.Minute)
	wi1SetBaseline(t, env, "main", "head-0", observedAt)
	actor, ok := env.svc.actorByTarget("main")
	if !ok || actor == nil {
		t.Fatal("actor for main is not running")
	}
	watcher := newActorTestWatcher(10)
	if _, ok := actor.subscribeWatch(ctx, watcher); !ok {
		t.Fatal("subscribeWatch returned false")
	}

	pausedAt := env.now()
	if _, err := env.svc.Pause(ctx, PauseRequest{Target: "main", Reason: "maintenance", RequestedBy: "op-one"}); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	rowPaused := wi1LoadTarget(t, env, "main")
	env.clk.Advance(5 * time.Minute)
	resumedAt := env.now()

	resp, err := env.svc.Resume(ctx, ResumeRequest{Target: "main", Reason: "fixed", RequestedBy: "op-two"})
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if resp.State != "running" {
		t.Errorf("Resume state = %q, want running", resp.State)
	}

	rowAfter := wi1LoadTarget(t, env, "main")
	if rowAfter.Paused || rowAfter.PausedSince != nil || rowAfter.PausedReason != "" {
		t.Errorf("resume did not clear pause fields: %+v", rowAfter)
	}
	if !rowAfter.Updated.Equal(resumedAt) {
		t.Errorf("Updated = %v, want %v", rowAfter.Updated, resumedAt)
	}
	if rowAfter.TargetHead != rowPaused.TargetHead || rowAfter.NextBase != rowPaused.NextBase || rowAfter.LastLandedHead != rowPaused.LastLandedHead {
		t.Errorf("resume changed heads: after=%+v before=%+v", rowAfter, rowPaused)
	}
	if rowAfter.ObservedAt == nil || !rowAfter.ObservedAt.Equal(observedAt) {
		t.Errorf("ObservedAt = %v, want %v", rowAfter.ObservedAt, observedAt)
	}
	if rowAfter.BrokenAt != nil || rowAfter.BrokenHead != "" || rowAfter.FixSegmentID != nil {
		t.Errorf("resume changed breakage fields: %+v", rowAfter)
	}

	events := wi1Events(t, env, "main")
	if len(events) != 2 {
		t.Fatalf("events = %d, want 2: %+v", len(events), events)
	}
	if events[0].Type != "target_paused" || !events[0].At.Equal(pausedAt) {
		t.Errorf("first event = %+v, want target_paused at pause time", events[0])
	}
	resumed := events[1]
	if resumed.Type != "target_resumed" || resumed.Target != "main" || !resumed.At.Equal(resumedAt) || resumed.SchemaVersion != 1 {
		t.Errorf("resumed event = %+v", resumed)
	}
	if resumed.ID <= events[0].ID || rowAfter.LastCursor != resumed.ID {
		t.Errorf("resumed event id = %d, first id = %d, last_cursor = %d", resumed.ID, events[0].ID, rowAfter.LastCursor)
	}
	if !resumed.Since.Equal(pausedAt) || resumed.Reason != "fixed" || resumed.RequestedBy != "op-two" {
		t.Errorf("resumed event payload fields = %+v, want since %v", resumed, pausedAt)
	}
	payloads := wi1Payloads(t, env, "main")
	if len(payloads) != 2 {
		t.Fatalf("stored payloads = %d, want 2", len(payloads))
	}
	resumedPayload := payloads[1]
	if resumedPayload["target"] != "main" || resumedPayload["since"] != pausedAt.Format(time.RFC3339) || resumedPayload["reason"] != "fixed" || resumedPayload["requested_by"] != "op-two" {
		t.Errorf("resumed stored payload = %#v", resumedPayload)
	}
	if resumedPayload["schema_version"] != float64(1) {
		t.Errorf("resumed stored schema_version = %#v, want 1", resumedPayload["schema_version"])
	}

	delivered := watcher.snapshot()
	if len(delivered) != 2 || delivered[0].Type != "target_paused" || delivered[1].Type != "target_resumed" || delivered[1].ID != resumed.ID {
		t.Errorf("watcher events = %+v, want paused then resumed", delivered)
	}
	if watcher.isClosed() {
		t.Error("watcher closed by resume")
	}
	if actions := wi1Actions(t, env, "main"); len(actions) != 0 {
		t.Errorf("resume wrote actions: %+v", actions)
	}
	if calls := env.gh.totalCalls(); calls != 0 {
		t.Errorf("GitHub calls = %d, want 0", calls)
	}

	if _, err := env.svc.Resume(ctx, ResumeRequest{Target: "main", Reason: "again", RequestedBy: "op-three"}); err == nil {
		t.Fatal("second Resume on running target succeeded")
	} else {
		wi1AssertAppError(t, err, apperr.InvalidState, http.StatusConflict, "target is not paused", "target is not paused")
	}
	if eventsAfter := wi1Events(t, env, "main"); len(eventsAfter) != 2 {
		t.Errorf("events after failed second resume = %d, want 2", len(eventsAfter))
	}
}

// TestResumeBrokenTargetKeepsBreakageAndReturnsBroken checks resume clears only the manual pause and reports broken when breakage remains.
func TestResumeBrokenTargetKeepsBreakageAndReturnsBroken(t *testing.T) {
	env := wi1NewEnv(t, func(cfg *Config) {
		cfg.PollInterval = 24 * time.Hour
	})
	env.start()
	ctx := context.Background()
	wi1SetBaseline(t, env, "main", "head-0", env.now())

	pausedAt := env.now()
	if _, err := env.svc.Pause(ctx, PauseRequest{Target: "main", Reason: "incident", RequestedBy: "op-one"}); err != nil {
		t.Fatalf("Pause: %v", err)
	}

	row := wi1LoadTarget(t, env, "main")
	brokenAt := pausedAt.Add(2 * time.Minute)
	fixID := int64(77)
	row.BrokenAt = &brokenAt
	row.BrokenHead = "broken-head"
	row.BrokenDetail = "unit failed"
	row.BrokenLastPassed = "last-good"
	row.FixSegmentID = &fixID
	if err := env.svc.store.updateTarget(env.db, row); err != nil {
		t.Fatalf("seeding breakage fields: %v", err)
	}
	rowBefore := wi1LoadTarget(t, env, "main")
	env.clk.Advance(10 * time.Minute)
	resumedAt := env.now()

	resp, err := env.svc.Resume(ctx, ResumeRequest{Target: "main", Reason: "resume", RequestedBy: "op-two"})
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if resp.State != "broken" {
		t.Errorf("Resume state = %q, want broken", resp.State)
	}

	rowAfter := wi1LoadTarget(t, env, "main")
	if rowAfter.Paused || rowAfter.PausedSince != nil || rowAfter.PausedReason != "" {
		t.Errorf("resume did not clear pause fields: %+v", rowAfter)
	}
	if !rowAfter.Updated.Equal(resumedAt) {
		t.Errorf("Updated = %v, want %v", rowAfter.Updated, resumedAt)
	}
	if rowAfter.BrokenAt == nil || !rowAfter.BrokenAt.Equal(brokenAt) || rowAfter.BrokenHead != "broken-head" || rowAfter.BrokenDetail != "unit failed" || rowAfter.BrokenLastPassed != "last-good" {
		t.Errorf("resume changed breakage fields: %+v, want %+v", rowAfter, rowBefore)
	}
	if rowAfter.FixSegmentID == nil || *rowAfter.FixSegmentID != fixID {
		t.Errorf("FixSegmentID = %v, want %d", rowAfter.FixSegmentID, fixID)
	}
	if rowAfter.TargetHead != rowBefore.TargetHead || rowAfter.NextBase != rowBefore.NextBase || rowAfter.LastLandedHead != rowBefore.LastLandedHead {
		t.Errorf("resume changed heads: after=%+v before=%+v", rowAfter, rowBefore)
	}

	events := wi1Events(t, env, "main")
	if len(events) != 2 {
		t.Fatalf("events = %d, want pause and resume only: %+v", len(events), events)
	}
	resumed := events[1]
	if resumed.Type != "target_resumed" || !resumed.At.Equal(resumedAt) || !resumed.Since.Equal(pausedAt) || resumed.Reason != "resume" || resumed.RequestedBy != "op-two" {
		t.Errorf("resumed event = %+v", resumed)
	}
	for _, event := range events {
		if event.Type == "target_breakage_closed" {
			t.Errorf("resume appended a breakage closed event: %+v", event)
		}
	}
	if actions := wi1Actions(t, env, "main"); len(actions) != 0 {
		t.Errorf("resume wrote actions: %+v", actions)
	}
	if calls := env.gh.totalCalls(); calls != 0 {
		t.Errorf("GitHub calls = %d, want 0", calls)
	}
}

// TestPauseContextEndedReturnsBase500 checks that a canceled or expired context returns the base 500 problem.
func TestPauseContextEndedReturnsBase500(t *testing.T) {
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
			ctx, cancel := tc.ctx()
			defer cancel()
			_, err := env.svc.Pause(ctx, PauseRequest{Target: "main", RequestedBy: "op"})
			if err == nil {
				t.Fatal("Pause with an ended context succeeded")
			}
			aerr := wi1AssertAppError(t, err, apperr.Internal, http.StatusInternalServerError, "Internal Server Error", "internal server error")
			if len(aerr.Extensions) != 0 || len(aerr.Headers) != 0 {
				t.Errorf("base 500 error metadata = %v/%v, want none", aerr.Extensions, aerr.Headers)
			}
		})
	}
}

// TestPauseResumeFieldByteBoundaries checks 1024-byte requested_by and reason limits for Pause and Resume.
func TestPauseResumeFieldByteBoundaries(t *testing.T) {
	env := wi1NewEnv(t, nil)
	env.start()
	ctx := context.Background()

	limitASCII := strings.Repeat("a", 1024)
	limitMultibyte := strings.Repeat("界", 341) + "a"
	overASCII := strings.Repeat("a", 1025)
	overMultibyte := strings.Repeat("界", 341) + "ab"

	mainBefore := wi1LoadTarget(t, env, "main")
	pauseRejected := []struct {
		name       string
		req        PauseRequest
		wantDetail string
	}{
		{"requested_by over 1024 ASCII bytes", PauseRequest{Target: "main", Reason: "r", RequestedBy: overASCII}, "requested_by must be at most 1024 bytes"},
		{"requested_by over 1024 multibyte bytes", PauseRequest{Target: "main", Reason: "r", RequestedBy: overMultibyte}, "requested_by must be at most 1024 bytes"},
		{"reason over 1024 ASCII bytes", PauseRequest{Target: "main", Reason: overASCII, RequestedBy: "op"}, "reason must be at most 1024 bytes"},
		{"reason over 1024 multibyte bytes", PauseRequest{Target: "main", Reason: overMultibyte, RequestedBy: "op"}, "reason must be at most 1024 bytes"},
	}
	for _, tc := range pauseRejected {
		t.Run("pause rejects "+tc.name, func(t *testing.T) {
			_, err := env.svc.Pause(ctx, tc.req)
			wi1AssertAppError(t, err, apperr.InvalidArgument, http.StatusBadRequest, "Bad Request", tc.wantDetail)
		})
	}
	mainAfterRejects := wi1LoadTarget(t, env, "main")
	if mainAfterRejects.Paused || mainAfterRejects.PausedSince != nil || mainAfterRejects.PausedReason != "" || !mainAfterRejects.Updated.Equal(mainBefore.Updated) {
		t.Errorf("rejected pause changed target: %+v", mainAfterRejects)
	}
	if events := wi1Events(t, env, "main"); len(events) != 0 {
		t.Errorf("rejected pause appended events: %+v", events)
	}

	resp, err := env.svc.Pause(ctx, PauseRequest{Target: "main", Reason: limitASCII, RequestedBy: limitASCII})
	if err != nil {
		t.Fatalf("Pause with 1024-byte fields: %v", err)
	}
	if resp.State != "paused" || resp.Reason != limitASCII {
		t.Errorf("Pause at limit response = %+v", resp)
	}
	events := wi1Events(t, env, "main")
	if len(events) != 1 || events[0].RequestedBy != limitASCII || events[0].Reason != limitASCII {
		t.Fatalf("events after pause at limit = %+v, want one event with 1024-byte fields", events)
	}
	pausedRow := wi1LoadTarget(t, env, "main")

	resumeRejected := []struct {
		name       string
		req        ResumeRequest
		wantDetail string
	}{
		{"requested_by over 1024 ASCII bytes", ResumeRequest{Target: "main", RequestedBy: overASCII}, "requested_by must be at most 1024 bytes"},
		{"requested_by over 1024 multibyte bytes", ResumeRequest{Target: "main", RequestedBy: overMultibyte}, "requested_by must be at most 1024 bytes"},
		{"reason over 1024 ASCII bytes", ResumeRequest{Target: "main", Reason: overASCII, RequestedBy: "op"}, "reason must be at most 1024 bytes"},
		{"reason over 1024 multibyte bytes", ResumeRequest{Target: "main", Reason: overMultibyte, RequestedBy: "op"}, "reason must be at most 1024 bytes"},
	}
	for _, tc := range resumeRejected {
		t.Run("resume rejects "+tc.name, func(t *testing.T) {
			_, resumeErr := env.svc.Resume(ctx, tc.req)
			wi1AssertAppError(t, resumeErr, apperr.InvalidArgument, http.StatusBadRequest, "Bad Request", tc.wantDetail)
		})
	}
	rowAfterResumeRejects := wi1LoadTarget(t, env, "main")
	if !rowAfterResumeRejects.Paused || rowAfterResumeRejects.PausedSince == nil || !rowAfterResumeRejects.PausedSince.Equal(*pausedRow.PausedSince) || rowAfterResumeRejects.PausedReason != limitASCII || !rowAfterResumeRejects.Updated.Equal(pausedRow.Updated) {
		t.Errorf("rejected resume changed target: %+v", rowAfterResumeRejects)
	}
	if got := wi1Events(t, env, "main"); !reflect.DeepEqual(got, events) {
		t.Errorf("rejected resume changed events: %+v, want %+v", got, events)
	}

	resumeResp, err := env.svc.Resume(ctx, ResumeRequest{Target: "main", Reason: limitMultibyte, RequestedBy: limitMultibyte})
	if err != nil {
		t.Fatalf("Resume with 1024-byte fields: %v", err)
	}
	if resumeResp.State != "running" {
		t.Errorf("Resume at limit state = %q, want running", resumeResp.State)
	}
	events = wi1Events(t, env, "main")
	if len(events) != 2 || events[1].Type != "target_resumed" || events[1].RequestedBy != limitMultibyte || events[1].Reason != limitMultibyte {
		t.Fatalf("events after resume at limit = %+v, want target_resumed with 1024-byte fields", events)
	}

	if _, pauseErr := env.svc.Pause(ctx, PauseRequest{Target: "main", Reason: limitMultibyte, RequestedBy: limitMultibyte}); pauseErr != nil {
		t.Fatalf("Pause with 1024-byte multibyte fields: %v", pauseErr)
	}
	resumeResp, err = env.svc.Resume(ctx, ResumeRequest{Target: "main", RequestedBy: limitASCII})
	if err != nil {
		t.Fatalf("Resume with optional empty reason: %v", err)
	}
	if resumeResp.State != "running" {
		t.Errorf("Resume with optional empty reason state = %q, want running", resumeResp.State)
	}
	events = wi1Events(t, env, "main")
	if len(events) != 4 || events[3].Type != "target_resumed" || events[3].RequestedBy != limitASCII || events[3].Reason != "" {
		t.Errorf("events after optional-reason resume = %+v, want target_resumed with empty reason", events)
	}
	if calls := env.gh.totalCalls(); calls != 0 {
		t.Errorf("GitHub calls = %d, want 0", calls)
	}
}
