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

func recorderHistogramDef(t *testing.T, name string) metrics.MetricDefinition {
	t.Helper()
	def, ok := metrics.LookupMetric(name)
	if !ok {
		t.Fatalf("LookupMetric(%q) not found", name)
	}
	if def.Type != metrics.MetricTypeHistogram {
		t.Fatalf("%s type = %q, want histogram", name, def.Type)
	}
	return def
}

func recorderValidLabels(t *testing.T, def metrics.MetricDefinition) metrics.Labels {
	t.Helper()
	labels := make(metrics.Labels, len(def.Labels))
	for _, label := range def.Labels {
		switch label.Kind {
		case metrics.LabelKindProject:
			labels[label.Name] = "acme/app"
		case metrics.LabelKindEnum:
			if len(label.Values) == 0 {
				t.Fatalf("%s enum label %q has no values", def.Name, label.Name)
			}
			labels[label.Name] = label.Values[0]
		case metrics.LabelKindAny:
			labels[label.Name] = "value"
		default:
			t.Fatalf("%s label %q has unknown kind %q", def.Name, label.Name, label.Kind)
		}
	}
	return labels
}

func recorderCloneLabels(labels metrics.Labels) metrics.Labels {
	out := make(metrics.Labels, len(labels))
	for k, v := range labels {
		out[k] = v
	}
	return out
}

func findRecorderHistogram(t *testing.T, histograms []metrics.Histogram, name string, labels metrics.Labels) metrics.Histogram {
	t.Helper()
	if h, ok := findRecorderHistogramSafe(histograms, name, labels); ok {
		return h
	}
	t.Fatalf("histogram %s %v not found in %+v", name, labels, histograms)
	return metrics.Histogram{}
}

func findRecorderHistogramSafe(histograms []metrics.Histogram, name string, labels metrics.Labels) (metrics.Histogram, bool) {
	for _, h := range histograms {
		if h.Name == name && maps.Equal(h.Labels, labels) {
			return h, true
		}
	}
	return metrics.Histogram{}, false
}

