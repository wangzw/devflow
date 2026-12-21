package metrics_test

import (
	"math"
	"reflect"
	"testing"

	"github.com/wangzw/devflow/internal/metrics"
)

func TestNoopDiscardsAndReturnsEmpty(t *testing.T) {
	rec, rd := metrics.NewNoop()
	if rec == nil {
		t.Fatal("Recorder is nil")
	}
	if rd == nil {
		t.Fatal("Reader is nil")
	}
	if reflect.TypeOf(rec) != reflect.TypeOf(rd) {
		t.Fatalf("dynamic types differ: %T and %T", rec, rd)
	}
	if reflect.ValueOf(rec).Pointer() != reflect.ValueOf(rd).Pointer() {
		t.Fatal("Recorder and Reader wrap different instances")
	}

	samples := []struct {
		name    string
		labels  metrics.Labels
		seconds float64
	}{
		{"merge_train_tick_duration_seconds", metrics.Labels{"target": "main", "project": "acme/app"}, 0.5},
		{"merge_train_operation_duration_seconds", metrics.Labels{"operation": "observe.train", "status": "200", "project": "acme/app"}, 0.02},
		{"merge_train_operation_duration_seconds", metrics.Labels{"operation": "train.watch", "status": "200", "project": "acme/app"}, 0.02},
		{"merge_train_tick_duration_seconds", metrics.Labels{"target": "", "project": "acme/app"}, -1},
		{"merge_train_tick_duration_seconds", metrics.Labels{"target": "main", "project": "acme/app"}, math.NaN()},
		{"unknown", nil, math.Inf(1)},
	}
	for _, s := range samples {
		rec.RecordHistogram(s.name, s.labels, s.seconds)
	}
	got := rd.Histograms()
	if got == nil {
		t.Fatal("noop reader returned a nil slice, want empty slice")
	}
	if len(got) != 0 {
		t.Fatalf("noop reader returned %d histograms, want 0", len(got))
	}
	same, ok := rec.(metrics.Reader)
	if !ok {
		t.Fatal("noop Recorder does not implement Reader")
	}
	got = same.Histograms()
	if got == nil || len(got) != 0 {
		t.Fatalf("noop Recorder as Reader returned %v (len %d), want empty slice", got, len(got))
	}
}
