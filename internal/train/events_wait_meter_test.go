package train

import (
	"context"
	"slices"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/vislake/speed/pkg/core/coretest"

	"github.com/wangzw/devflow/internal/metrics"
)

func eventsWaitAsync(t *testing.T, svc *Service, ctx context.Context, req EventsQuery) <-chan eventsTestResult {
	t.Helper()
	ch := make(chan eventsTestResult, 1)
	go func() {
		resp, err := svc.ReadEvents(ctx, req)
		ch <- eventsTestResult{resp: resp, err: err}
	}()
	return ch
}

func TestEventsWaitTimeoutAndMeter(t *testing.T) {
	t.Run("fake clock timeout", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		meter := metrics.NewWaitMeter()
		ctx, cancel := context.WithTimeout(metrics.WithWaitMeter(context.Background(), meter), eventsTestHangTimeout)
		defer cancel()
		ch := eventsWaitAsync(t, env.svc, ctx, EventsQuery{Target: "main", Wait: 30 * time.Second})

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
		if got, want := meter.Total(), 30*time.Second; got != want {
			t.Errorf("meter total = %v, want %v", got, want)
		}
	})

	t.Run("real clock timeout", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		env.svc.clock = nil
		meter := metrics.NewWaitMeter()
		ctx := metrics.WithWaitMeter(context.Background(), meter)

		resp, err := env.svc.ReadEvents(ctx, EventsQuery{Target: "main", Wait: time.Second})
		if err != nil {
			t.Fatalf("Events wait timeout: %v", err)
		}
		if len(resp.Events) != 0 || resp.HasMore {
			t.Errorf("timeout response = %+v, want empty", resp)
		}
		if got := meter.Total(); got < 900*time.Millisecond || got > coretest.Scale(3*time.Second) {
			t.Errorf("meter total = %v, want about 1s", got)
		}
	})
}

func TestEventsWaitWakesOnCommitAndAccumulates(t *testing.T) {
	env := newEventsTestEnv(t, nil)
	meter := metrics.NewWaitMeter()

	ctx1, cancel1 := context.WithTimeout(metrics.WithWaitMeter(context.Background(), meter), eventsTestHangTimeout)
	defer cancel1()
	ch := eventsWaitAsync(t, env.svc, ctx1, EventsQuery{Target: "main", Wait: 30 * time.Second})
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
	if got, want := meter.Total(), 5*time.Second; got != want {
		t.Errorf("meter total after first wait = %v, want %v", got, want)
	}

	ctx2, cancel2 := context.WithTimeout(metrics.WithWaitMeter(context.Background(), meter), eventsTestHangTimeout)
	defer cancel2()
	since := result.resp.NextCursor
	ch = eventsWaitAsync(t, env.svc, ctx2, EventsQuery{
		Target: "main",
		Since:  &since,
		Wait:   30 * time.Second,
	})
	if d := env.clk.waitForAfter(t); d != 30*time.Second {
		t.Fatalf("second wait timer = %v, want 30s", d)
	}
	env.clk.Advance(7 * time.Second)
	committed = eventsTestCommit(t, env, eventsTestDraft(env.clk.Now(), "woke-again"))
	result = eventsTestWaitResult(t, ch)
	if result.err != nil {
		t.Fatalf("second Events after commit: %v", result.err)
	}
	if len(result.resp.Events) != 1 || result.resp.Events[0].ID != committed[0].ID {
		t.Fatalf("second response events = %+v, want committed event %d", result.resp.Events, committed[0].ID)
	}
	if got, want := meter.Total(), 12*time.Second; got != want {
		t.Errorf("meter total after second wait = %v, want %v", got, want)
	}
}

func TestEventsWaitContextCancelAccumulatesMeter(t *testing.T) {
	env := newEventsTestEnv(t, nil)
	meter := metrics.NewWaitMeter()
	ctx, cancel := context.WithCancel(metrics.WithWaitMeter(context.Background(), meter))
	defer cancel()
	ch := eventsWaitAsync(t, env.svc, ctx, EventsQuery{Target: "main", Wait: 30 * time.Second})

	env.clk.waitForAfter(t)
	env.clk.Advance(2 * time.Second)
	cancel()
	result := eventsTestWaitResult(t, ch)
	eventsTestRequireBaseProblem(t, result.err)
	if got, want := meter.Total(), 2*time.Second; got != want {
		t.Errorf("meter total = %v, want %v", got, want)
	}
}

