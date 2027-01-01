package perf

import (
	"math"
	"sort"
	"testing"
	"time"
)

const (
	measureWarmups = 5
	measureRuns    = 200
)

// failFastFactor is how many times the limit the median warmup duration may
// reach before MeasureFailFast stops without timing the measured runs.
const failFastFactor = 3

// Measure runs do five times to warm up and then two hundred timed runs. It
// logs the P50, P95 and maximum durations under name and fails t when do
// returns an error or when P95 exceeds limit.
func Measure(t testing.TB, name string, limit time.Duration, do func() error) {
	t.Helper()
	measure(t, name, limit, false, do)
}

// MeasureFailFast is Measure that also fails right after the warmups, without
// the timed runs, when their median duration exceeds three times limit. It
// keeps a measurement whose every run takes far longer than the limit from
// running until the test times out.
func MeasureFailFast(t testing.TB, name string, limit time.Duration, do func() error) {
	t.Helper()
	measure(t, name, limit, true, do)
}

func measure(t testing.TB, name string, limit time.Duration, failFast bool, do func() error) {
	t.Helper()
	warmups := make([]time.Duration, measureWarmups)
	for i := range warmups {
		start := time.Now()
		if err := do(); err != nil {
			t.Fatalf("perf: %s: warmup %d: %v", name, i+1, err)
		}
		warmups[i] = time.Since(start)
	}
	if failFast {
		sort.Slice(warmups, func(i, j int) bool { return warmups[i] < warmups[j] })
		median := warmups[len(warmups)/2]
		if median > failFastFactor*limit {
			t.Fatalf("perf: %s: warmup median %s exceeds %d times limit %s; timed runs skipped",
				name, median, failFastFactor, limit)
		}
	}
	durations := make([]time.Duration, measureRuns)
	for i := range durations {
		start := time.Now()
		err := do()
		if err != nil {
			t.Fatalf("perf: %s: run %d: %v", name, i+1, err)
		}
		durations[i] = time.Since(start)
	}
	sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
	p50 := percentile(durations, 0.50)
	p95 := percentile(durations, 0.95)
	maximum := durations[len(durations)-1]
	t.Logf("perf: %s: P50=%s P95=%s max=%s limit=%s", name, p50, p95, maximum, limit)
	if p95 > limit {
		t.Fatalf("perf: %s: P95 %s exceeds limit %s (P50 %s, max %s)", name, p95, limit, p50, maximum)
	}
}

func percentile(sorted []time.Duration, fraction float64) time.Duration {
	rank := int(math.Ceil(fraction*float64(len(sorted)))) - 1
	if rank < 0 {
		rank = 0
	}
	if rank >= len(sorted) {
		rank = len(sorted) - 1
	}
	return sorted[rank]
}
