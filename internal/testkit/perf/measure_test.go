package perf

import (
	"errors"
	"fmt"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	wantWarmups = 5
	wantRuns    = 200
	wantCalls   = wantWarmups + wantRuns
)

type measureCaptureTB struct {
	testing.TB

	mu       sync.Mutex
	failed   bool
	logs     []string
	messages []string
}

func (c *measureCaptureTB) Helper() {}

func (c *measureCaptureTB) record(message string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failed = true
	c.messages = append(c.messages, message)
}

func (c *measureCaptureTB) Error(args ...any) {
	c.record(fmt.Sprint(args...))
}

func (c *measureCaptureTB) Errorf(format string, args ...any) {
	c.record(fmt.Sprintf(format, args...))
}

func (c *measureCaptureTB) Fail() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failed = true
}

func (c *measureCaptureTB) FailNow() {
	c.Fail()
	runtime.Goexit()
}

func (c *measureCaptureTB) Fatal(args ...any) {
	c.record(fmt.Sprint(args...))
	runtime.Goexit()
}

func (c *measureCaptureTB) Fatalf(format string, args ...any) {
	c.record(fmt.Sprintf(format, args...))
	runtime.Goexit()
}

func (c *measureCaptureTB) Failed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.failed
}

func (c *measureCaptureTB) Log(args ...any) {
	c.Logf("%s", fmt.Sprint(args...))
}

func (c *measureCaptureTB) Logf(format string, args ...any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.logs = append(c.logs, fmt.Sprintf(format, args...))
}

func (c *measureCaptureTB) messageText() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Join(c.messages, "\n")
}

func (c *measureCaptureTB) logText() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Join(c.logs, "\n")
}

func runMeasureCapture(t *testing.T, fn func(testing.TB)) *measureCaptureTB {
	t.Helper()
	capture := &measureCaptureTB{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn(capture)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("captured Measure call did not return")
	}
	return capture
}

var measureStatsPattern = regexp.MustCompile(`P50=([^ ]+) P95=([^ ]+) max=([^ ]+) limit=([^ ]+)`)

type measureStats struct {
	p50, p95, maximum, limit time.Duration
}

func parseMeasureStats(t *testing.T, logs string) measureStats {
	t.Helper()
	match := measureStatsPattern.FindStringSubmatch(logs)
	if match == nil {
		t.Fatalf("Measure logs %q do not contain P50, P95, max and limit", logs)
	}
	parse := func(field, value string) time.Duration {
		d, err := time.ParseDuration(value)
		if err != nil {
			t.Fatalf("parsing Measure %s %q: %v", field, value, err)
		}
		return d
	}
	return measureStats{
		p50:     parse("P50", match[1]),
		p95:     parse("P95", match[2]),
		maximum: parse("max", match[3]),
		limit:   parse("limit", match[4]),
	}
}

// TestMeasureFailsWhenP95ExceedsLimit checks that ten percent of timed runs
// over the limit leave P50 under the limit and fail Measure on P95.
func TestMeasureFailsWhenP95ExceedsLimit(t *testing.T) {
	const limit = 5 * time.Millisecond
	calls := 0
	capture := runMeasureCapture(t, func(tb testing.TB) {
		Measure(tb, "slow-tail", limit, func() error {
			calls++
			if calls > wantWarmups && (calls-wantWarmups)%10 == 0 {
				time.Sleep(20 * time.Millisecond)
			}
			return nil
		})
	})
	if !capture.Failed() {
		t.Fatal("Measure did not fail when P95 exceeded the limit")
	}
	if calls != wantCalls {
		t.Fatalf("do called %d times, want %d", calls, wantCalls)
	}
	stats := parseMeasureStats(t, capture.logText())
	if stats.p50 >= limit || stats.p95 <= limit {
		t.Fatalf("P50=%s limit=%s P95=%s, want P50 < limit < P95", stats.p50, limit, stats.p95)
	}
	if stats.maximum < 20*time.Millisecond || stats.maximum < stats.p95 {
		t.Fatalf("max=%s P95=%s, want the 20ms slow call as maximum and max at least P95",
			stats.maximum, stats.p95)
	}
	message := capture.messageText()
	if !strings.Contains(message, "slow-tail") || !strings.Contains(message, "P95") || !strings.Contains(message, "exceeds limit") {
		t.Fatalf("failure message = %q, want the name, P95 and limit", message)
	}
}

// TestPercentileKnownDurations checks the P50, P95 and maximum ranks on known
// sorted durations.
func TestPercentileKnownDurations(t *testing.T) {
	durations := make([]time.Duration, 200)
	for i := range durations {
		durations[i] = time.Duration(i+1) * time.Millisecond
	}
	if got := percentile(durations, 0.50); got != 100*time.Millisecond {
		t.Fatalf("P50 = %s, want 100ms", got)
	}
	if got := percentile(durations, 0.95); got != 190*time.Millisecond {
		t.Fatalf("P95 = %s, want 190ms", got)
	}
	if got := durations[len(durations)-1]; got != 200*time.Millisecond {
		t.Fatalf("max = %s, want 200ms", got)
	}
}

