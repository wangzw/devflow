package observe

import (
	"net/http"
	"testing"

	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/apperr"
)

// TestObserveResponseDeclarations checks every observe operation declares 410
// once with no problem type, preserving cursor-expired descriptions and the
// generic description for metrics.
func TestObserveResponseDeclarations(t *testing.T) {
	t.Parallel()

	genericGone := ""
	for _, response := range apperr.Responses() {
		if response.Status == http.StatusGone {
			if genericGone != "" {
				t.Fatalf("apperr.Responses() declares 410 more than once")
			}
			genericGone = response.Description
		}
	}
	if genericGone == "" {
		t.Fatal("apperr.Responses() does not declare 410")
	}

	const cursorExpiredDescription = "Events after the requested cursor have been cleaned up"
	ops := []struct {
		name       string
		descriptor speedhttp.OperationDescriptor
		wantDesc   string
	}{
		{name: "observe.trains", descriptor: trainsOperation.Descriptor(), wantDesc: cursorExpiredDescription},
		{name: "observe.train", descriptor: trainOperation.Descriptor(), wantDesc: cursorExpiredDescription},
		{name: "observe.changes", descriptor: changesOperation.Descriptor(), wantDesc: cursorExpiredDescription},
		{name: "observe.report", descriptor: reportOperation.Descriptor(), wantDesc: cursorExpiredDescription},
		{name: "observe.metrics", descriptor: metricsOperation.Descriptor(), wantDesc: genericGone},
	}
	for _, op := range ops {
		t.Run(op.name, func(t *testing.T) {
			seen := make(map[int]int, len(op.descriptor.Responses))
			gone := make([]speedhttp.Response, 0, 1)
			for _, response := range op.descriptor.Responses {
				seen[response.Status]++
				if response.Status == http.StatusGone {
					gone = append(gone, response)
				}
			}
			for status, count := range seen {
				if count != 1 {
					t.Errorf("status %d declared %d times, want 1", status, count)
				}
			}
			if len(gone) != 1 {
				t.Fatalf("410 declared %d times, want 1", len(gone))
			}
			if gone[0].ProblemType != "" {
				t.Errorf("410 problem type = %q, want empty", gone[0].ProblemType)
			}
			if gone[0].Description != op.wantDesc {
				t.Errorf("410 description = %q, want %q", gone[0].Description, op.wantDesc)
			}
		})
	}
}
