package metrics_test

import (
	"context"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/metrics"
)

type waitTestContextKey struct{}

func TestWaitMeterSequentialConcurrentNilAndContext(t *testing.T) {
	t.Run("sequential", func(t *testing.T) {
		w := metrics.NewWaitMeter()
		if got := w.Total(); got != 0 {
			t.Fatalf("initial total = %v, want 0", got)
		}
		durations := []time.Duration{150 * time.Millisecond, 250 * time.Millisecond, time.Nanosecond, 2 * time.Hour}
		var want time.Duration
		for _, d := range durations {
			w.AddWait(d)
			want += d
			if got := w.Total(); got != want {
				t.Errorf("total after %v = %v, want %v", d, got, want)
			}
		}
		if got := w.Total(); got != want {
			t.Fatalf("final total = %v, want %v", got, want)
		}
	})

	t.Run("concurrent", func(t *testing.T) {
		w := metrics.NewWaitMeter()
		const (
			writers       = 8
			addsPerWriter = 100
			readers       = 4
		)
		unit := 3 * time.Millisecond
		stop := make(chan struct{})
		var readerWG sync.WaitGroup
		for range readers {
			readerWG.Add(1)
			go func() {
				defer readerWG.Done()
				for {
					select {
					case <-stop:
						return
					default:
						_ = w.Total()
						ctx := metrics.WithWaitMeter(context.Background(), w)
						if metrics.WaitMeterFrom(ctx) != w {
							t.Error("context lookup lost the wait meter")
						}
						runtime.Gosched()
					}
				}
			}()
		}
		var writersWG sync.WaitGroup
		for range writers {
			writersWG.Add(1)
			go func() {
				defer writersWG.Done()
				for range addsPerWriter {
					w.AddWait(unit)
				}
			}()
		}
		writersWG.Wait()
		close(stop)
		readerWG.Wait()
		want := time.Duration(writers*addsPerWriter) * unit
		if got := w.Total(); got != want {
			t.Fatalf("total = %v, want %v", got, want)
		}
	})

	t.Run("context-and-shadowing", func(t *testing.T) {
		var nilCtx context.Context
		if got := metrics.WaitMeterFrom(nilCtx); got != nil {
			t.Fatalf("WaitMeterFrom(nil context) = %v, want nil", got)
		}
		base := context.Background()
		if got := metrics.WaitMeterFrom(base); got != nil {
			t.Fatalf("WaitMeterFrom(background) = %v, want nil", got)
		}
		w := metrics.NewWaitMeter()
		parent := metrics.WithWaitMeter(base, w)
		if got := metrics.WaitMeterFrom(parent); got != w {
			t.Fatalf("WaitMeterFrom(parent) = %p, want %p", got, w)
		}
		ctx, cancel := context.WithCancel(parent)
		defer cancel()
		ctx = context.WithValue(ctx, waitTestContextKey{}, "value")
		if got := metrics.WaitMeterFrom(ctx); got != w {
			t.Fatalf("WaitMeterFrom(derived) = %p, want %p", got, w)
		}
		shadowed := metrics.WithWaitMeter(ctx, nil)
		if got := metrics.WaitMeterFrom(shadowed); got != nil {
			t.Fatalf("WaitMeterFrom(shadowed) = %p, want nil", got)
		}
		if got := metrics.WaitMeterFrom(metrics.WithWaitMeter(shadowed, nil)); got != nil {
			t.Fatalf("WaitMeterFrom(re-shadowed) = %p, want nil", got)
		}
		if got := metrics.WaitMeterFrom(parent); got != w {
			t.Fatalf("parent meter changed after shadowing: %p, want %p", got, w)
		}
		other := metrics.NewWaitMeter()
		if got := metrics.WaitMeterFrom(metrics.WithWaitMeter(shadowed, other)); got != other {
			t.Fatalf("WaitMeterFrom(restored) = %p, want %p", got, other)
		}
		cancel()
		if got := metrics.WaitMeterFrom(ctx); got != w {
			t.Fatalf("WaitMeterFrom(cancelled context) = %p, want %p", got, w)
		}
	})

	t.Run("nil-receiver", func(t *testing.T) {
		var w *metrics.WaitMeter
		w.AddWait(time.Second)
		if got := w.Total(); got != 0 {
			t.Fatalf("nil Total() = %v, want 0", got)
		}
	})
}