func TestEventsWaitDeadlineExceededAccumulatesMeter(t *testing.T) {
	env := newEventsTestEnv(t, nil)
	meter := metrics.NewWaitMeter()
	ctx := newEventsTestDeadlineContext(metrics.WithWaitMeter(context.Background(), meter))
	ch := eventsWaitAsync(t, env.svc, ctx, EventsQuery{Target: "main", Wait: 30 * time.Second})

	env.clk.waitForAfter(t)
	env.clk.Advance(2 * time.Second)
	ctx.expire(context.DeadlineExceeded)
	result := eventsTestWaitResult(t, ch)
	eventsTestRequireBaseProblem(t, result.err)
	if got, want := meter.Total(), 2*time.Second; got != want {
		t.Errorf("meter total = %v, want %v", got, want)
	}
}

func TestEventsNoWaitDoesNotRecordMeter(t *testing.T) {
	t.Run("immediate events", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		seeded := eventsTestSeed(t, env, 2)
		meter := metrics.NewWaitMeter()
		ctx := metrics.WithWaitMeter(context.Background(), meter)

		resp, err := env.svc.ReadEvents(ctx, EventsQuery{Target: "main", Since: readEventsInt64Ptr(0), Wait: 30 * time.Second})
		if err != nil {
			t.Fatalf("Events: %v", err)
		}
		if got, want := eventsTestIDs(resp.Events), eventsTestIDs(seeded); !slices.Equal(got, want) {
			t.Errorf("events ids = %v, want %v", got, want)
		}
		if got := meter.Total(); got != 0 {
			t.Errorf("meter total = %v, want 0", got)
		}
	})

	t.Run("zero wait", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		meter := metrics.NewWaitMeter()
		ctx := metrics.WithWaitMeter(context.Background(), meter)

		resp, err := env.svc.ReadEvents(ctx, EventsQuery{Target: "main"})
		if err != nil {
			t.Fatalf("Events: %v", err)
		}
		if len(resp.Events) != 0 || resp.HasMore {
			t.Errorf("response = %+v, want empty", resp)
		}
		if got := meter.Total(); got != 0 {
			t.Errorf("meter total = %v, want 0", got)
		}
	})

	t.Run("parameter error", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		meter := metrics.NewWaitMeter()
		ctx := metrics.WithWaitMeter(context.Background(), meter)

		_, err := env.svc.ReadEvents(ctx, EventsQuery{Target: "main", Wait: 31 * time.Second})
		code, status, _ := eventsTestProblem(t, err)
		if code != "urn:devflow:invalid-argument" || status != 400 {
			t.Fatalf("error = %s status %d, want invalid-argument 400", code, status)
		}
		if got := meter.Total(); got != 0 {
			t.Errorf("meter total = %v, want 0", got)
		}
	})

	t.Run("first read failure", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		if err := env.db.Exec("DROP TABLE train_events").Error; err != nil {
			t.Fatalf("dropping train_events: %v", err)
		}
		meter := metrics.NewWaitMeter()
		ctx := metrics.WithWaitMeter(context.Background(), meter)

		_, err := env.svc.ReadEvents(ctx, EventsQuery{Target: "main", Wait: 30 * time.Second})
		eventsTestRequireBaseProblem(t, err)
		if got := meter.Total(); got != 0 {
			t.Errorf("meter total = %v, want 0", got)
		}
	})
}

