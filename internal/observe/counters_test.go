package observe

import (
	"maps"
	"slices"
	"sync"
	"testing"

	"github.com/wangzw/devflow/internal/metrics"
)

func countersTestFind(t *testing.T, samples []MetricSample, name string, labels map[string]string) MetricSample {
	t.Helper()
	for _, sample := range samples {
		if sample.Name == name && maps.Equal(sample.Labels, labels) {
			return sample
		}
	}
	t.Fatalf("missing sample %s %v; samples: %+v", name, labels, samples)
	return MetricSample{}
}

func countersTestRequireValid(t *testing.T, samples []MetricSample) {
	t.Helper()
	for _, sample := range samples {
		def, ok := metrics.LookupMetric(sample.Name)
		if !ok {
			t.Errorf("sample names unknown metric %q", sample.Name)
			continue
		}
		if sample.Type != metrics.MetricTypeCounter || def.Type != metrics.MetricTypeCounter {
			t.Errorf("%s type = %q, catalog = %q, want counter", sample.Name, sample.Type, def.Type)
		}
		if !metrics.ValidLabels(def, sample.Labels) {
			t.Errorf("%s labels invalid: %v", sample.Name, sample.Labels)
		}
		if sample.Histogram != nil {
			t.Errorf("%s carries a histogram", sample.Name)
		}
	}
}

func TestObserveCountersAddAndSamples(t *testing.T) {
	var nilCounters *observeCounters
	nilCounters.addRequest("acme/app", "observe.trains", 200)
	nilCounters.addDelivered("acme/app", "run_started")
	nilCounters.addIncompatible("acme/app", "main", "run_started")
	if samples := nilCounters.samples(); samples != nil {
		t.Errorf("nil counters samples = %+v, want nil", samples)
	}

	empty := newObserveCounters()
	if samples := empty.samples(); len(samples) != 0 || samples != nil {
		t.Errorf("empty counters samples = %+v, want none", samples)
	}

	counters := newObserveCounters()
	counters.addRequest("acme/app", "observe.trains", 200)
	counters.addRequest("acme/app", "observe.trains", 200)
	counters.addRequest("acme/app", "observe.changes", 200)
	counters.addRequest("beta/repo", "observe.metrics", 500)
	counters.addDelivered("acme/app", "run_started")
	counters.addDelivered("acme/app", "run_started")
	counters.addDelivered("beta/repo", "segment_landed")
	counters.addIncompatible("acme/app", "main", "segment_landed")
	counters.addIncompatible("acme/app", "main", "segment_landed")
	counters.addIncompatible("beta/repo", "side", "target_paused")

	samples := counters.samples()
	if len(samples) != 7 {
		t.Fatalf("samples = %d, want 7: %+v", len(samples), samples)
	}
	countersTestRequireValid(t, samples)
	if !slices.IsSortedFunc(samples, func(a, b MetricSample) int {
		if a.Name < b.Name {
			return -1
		}
		if a.Name > b.Name {
			return 1
		}
		return metricsCompareLabels(a.Labels, b.Labels)
	}) {
		t.Errorf("samples are not sorted by name and labels: %+v", samples)
	}

	request := countersTestFind(t, samples, metricsNameObserveRequestsTotal,
		map[string]string{"project": "acme/app", "operation": "observe.trains", "status": "200"})
	if request.Value != 2 {
		t.Errorf("requests total = %v, want 2", request.Value)
	}
	request = countersTestFind(t, samples, metricsNameObserveRequestsTotal,
		map[string]string{"project": "acme/app", "operation": "observe.changes", "status": "200"})
	if request.Value != 1 {
		t.Errorf("changes requests total = %v, want 1", request.Value)
	}
	request = countersTestFind(t, samples, metricsNameObserveRequestsTotal,
		map[string]string{"project": "beta/repo", "operation": "observe.metrics", "status": "500"})
	if request.Value != 1 {
		t.Errorf("metrics requests total = %v, want 1", request.Value)
	}
	delivered := countersTestFind(t, samples, metricsNameObserveEventsDeliveredTotal,
		map[string]string{"project": "acme/app", "type": "run_started"})
	if delivered.Value != 2 {
		t.Errorf("delivered total = %v, want 2", delivered.Value)
	}
	incompatible := countersTestFind(t, samples, metricsNameObserveSchemaIncompatibleTotal,
		map[string]string{"project": "acme/app", "target": "main", "event_type": "segment_landed"})
	if incompatible.Value != 2 {
		t.Errorf("incompatible total = %v, want 2", incompatible.Value)
	}

	request.Labels["project"] = "mutated/project"
	delete(request.Labels, "status")
	fresh := counters.samples()
	if len(fresh) != 7 {
		t.Fatalf("fresh samples = %d, want 7", len(fresh))
	}
	again := countersTestFind(t, fresh, metricsNameObserveRequestsTotal,
		map[string]string{"project": "acme/app", "operation": "observe.trains", "status": "200"})
	if again.Value != 2 {
		t.Errorf("sample after label mutation value = %v, want 2", again.Value)
	}
}