func TestRecorderRecordsCumulativeBuckets(t *testing.T) {
	t.Run("operation-boundaries", func(t *testing.T) {
		name := "devflow_operation_duration_seconds"
		labels := metrics.Labels{"operation": "observe.train", "status": "200", "project": "acme/app"}
		bounds := []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30}
		cases := []struct {
			name    string
			seconds float64
			want    []uint64
		}{
			{"zero", 0, []uint64{1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1}},
			{"at-first", 0.005, []uint64{1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1}},
			{"over-first", math.Nextafter(0.005, math.Inf(1)), []uint64{0, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1}},
			{"at-0.025", 0.025, []uint64{0, 0, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1}},
			{"at-5", 5, []uint64{0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 1, 1, 1}},
			{"at-30", 30, []uint64{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 1}},
			{"over-30", math.Nextafter(30, math.Inf(1)), []uint64{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1}},
			{"far-over-30", 1000, []uint64{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				rec, rd := metrics.NewWithMeterProvider(nil, nil)
				rec.RecordHistogram(name, labels, tc.seconds)
				got := rd.Histograms()
				if len(got) != 1 {
					t.Fatalf("got %d histograms, want 1", len(got))
				}
				h := got[0]
				if !slices.Equal(h.Bounds, bounds) {
					t.Errorf("bounds = %v, want %v", h.Bounds, bounds)
				}
				if !slices.Equal(h.Counts, tc.want) {
					t.Errorf("counts = %v, want %v", h.Counts, tc.want)
				}
				if h.Count != 1 || h.Sum != tc.seconds {
					t.Errorf("count=%d sum=%v, want 1 and %v", h.Count, h.Sum, tc.seconds)
				}
				if !maps.Equal(h.Labels, labels) {
					t.Errorf("labels = %v, want %v", h.Labels, labels)
				}
			})
		}
	})

	t.Run("accumulates-and-isolates-combinations", func(t *testing.T) {
		rec, rd := metrics.NewWithMeterProvider(nil, nil)
		name := "devflow_operation_duration_seconds"
		labelsA := metrics.Labels{"operation": "observe.train", "status": "200", "project": "acme/app"}
		labelsB := metrics.Labels{"operation": "observe.train", "status": "500", "project": "acme/app"}
		for _, seconds := range []float64{0.003, 0.02, 100} {
			rec.RecordHistogram(name, metrics.Labels{"status": "200", "operation": "observe.train", "project": "acme/app"}, seconds)
		}
		rec.RecordHistogram(name, labelsB, 5)
		tickLabels := metrics.Labels{"target": "main", "project": "acme/app"}
		rec.RecordHistogram("devflow_tick_duration_seconds", tickLabels, 0.5)

		got := rd.Histograms()
		if len(got) != 3 {
			t.Fatalf("got %d histograms, want 3", len(got))
		}
		a := findRecorderHistogram(t, got, name, labelsA)
		wantCounts := []uint64{1, 1, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 3}
		if !slices.Equal(a.Counts, wantCounts) {
			t.Errorf("counts = %v, want %v", a.Counts, wantCounts)
		}
		if a.Count != 3 {
			t.Errorf("count = %d, want 3", a.Count)
		}
		if want := 0.003 + 0.02 + 100; math.Abs(a.Sum-want) > 1e-12 {
			t.Errorf("sum = %v, want %v", a.Sum, want)
		}
		b := findRecorderHistogram(t, got, name, labelsB)
		wantB := []uint64{0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 1, 1, 1}
		if !slices.Equal(b.Counts, wantB) || b.Count != 1 || b.Sum != 5 {
			t.Errorf("second combination counts=%v count=%d sum=%v, want %v, 1, 5", b.Counts, b.Count, b.Sum, wantB)
		}
		tick := findRecorderHistogram(t, got, "devflow_tick_duration_seconds", tickLabels)
		if tick.Count != 1 || tick.Sum != 0.5 {
			t.Errorf("tick count=%d sum=%v, want 1 and 0.5", tick.Count, tick.Sum)
		}
		wantTick := []uint64{0, 0, 0, 0, 0, 1, 1, 1, 1}
		if !slices.Equal(tick.Counts, wantTick) {
			t.Errorf("tick counts = %v, want %v", tick.Counts, wantTick)
		}
	})
}

func TestRecorderRejectsUnknownMetricWrongKindInvalidLabelsAndValues(t *testing.T) {
	rec, rd := metrics.NewWithMeterProvider(nil, nil)

	invalids := []struct {
		name   string
		labels metrics.Labels
		value  float64
	}{
		{"devflow_unknown_seconds", metrics.Labels{"target": "main", "project": "acme/app"}, 1},
		{"devflow_operation_duration_seconds", metrics.Labels{"operation": "train.watch", "status": "200", "project": "acme/app"}, 0.1},
		{"devflow_operation_duration_seconds", metrics.Labels{"operation": "observe.train", "status": "99", "project": "acme/app"}, 0.1},
		{"devflow_operation_duration_seconds", metrics.Labels{"operation": "observe.train", "status": "0600", "project": "acme/app"}, 0.1},
		{"devflow_operation_duration_seconds", metrics.Labels{"operation": "observe.train", "status": "600", "project": "acme/app"}, 0.1},
		{"devflow_operation_duration_seconds", metrics.Labels{"operation": "observe.train", "project": "acme/app"}, 0.1},
		{"devflow_operation_duration_seconds", metrics.Labels{"operation": "observe.train", "status": "200"}, 0.1},
		{"devflow_operation_duration_seconds", metrics.Labels{"operation": "observe.train", "status": "200", "project": "acme/app", "extra": "x"}, 0.1},
		{"devflow_tick_duration_seconds", metrics.Labels{"target": "", "project": "acme/app"}, 0.5},
		{"devflow_tick_duration_seconds", metrics.Labels{"target": "   ", "project": "acme/app"}, 0.5},
		{"devflow_tick_duration_seconds", metrics.Labels{"target": "main", "project": "acme/app"}, -0.1},
		{"devflow_tick_duration_seconds", metrics.Labels{"target": "main", "project": "acme/app"}, math.NaN()},
		{"devflow_tick_duration_seconds", metrics.Labels{"target": "main", "project": "acme/app"}, math.Inf(1)},
		{"devflow_tick_duration_seconds", metrics.Labels{"target": "main", "project": "acme/app"}, math.Inf(-1)},
		{"devflow_breakage_duration_seconds", nil, 60},
		{"devflow_check_wait_seconds", metrics.Labels{"target": "main", "kind": "batch", "project": "acme/app"}, 5},
	}

	for _, metricName := range []string{
		"devflow_queue_depth",
		"devflow_resources_available",
		"devflow_observe_requests_total",
		"devflow_observe_events_delivered_total",
	} {
		def, ok := metrics.LookupMetric(metricName)
		if !ok {
			t.Fatalf("LookupMetric(%q) not found", metricName)
		}
		if def.Type == metrics.MetricTypeHistogram {
			t.Fatalf("%s is histogram, want gauge or counter", metricName)
		}
		labels := recorderValidLabels(t, def)
		if !metrics.ValidLabels(def, labels) {
			t.Fatalf("%s generated valid labels rejected: %v", metricName, labels)
		}
		invalids = append(invalids, struct {
			name   string
			labels metrics.Labels
			value  float64
		}{metricName, labels, 1})
	}

	for _, sample := range invalids {
		rec.RecordHistogram(sample.name, sample.labels, sample.value)
	}
	if got := rd.Histograms(); len(got) != 0 {
		t.Fatalf("invalid samples produced %d histograms: %+v", len(got), got)
	}
}

