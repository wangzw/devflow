package metrics_test

import (
	"maps"
	"math"
	"runtime"
	"slices"
	"sync"
	"testing"

	"github.com/wangzw/devflow/internal/metrics"
)

// TestRecorderBoundaryPlacementEveryHistogram checks every histogram metric at its smallest and largest bounds and just above the largest.
func TestRecorderBoundaryPlacementEveryHistogram(t *testing.T) {
	checked := 0
	for _, def := range metrics.Catalog() {
		if def.Type != metrics.MetricTypeHistogram {
			continue
		}
		checked++
		t.Run(def.Name, func(t *testing.T) {
			labels := recorderValidLabels(t, def)
			first := def.Bounds[0]
			largest := def.Bounds[len(def.Bounds)-1]
			wantAll := make([]uint64, len(def.Bounds)+1)
			for i := range wantAll {
				wantAll[i] = 1
			}
			wantLargest := make([]uint64, len(def.Bounds)+1)
			wantLargest[len(def.Bounds)-1] = 1
			wantLargest[len(def.Bounds)] = 1
			wantOver := make([]uint64, len(def.Bounds)+1)
			wantOver[len(def.Bounds)] = 1

			cases := []struct {
				name    string
				seconds float64
				want    []uint64
			}{
				{"at-first-bound", first, wantAll},
				{"at-largest-bound", largest, wantLargest},
				{"over-largest-bound", math.Nextafter(largest, math.Inf(1)), wantOver},
			}
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					rec, rd := metrics.NewWithMeterProvider(nil)
					rec.RecordHistogram(def.Name, labels, tc.seconds)
					got := rd.Histograms()
					if len(got) != 1 {
						t.Fatalf("got %d histograms, want 1", len(got))
					}
					h := got[0]
					if !slices.Equal(h.Bounds, def.Bounds) {
						t.Errorf("bounds = %v, want %v", h.Bounds, def.Bounds)
					}
					if !slices.Equal(h.Counts, tc.want) {
						t.Errorf("counts = %v, want %v", h.Counts, tc.want)
					}
					if h.Count != 1 {
						t.Errorf("count = %d, want 1", h.Count)
					}
					if h.Sum != tc.seconds {
						t.Errorf("sum = %v, want %v", h.Sum, tc.seconds)
					}
				})
			}
		})
	}
	if checked != 11 {
		t.Fatalf("checked %d histograms, want 11", checked)
	}
}

// TestRecorderStableOrderAcrossInsertionOrders checks deterministic name and label ordering regardless of insertion order.
func TestRecorderStableOrderAcrossInsertionOrders(t *testing.T) {
	type sample struct {
		name   string
		labels metrics.Labels
		value  float64
	}
	samples := []sample{
		{"merge_train_tick_duration_seconds", metrics.Labels{"target": "main", "project": "acme/app"}, 0.5},
		{"merge_train_tick_duration_seconds", metrics.Labels{"target": "alpha", "project": "acme/app"}, 0.5},
		{"merge_train_operation_duration_seconds", metrics.Labels{"status": "500", "operation": "observe.train", "project": "acme/app"}, 0.02},
		{"merge_train_operation_duration_seconds", metrics.Labels{"operation": "observe.train", "status": "200", "project": "acme/app"}, 0.02},
		{"merge_train_operation_duration_seconds", metrics.Labels{"operation": "train.status", "status": "200", "project": "acme/app"}, 0.02},
		{"merge_train_land_wait_seconds", metrics.Labels{"target": "main", "project": "acme/app"}, 1},
		{"merge_train_breakage_duration_seconds", metrics.Labels{"target": "main", "project": "acme/app"}, 60},
		{"merge_train_breakage_duration_seconds", metrics.Labels{"target": "alpha", "project": "acme/app"}, 120},
		{"merge_train_operation_duration_seconds", metrics.Labels{"operation": "observe.train", "status": "200", "project": "acme/app"}, 0.03},
	}
	forwardRec, forwardReader := metrics.NewWithMeterProvider(nil)
	for _, item := range samples {
		forwardRec.RecordHistogram(item.name, item.labels, item.value)
	}
	reverseRec, reverseReader := metrics.NewWithMeterProvider(nil)
	for i := len(samples) - 1; i >= 0; i-- {
		reverseRec.RecordHistogram(samples[i].name, samples[i].labels, samples[i].value)
	}

	forward := forwardReader.Histograms()
	reverse := reverseReader.Histograms()
	if len(forward) != 8 || len(reverse) != len(forward) {
		t.Fatalf("histogram counts = %d and %d, want 8", len(forward), len(reverse))
	}
	wantOrder := []struct {
		name   string
		labels metrics.Labels
	}{
		{"merge_train_breakage_duration_seconds", metrics.Labels{"target": "alpha", "project": "acme/app"}},
		{"merge_train_breakage_duration_seconds", metrics.Labels{"target": "main", "project": "acme/app"}},
		{"merge_train_land_wait_seconds", metrics.Labels{"target": "main", "project": "acme/app"}},
		{"merge_train_operation_duration_seconds", metrics.Labels{"operation": "observe.train", "status": "200", "project": "acme/app"}},
		{"merge_train_operation_duration_seconds", metrics.Labels{"operation": "observe.train", "status": "500", "project": "acme/app"}},
		{"merge_train_operation_duration_seconds", metrics.Labels{"operation": "train.status", "status": "200", "project": "acme/app"}},
		{"merge_train_tick_duration_seconds", metrics.Labels{"target": "alpha", "project": "acme/app"}},
		{"merge_train_tick_duration_seconds", metrics.Labels{"target": "main", "project": "acme/app"}},
	}
	for i, want := range wantOrder {
		for label, got := range map[string][]metrics.Histogram{"forward": forward, "reverse": reverse} {
			if got[i].Name != want.name || !maps.Equal(got[i].Labels, want.labels) {
				t.Errorf("%s histogram %d = %s %v, want %s %v", label, i, got[i].Name, got[i].Labels, want.name, want.labels)
			}
		}
	}
	for i := range forward {
		if forward[i].Count != reverse[i].Count || forward[i].Sum != reverse[i].Sum || !slices.Equal(forward[i].Counts, reverse[i].Counts) {
			t.Errorf("histogram %d differs by insertion order: forward=%+v reverse=%+v", i, forward[i], reverse[i])
		}
	}
	operation := forward[3]
	if operation.Count != 2 || math.Abs(operation.Sum-0.05) > 1e-12 ||
		!slices.Equal(operation.Counts, []uint64{0, 0, 1, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2}) {
		t.Errorf("aggregated operation series = %+v", operation)
	}

	forward[0].Labels["target"] = "mutated"
	forward[0].Counts[0] = 999
	fresh := forwardReader.Histograms()
	if fresh[0].Labels["target"] != "alpha" || fresh[0].Counts[0] != 0 {
		t.Errorf("snapshot mutation changed stored series: %+v", fresh[0])
	}
}