func TestObserveCountersConcurrentAndValidation(t *testing.T) {
	validation := newObserveCounters()
	for _, project := range []string{"", "bad", "acme/", "/repo", "a/b/c"} {
		validation.addRequest(project, "observe.trains", 200)
		validation.addDelivered(project, "run_started")
		validation.addIncompatible(project, "main", "run_started")
	}
	validation.addRequest("acme/app", "observe.unknown", 200)
	validation.addRequest("acme/app", "observe.trains", 99)
	validation.addRequest("acme/app", "observe.trains", 600)
	validation.addDelivered("acme/app", "unknown_event")
	validation.addIncompatible("acme/app", "", "run_started")
	validation.addIncompatible("acme/app", "main", "")
	if samples := validation.samples(); len(samples) != 0 {
		t.Errorf("invalid inputs produced samples: %+v", samples)
	}

	validation.addRequest("acme/app", "observe.trains", 200)
	validation.addDelivered("acme/app", "run_started")
	validation.addIncompatible("acme/app", "main", "future_event")
	samples := validation.samples()
	if len(samples) != 3 {
		t.Fatalf("validation samples = %d, want 3: %+v", len(samples), samples)
	}
	countersTestRequireValid(t, samples)

	counters := newObserveCounters()
	const workers = 12
	const iterations = 100
	var wg sync.WaitGroup
	for worker := 0; worker < workers; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				counters.addRequest("acme/app", "observe.trains", 200)
				counters.addRequest("beta/repo", "observe.changes", 500)
				counters.addRequest("bad", "observe.trains", 200)
				counters.addDelivered("acme/app", "run_started")
				counters.addDelivered("invalid", "run_started")
				counters.addIncompatible("acme/app", "main", "future_event")
				counters.addIncompatible("beta/repo", "main", "segment_landed")
				if i%10 == 0 {
					_ = counters.samples()
				}
			}
		}()
	}
	wg.Wait()

	concurrent := counters.samples()
	if len(concurrent) != 5 {
		t.Fatalf("concurrent samples = %d, want 5: %+v", len(concurrent), concurrent)
	}
	countersTestRequireValid(t, concurrent)
	want := uint64(workers * iterations)
	checks := []struct {
		name   string
		labels map[string]string
	}{
		{metricsNameObserveRequestsTotal, map[string]string{"project": "acme/app", "operation": "observe.trains", "status": "200"}},
		{metricsNameObserveRequestsTotal, map[string]string{"project": "beta/repo", "operation": "observe.changes", "status": "500"}},
		{metricsNameObserveEventsDeliveredTotal, map[string]string{"project": "acme/app", "type": "run_started"}},
		{metricsNameObserveSchemaIncompatibleTotal, map[string]string{"project": "acme/app", "target": "main", "event_type": "future_event"}},
		{metricsNameObserveSchemaIncompatibleTotal, map[string]string{"project": "beta/repo", "target": "main", "event_type": "segment_landed"}},
	}
	for _, tc := range checks {
		sample := countersTestFind(t, concurrent, tc.name, tc.labels)
		if sample.Value != float64(want) {
			t.Errorf("%s %v = %v, want %d", tc.name, tc.labels, sample.Value, want)
		}
	}
}