func TestRecorderRequiresProjectLabelAndValidOwnerRepo(t *testing.T) {
	for _, def := range metrics.Catalog() {
		if def.Type != metrics.MetricTypeHistogram {
			continue
		}
		t.Run(def.Name, func(t *testing.T) {
			rec, rd := metrics.NewWithMeterProvider(nil, nil)
			labels := recorderValidLabels(t, def)
			rec.RecordHistogram(def.Name, labels, 1)
			got := rd.Histograms()
			if len(got) != 1 || !maps.Equal(got[0].Labels, labels) {
				t.Fatalf("valid project sample produced %+v, want one histogram with labels %v", got, labels)
			}

			missing := recorderCloneLabels(labels)
			delete(missing, "project")
			rec.RecordHistogram(def.Name, missing, 2)

			badProjects := []string{
				"", "   ", "repo", "owner", "/repo", "owner/", " /repo", "owner/ ",
				"  /  ", "/", "//", "a//b", "owner//repo", "owner/repo/extra",
				"owner/repo/sub/deep", "a/ /b", " / / ", " owner/repo ",
				"owner\t/repo", "owner/repo\n", "owner/re\x00po", "owner/repo\x7f",
				"./repo", "owner/..",
			}
			for _, project := range badProjects {
				bad := recorderCloneLabels(labels)
				bad["project"] = project
				rec.RecordHistogram(def.Name, bad, 3)
			}
			if got := rd.Histograms(); len(got) != 1 || got[0].Count != 1 || got[0].Sum != 1 {
				t.Fatalf("invalid project or missing project samples changed histograms: %+v", got)
			}
		})
	}

	rec, rd := metrics.NewWithMeterProvider(nil, nil)
	labels := metrics.Labels{"target": "main", "project": "owner/repo"}
	rec.RecordHistogram("devflow_tick_duration_seconds", labels, 0.5)
	got := rd.Histograms()
	if len(got) != 1 {
		t.Fatalf("got %d histograms, want 1", len(got))
	}
	if !maps.Equal(got[0].Labels, labels) {
		t.Errorf("stored labels = %v, want original labels %v", got[0].Labels, labels)
	}
}