func TestEventsNilMeterAndNilContextSafe(t *testing.T) {
	t.Run("nil context", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		seeded := eventsTestSeed(t, env, 1)

		var nilCtx context.Context
		resp, err := env.svc.ReadEvents(nilCtx, EventsQuery{Target: "main", Since: readEventsInt64Ptr(0), Wait: 30 * time.Second})
		if err != nil {
			t.Fatalf("Events with nil context: %v", err)
		}
		if got, want := eventsTestIDs(resp.Events), eventsTestIDs(seeded); !slices.Equal(got, want) {
			t.Errorf("events ids = %v, want %v", got, want)
		}

		resp, err = env.svc.ReadEvents(nilCtx, EventsQuery{Target: "main"})
		if err != nil {
			t.Fatalf("Events with nil context and zero wait: %v", err)
		}
		if len(resp.Events) != 0 || resp.HasMore {
			t.Errorf("response = %+v, want empty", resp)
		}
	})

	t.Run("no meter", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		ctx, cancel := context.WithTimeout(context.Background(), eventsTestHangTimeout)
		defer cancel()
		ch := eventsWaitAsync(t, env.svc, ctx, EventsQuery{Target: "main", Wait: 30 * time.Second})

		env.clk.waitForAfter(t)
		env.clk.Advance(30 * time.Second)
		result := eventsTestWaitResult(t, ch)
		if result.err != nil {
			t.Fatalf("Events without meter: %v", result.err)
		}
		if len(result.resp.Events) != 0 || result.resp.HasMore {
			t.Errorf("response = %+v, want empty", result.resp)
		}
	})

	t.Run("nil meter shadows outer meter", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		outer := metrics.NewWaitMeter()
		ctx, cancel := context.WithTimeout(
			metrics.WithWaitMeter(metrics.WithWaitMeter(context.Background(), outer), nil),
			eventsTestHangTimeout,
		)
		defer cancel()
		ch := eventsWaitAsync(t, env.svc, ctx, EventsQuery{Target: "main", Wait: 30 * time.Second})

		env.clk.waitForAfter(t)
		env.clk.Advance(30 * time.Second)
		result := eventsTestWaitResult(t, ch)
		if result.err != nil {
			t.Fatalf("Events with nil meter: %v", result.err)
		}
		if len(result.resp.Events) != 0 || result.resp.HasMore {
			t.Errorf("response = %+v, want empty", result.resp)
		}
		if got := outer.Total(); got != 0 {
			t.Errorf("outer meter total = %v, want 0", got)
		}
	})
}

func TestEventsWaitMeterOnlyWithExplicitContextMeter(t *testing.T) {
	t.Run("plain context matches explicit meter response", func(t *testing.T) {
		plainEnv := newEventsTestEnv(t, nil)
		plainCtx, plainCancel := context.WithTimeout(context.Background(), eventsTestHangTimeout)
		defer plainCancel()
		plainCh := eventsWaitAsync(t, plainEnv.svc, plainCtx, EventsQuery{Target: "main", Wait: 5 * time.Second})
		plainEnv.clk.waitForAfter(t)
		plainEnv.clk.Advance(5 * time.Second)
		plainResult := eventsTestWaitResult(t, plainCh)

		meterEnv := newEventsTestEnv(t, nil)
		meter := metrics.NewWaitMeter()
		meterCtx, meterCancel := context.WithTimeout(metrics.WithWaitMeter(context.Background(), meter), eventsTestHangTimeout)
		defer meterCancel()
		meterCh := eventsWaitAsync(t, meterEnv.svc, meterCtx, EventsQuery{Target: "main", Wait: 5 * time.Second})
		meterEnv.clk.waitForAfter(t)
		meterEnv.clk.Advance(5 * time.Second)
		meterResult := eventsTestWaitResult(t, meterCh)

		if plainResult.err != nil || meterResult.err != nil {
			t.Fatalf("errors = plain %v, meter %v", plainResult.err, meterResult.err)
		}
		if plainResult.resp.NextCursor != meterResult.resp.NextCursor ||
			plainResult.resp.HasMore != meterResult.resp.HasMore ||
			len(plainResult.resp.Events) != len(meterResult.resp.Events) {
			t.Errorf("responses differ: plain %+v, meter %+v", plainResult.resp, meterResult.resp)
		}
		if got, want := meter.Total(), 5*time.Second; got != want {
			t.Errorf("meter total = %v, want %v", got, want)
		}
	})

	t.Run("innermost meter receives wait", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		outer := metrics.NewWaitMeter()
		inner := metrics.NewWaitMeter()
		ctx, cancel := context.WithTimeout(
			metrics.WithWaitMeter(metrics.WithWaitMeter(context.Background(), outer), inner),
			eventsTestHangTimeout,
		)
		defer cancel()
		ch := eventsWaitAsync(t, env.svc, ctx, EventsQuery{Target: "main", Wait: 5 * time.Second})

		env.clk.waitForAfter(t)
		env.clk.Advance(5 * time.Second)
		result := eventsTestWaitResult(t, ch)
		if result.err != nil {
			t.Fatalf("Events: %v", result.err)
		}
		if got, want := inner.Total(), 5*time.Second; got != want {
			t.Errorf("inner meter total = %v, want %v", got, want)
		}
		if got := outer.Total(); got != 0 {
			t.Errorf("outer meter total = %v, want 0", got)
		}
	})
}