// TestRecorderConcurrentValidSamplesAndInvalidDrops checks that concurrent valid samples are exact while invalid samples are discarded.
func TestRecorderConcurrentValidSamplesAndInvalidDrops(t *testing.T) {
	rec, rd := metrics.NewWithMeterProvider(nil)

	invalids := []struct {
		name   string
		labels metrics.Labels
		value  float64
	}{
		{"merge_train_unknown_seconds", metrics.Labels{"target": "main", "project": "acme/app"}, 1},
		{"merge_train_operation_duration_seconds", metrics.Labels{"operation": "train.watch", "status": "200", "project": "acme/app"}, 0.1},
		{"merge_train_operation_duration_seconds", metrics.Labels{"operation": "observe.train", "status": "99", "project": "acme/app"}, 0.1},
		{"merge_train_operation_duration_seconds", metrics.Labels{"operation": "observe.train", "status": "0600", "project": "acme/app"}, 0.1},
		{"merge_train_operation_duration_seconds", metrics.Labels{"operation": "observe.train", "status": "200"}, 0.1},
		{"merge_train_operation_duration_seconds", metrics.Labels{"operation": "observe.train", "status": "200", "project": "acme/app", "extra": "x"}, 0.1},
		{"merge_train_tick_duration_seconds", metrics.Labels{"target": "", "project": "acme/app"}, 0.5},
		{"merge_train_tick_duration_seconds", metrics.Labels{"target": "   ", "project": "acme/app"}, 0.5},
		{"merge_train_tick_duration_seconds", metrics.Labels{"target": "main", "project": "acme/app"}, -0.1},
		{"merge_train_tick_duration_seconds", metrics.Labels{"target": "main", "project": "acme/app"}, math.NaN()},
		{"merge_train_tick_duration_seconds", metrics.Labels{"target": "main", "project": "acme/app"}, math.Inf(1)},
		{"merge_train_tick_duration_seconds", metrics.Labels{"target": "main", "project": "acme/app"}, math.Inf(-1)},
		{"merge_train_breakage_duration_seconds", nil, 60},
		{"merge_train_check_wait_seconds", metrics.Labels{"target": "main", "kind": "batch", "project": "acme/app"}, 5},
		{"merge_train_queue_depth", metrics.Labels{"target": "main", "project": "acme/app"}, 1},
	}
	for _, sample := range invalids {
		rec.RecordHistogram(sample.name, sample.labels, sample.value)
	}
	if got := rd.Histograms(); len(got) != 0 {
		t.Fatalf("invalid samples produced %d histograms: %+v", len(got), got)
	}

	const (
		opGoroutines   = 8
		opPerGoroutine = 50
		tickGoroutines = 4
		tickPerWorker  = 40
	)
	opName := "merge_train_operation_duration_seconds"
	opLabels := metrics.Labels{"operation": "observe.train", "status": "200", "project": "acme/app"}
	tickName := "merge_train_tick_duration_seconds"

	stop := make(chan struct{})
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		for {
			select {
			case <-stop:
				return
			default:
				for _, histogram := range rd.Histograms() {
					if histogram.Count == 0 || histogram.Count != histogram.Counts[len(histogram.Counts)-1] {
						t.Errorf("inconsistent concurrent snapshot count=%d counts=%v", histogram.Count, histogram.Counts)
					}
					for i := 1; i < len(histogram.Counts); i++ {
						if histogram.Counts[i] < histogram.Counts[i-1] {
							t.Errorf("non-cumulative concurrent snapshot counts=%v", histogram.Counts)
						}
					}
				}
				runtime.Gosched()
			}
		}
	}()

	var wg sync.WaitGroup
	start := make(chan struct{})
	for range opGoroutines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for i := range opPerGoroutine {
				if i%3 == 0 {
					rec.RecordHistogram("merge_train_operation_duration_seconds", metrics.Labels{"operation": "observe.train", "status": "500", "project": "acme/app"}, 0.02)
				}
				rec.RecordHistogram(opName, opLabels, 0.02)
			}
		}()
	}
	for i := range tickGoroutines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			target := "main"
			if i%2 == 1 {
				target = "release"
			}
			for range tickPerWorker {
				rec.RecordHistogram("merge_train_tick_duration_seconds", metrics.Labels{"target": target, "project": "acme/app"}, 0.5)
				rec.RecordHistogram("merge_train_tick_duration_seconds", metrics.Labels{"target": "invalid target", "project": "acme/app"}, math.NaN())
			}
		}()
	}
	close(start)
	wg.Wait()
	close(stop)
	<-readerDone

	histograms := rd.Histograms()
	if len(histograms) != 4 {
		t.Fatalf("histograms = %d, want 4: %+v", len(histograms), histograms)
	}
	operation := findRecorderHistogram(t, histograms, opName, opLabels)
	wantOperationCount := uint64(opGoroutines * opPerGoroutine)
	if operation.Count != wantOperationCount {
		t.Errorf("operation count = %d, want %d", operation.Count, wantOperationCount)
	}
	if wantSum := float64(wantOperationCount) * 0.02; math.Abs(operation.Sum-wantSum) > 1e-9 {
		t.Errorf("operation sum = %v, want %v", operation.Sum, wantSum)
	}
	wantOperationCounts := []uint64{0, 0, wantOperationCount, wantOperationCount, wantOperationCount, wantOperationCount, wantOperationCount, wantOperationCount, wantOperationCount, wantOperationCount, wantOperationCount, wantOperationCount, wantOperationCount}
	if !slices.Equal(operation.Counts, wantOperationCounts) {
		t.Errorf("operation counts = %v, want %v", operation.Counts, wantOperationCounts)
	}

	operation500 := findRecorderHistogram(t, histograms, opName, metrics.Labels{"operation": "observe.train", "status": "500", "project": "acme/app"})
	want500 := uint64(0)
	for i := 0; i < opPerGoroutine; i++ {
		if i%3 == 0 {
			want500++
		}
	}
	want500 *= opGoroutines
	if operation500.Count != want500 {
		t.Errorf("status 500 operation count = %d, want %d", operation500.Count, want500)
	}
	if want := float64(want500) * 0.02; math.Abs(operation500.Sum-want) > 1e-9 {
		t.Errorf("status 500 operation sum = %v, want %v", operation500.Sum, want)
	}

	for _, target := range []string{"main", "release"} {
		tick := findRecorderHistogram(t, histograms, tickName, metrics.Labels{"target": target, "project": "acme/app"})
		wantCount := uint64(tickGoroutines / 2 * tickPerWorker)
		if tick.Count != wantCount {
			t.Errorf("tick target %s count = %d, want %d", target, tick.Count, wantCount)
		}
		if wantSum := float64(wantCount) * 0.5; tick.Sum != wantSum {
			t.Errorf("tick target %s sum = %v, want %v", target, tick.Sum, wantSum)
		}
		wantCounts := []uint64{0, 0, 0, 0, 0, wantCount, wantCount, wantCount, wantCount}
		if !slices.Equal(tick.Counts, wantCounts) {
			t.Errorf("tick target %s counts = %v, want %v", target, tick.Counts, wantCounts)
		}
	}
	if _, ok := findRecorderHistogramSafe(histograms, tickName, metrics.Labels{"target": "invalid target", "project": "acme/app"}); ok {
		t.Error("invalid target produced a histogram series")
	}
}

func TestRecorderHistogramsEmptyInitially(t *testing.T) {
	_, rd := metrics.NewWithMeterProvider(nil)
	if got := rd.Histograms(); len(got) != 0 {
		t.Fatalf("new recorder has %d histograms, want 0", len(got))
	}
}