func TestRecorderConcurrent(t *testing.T) {
	rec, rd := metrics.NewWithMeterProvider(nil, nil)
	const (
		sameGoroutines   = 8
		sameRecords      = 100
		targetGoroutines = 4
		targetRecords    = 50
	)
	opName := "devflow_operation_duration_seconds"
	opLabels := metrics.Labels{"operation": "observe.train", "status": "200", "project": "acme/app"}
	tickName := "devflow_tick_duration_seconds"

	stop := make(chan struct{})
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		for {
			select {
			case <-stop:
				return
			default:
				for _, h := range rd.Histograms() {
					if h.Count == 0 || h.Count != h.Counts[len(h.Counts)-1] {
						t.Errorf("inconsistent snapshot count=%d buckets=%v", h.Count, h.Counts)
					}
					for i := 1; i < len(h.Counts); i++ {
						if h.Counts[i] < h.Counts[i-1] {
							t.Errorf("non-cumulative snapshot buckets=%v", h.Counts)
						}
					}
				}
				runtime.Gosched()
			}
		}
	}()

	var wg sync.WaitGroup
	start := make(chan struct{})
	for range sameGoroutines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for range sameRecords {
				rec.RecordHistogram(opName, opLabels, 0.125)
			}
		}()
	}
	for i := range targetGoroutines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			target := "a"
			value := 0.5
			if i%2 == 1 {
				target = "b"
				value = 100
			}
			labels := metrics.Labels{"target": target, "project": "acme/app"}
			for range targetRecords {
				rec.RecordHistogram(tickName, labels, value)
			}
		}()
	}
	close(start)
	wg.Wait()
	close(stop)
	<-readerDone

	histograms := rd.Histograms()
	if len(histograms) != 3 {
		t.Fatalf("got %d histograms, want 3", len(histograms))
	}
	op := findRecorderHistogram(t, histograms, opName, opLabels)
	wantSameCount := uint64(sameGoroutines * sameRecords)
	if op.Count != wantSameCount {
		t.Errorf("operation count = %d, want %d", op.Count, wantSameCount)
	}
	if wantSum := float64(sameGoroutines*sameRecords) * 0.125; op.Sum != wantSum {
		t.Errorf("operation sum = %v, want %v", op.Sum, wantSum)
	}
	wantOpCounts := []uint64{0, 0, 0, 0, 0, wantSameCount, wantSameCount, wantSameCount, wantSameCount, wantSameCount, wantSameCount, wantSameCount, wantSameCount}
	if !slices.Equal(op.Counts, wantOpCounts) {
		t.Errorf("operation counts = %v, want %v", op.Counts, wantOpCounts)
	}

	a := findRecorderHistogram(t, histograms, tickName, metrics.Labels{"target": "a", "project": "acme/app"})
	wantTargetCount := uint64(targetGoroutines / 2 * targetRecords)
	if a.Count != wantTargetCount {
		t.Errorf("target a count = %d, want %d", a.Count, wantTargetCount)
	}
	if wantSum := float64(wantTargetCount) * 0.5; a.Sum != wantSum {
		t.Errorf("target a sum = %v, want %v", a.Sum, wantSum)
	}
	wantACounts := []uint64{0, 0, 0, 0, 0, wantTargetCount, wantTargetCount, wantTargetCount, wantTargetCount}
	if !slices.Equal(a.Counts, wantACounts) {
		t.Errorf("target a counts = %v, want %v", a.Counts, wantACounts)
	}
	b := findRecorderHistogram(t, histograms, tickName, metrics.Labels{"target": "b", "project": "acme/app"})
	if b.Count != wantTargetCount {
		t.Errorf("target b count = %d, want %d", b.Count, wantTargetCount)
	}
	if wantSum := float64(wantTargetCount) * 100; b.Sum != wantSum {
		t.Errorf("target b sum = %v, want %v", b.Sum, wantSum)
	}
	wantBCounts := []uint64{0, 0, 0, 0, 0, 0, 0, 0, wantTargetCount}
	if !slices.Equal(b.Counts, wantBCounts) {
		t.Errorf("target b counts = %v, want %v", b.Counts, wantBCounts)
	}
}

