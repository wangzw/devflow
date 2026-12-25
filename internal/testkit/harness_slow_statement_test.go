package testkit

import (
	"testing"
	"time"

	"github.com/vislake/speed/pkg/config"
	"github.com/vislake/speed/pkg/db/sqlite"

	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

// TestSlowStatementHarnessThreshold checks that the service a Harness starts
// reads the test slow-statement threshold from its configuration.
func TestSlowStatementHarnessThreshold(t *testing.T) {
	t.Setenv("GATE_TIME_SCALE", "2")
	h := NewHarness(t)
	h.Start()
	var got struct {
		Threshold time.Duration `config:"slow-statement-threshold"`
	}
	if err := Resolve[config.Reader](h).Decode(sqlite.ConfigNamespace, &got); err != nil {
		t.Fatalf("decoding db.sqlite: %v", err)
	}
	if want := dbtest.SlowStatementThreshold(); got.Threshold != want {
		t.Errorf("db.sqlite.slow-statement-threshold = %v, want %v", got.Threshold, want)
	}
}
