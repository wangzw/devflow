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

// Measure runs do five times to warm up and then two hundred timed runs. It
// logs the P50, P95 and maximum durations under name and fails t when do
// returns an error or when P95 exceeds limit.
func Measure(t testing.TB, name string, limit time.Duration, do func() error) {
	t.Helper()
	for i := 0; i < measureWarmups; i++ {
		if err := do(); err != nil {
			t.Fatalf("perf: %s: warmup %d: %v", name, i+1, err)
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