func TestRecorderHistogramsSortedAndCopied(t *testing.T) {
	rec, rd := metrics.NewWithMeterProvider(nil, nil)
	records := []struct {
		name   string
		labels metrics.Labels
		value  float64
	}{
		{"devflow_tick_duration_seconds", metrics.Labels{"target": "main", "project": "acme/app"}, 0.5},
		{"devflow_operation_duration_seconds", metrics.Labels{"operation": "observe.train", "status": "500", "project": "acme/app"}, 0.02},
		{"devflow_breakage_duration_seconds", metrics.Labels{"target": "main", "project": "acme/app"}, 60},
		{"devflow_operation_duration_seconds", metrics.Labels{"operation": "train.status", "status": "200", "project": "acme/app"}, 0.2},
		{"devflow_land_wait_seconds", metrics.Labels{"target": "main", "project": "acme/app"}, 1},
		{"devflow_operation_duration_seconds", metrics.Labels{"operation": "observe.train", "status": "200", "project": "acme/app"}, 0.1},
	}
	for _, r := range records {
		rec.RecordHistogram(r.name, r.labels, r.value)
	}

	first := rd.Histograms()
	if len(first) != 6 {
		t.Fatalf("got %d histograms, want 6", len(first))
	}
	wantOrder := []struct {
		name   string
		labels metrics.Labels
	}{
		{"devflow_breakage_duration_seconds", metrics.Labels{"target": "main", "project": "acme/app"}},
		{"devflow_land_wait_seconds", metrics.Labels{"target": "main", "project": "acme/app"}},
		{"devflow_operation_duration_seconds", metrics.Labels{"operation": "observe.train", "status": "200", "project": "acme/app"}},
		{"devflow_operation_duration_seconds", metrics.Labels{"operation": "observe.train", "status": "500", "project": "acme/app"}},
		{"devflow_operation_duration_seconds", metrics.Labels{"operation": "train.status", "status": "200", "project": "acme/app"}},
		{"devflow_tick_duration_seconds", metrics.Labels{"target": "main", "project": "acme/app"}},
	}
	for i, want := range wantOrder {
		if first[i].Name != want.name || !maps.Equal(first[i].Labels, want.labels) {
			t.Errorf("histogram %d = %s %v, want %s %v", i, first[i].Name, first[i].Labels, want.name, want.labels)
		}
	}
	for _, h := range first {
		assertDevflowMetricName(t, h.Name)
	}

	second := rd.Histograms()
	first[0].Labels["target"] = "mutated"
	first[0].Bounds[0] = -1
	first[0].Counts[0] = 999
	first[0].Sum = -1
	first[0].Count = 999
	if second[0].Labels["target"] != "main" || second[0].Bounds[0] != 60 ||
		!slices.Equal(second[0].Counts, []uint64{1, 1, 1, 1, 1, 1, 1, 1}) ||
		second[0].Sum != 60 || second[0].Count != 1 {
		t.Errorf("mutating one snapshot changed an earlier one: %+v", second[0])
	}
	third := rd.Histograms()
	if third[0].Labels["target"] != "main" || third[0].Bounds[0] != 60 || third[0].Counts[0] != 1 ||
		third[0].Sum != 60 || third[0].Count != 1 {
		t.Errorf("mutating snapshots changed internal state: %+v", third[0])
	}
	second[0].Bounds[0] = -2
	second[0].Counts[0] = 777
	second[0].Labels["target"] = "second"
	fourth := rd.Histograms()
	if fourth[0].Labels["target"] != "main" || fourth[0].Bounds[0] != 60 || fourth[0].Counts[0] != 1 {
		t.Errorf("mutating the second snapshot changed another snapshot: %+v", fourth[0])
	}

	input := metrics.Labels{"target": "input", "project": "acme/app"}
	rec.RecordHistogram("devflow_breakage_duration_seconds", input, 300)
	input["target"] = "changed"
	input["project"] = "changed/app"
	got := rd.Histograms()
	original := findRecorderHistogram(t, got, "devflow_breakage_duration_seconds", metrics.Labels{"target": "input", "project": "acme/app"})
	if original.Count != 1 || original.Sum != 300 {
		t.Errorf("original input labels were not copied: %+v", original)
	}
	if _, ok := findRecorderHistogramSafe(got, "devflow_breakage_duration_seconds", metrics.Labels{"target": "changed", "project": "acme/app"}); ok {
		t.Error("mutating the input labels map after recording changed the stored labels")
	}
}