// TestMeasureFailsWhenDoReturnsError checks that an error from do fails the
// measurement during both warmup and timed runs.
func TestMeasureFailsWhenDoReturnsError(t *testing.T) {
	for _, tc := range []struct {
		name      string
		failOn    int
		wantPhase string
	}{
		{name: "warmup", failOn: 2, wantPhase: "warmup 2"},
		{name: "measured", failOn: 8, wantPhase: "run 3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			capture := runMeasureCapture(t, func(tb testing.TB) {
				Measure(tb, "failing", time.Second, func() error {
					calls++
					if calls == tc.failOn {
						return errors.New("boom")
					}
					return nil
				})
			})
			if !capture.Failed() {
				t.Fatal("Measure did not fail when do returned an error")
			}
			if calls != tc.failOn {
				t.Fatalf("do called %d times, want it to stop at %d", calls, tc.failOn)
			}
			message := capture.messageText()
			if !strings.Contains(message, "failing") || !strings.Contains(message, "boom") || !strings.Contains(message, tc.wantPhase) {
				t.Fatalf("failure message = %q, want the name, error and %q", message, tc.wantPhase)
			}
		})
	}
}

// TestMeasurePassesAndLogsStats checks that Measure completes all warmup and
// timed runs and logs the P50, P95 and maximum durations when under the limit.
func TestMeasurePassesAndLogsStats(t *testing.T) {
	calls := 0
	capture := runMeasureCapture(t, func(tb testing.TB) {
		Measure(tb, "fast", time.Second, func() error {
			calls++
			return nil
		})
	})
	if capture.Failed() {
		t.Fatalf("Measure failed: %s", capture.messageText())
	}
	if calls != wantCalls {
		t.Fatalf("do called %d times, want %d", calls, wantCalls)
	}
	logs := capture.logText()
	for _, want := range []string{"fast", "P50=", "P95=", "max="} {
		if !strings.Contains(logs, want) {
			t.Fatalf("Measure logs = %q, want %q", logs, want)
		}
	}
	_ = parseMeasureStats(t, logs)
}

// TestMeasureExcludesWarmupDurations checks that slow warmup calls do not
// appear in the measured maximum or make Measure fail.
func TestMeasureExcludesWarmupDurations(t *testing.T) {
	const (
		limit = 10 * time.Millisecond
		warm  = 40 * time.Millisecond
	)
	calls := 0
	capture := runMeasureCapture(t, func(tb testing.TB) {
		Measure(tb, "warmup", limit, func() error {
			calls++
			if calls <= wantWarmups {
				time.Sleep(warm)
			}
			return nil
		})
	})
	if capture.Failed() {
		t.Fatalf("Measure failed because of warmup durations: %s", capture.messageText())
	}
	if calls != wantCalls {
		t.Fatalf("do called %d times, want %d", calls, wantCalls)
	}
	stats := parseMeasureStats(t, capture.logText())
	if stats.maximum >= 30*time.Millisecond {
		t.Fatalf("measured max = %s, includes %s warmup durations", stats.maximum, warm)
	}
}

// TestMeasureFailFastStopsAfterWarmups checks that a median warmup over three
// times the limit fails MeasureFailFast after the five warmups, naming that
// median, while a median under that factor still runs the timed runs.
func TestMeasureFailFastStopsAfterWarmups(t *testing.T) {
	const limit = 10 * time.Millisecond
	calls := 0
	capture := runMeasureCapture(t, func(tb testing.TB) {
		MeasureFailFast(tb, "slow", limit, func() error {
			calls++
			time.Sleep(40 * time.Millisecond)
			return nil
		})
	})
	if !capture.Failed() {
		t.Fatal("MeasureFailFast did not fail when the warmup median exceeded three times the limit")
	}
	if calls != wantWarmups {
		t.Fatalf("do called %d times, want %d warmups only", calls, wantWarmups)
	}
	message := capture.messageText()
	if !strings.Contains(message, "slow") || !strings.Contains(message, "warmup median") ||
		!strings.Contains(message, "exceeds 3 times limit 10ms") {
		t.Fatalf("failure message = %q, want the name, the warmup median and the limit", message)
	}

	calls = 0
	capture = runMeasureCapture(t, func(tb testing.TB) {
		MeasureFailFast(tb, "fast", limit, func() error {
			calls++
			return nil
		})
	})
	if capture.Failed() {
		t.Fatalf("MeasureFailFast failed on fast calls: %s", capture.messageText())
	}
	if calls != wantCalls {
		t.Fatalf("do called %d times, want %d", calls, wantCalls)
	}
}
