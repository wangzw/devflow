package dbtest

import (
	"bytes"
	"context"
	"net/url"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/config"
	jsonformat "github.com/vislake/speed/pkg/config/format/json"
	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/db/sqlite"
)

type slowTestThreshold struct {
	Value time.Duration `config:"slow-statement-threshold"`
}

func decodeSlowStatementThreshold(t *testing.T, reader config.Reader) time.Duration {
	t.Helper()
	var got slowTestThreshold
	if err := reader.Decode(sqlite.ConfigNamespace, &got); err != nil {
		t.Fatalf("decoding db.sqlite: %v", err)
	}
	return got.Value
}

// TestSlowStatementThreshold checks that the threshold is 200ms times the race
// factor and GATE_TIME_SCALE.
func TestSlowStatementThreshold(t *testing.T) {
	t.Setenv("GATE_TIME_SCALE", "2")
	want := 400 * time.Millisecond * sqliteRaceFactor
	if got := SlowStatementThreshold(); got != want {
		t.Errorf("SlowStatementThreshold() = %v, want %v", got, want)
	}
}

type defaultsOnlySource struct{ document []byte }

func (defaultsOnlySource) Scheme() string { return "slowtest" }

func (s defaultsOnlySource) Fetch(context.Context, *url.URL) ([]byte, string, error) {
	return s.document, "json", nil
}

// TestSlowStatementDefaults checks that the defaults document sets the
// threshold speed reads for db.sqlite.
func TestSlowStatementDefaults(t *testing.T) {
	t.Setenv("GATE_TIME_SCALE", "2")
	reg := core.New()
	reg.Register(jsonformat.Module())
	reg.Register(sqlite.Module())
	reg.Register(core.Module{
		Name: "slowtest-source",
		Resources: []any{
			config.Source(defaultsOnlySource{document: []byte(`{"db":{"sqlite":{"dsn":"file:slow-test.db"}}}`)}),
			config.HostIdentity{DefaultLocator: "slowtest:config"},
		},
	})
	reg.Register(core.Module{
		Name:      "slowtest-defaults",
		Resources: []any{SlowStatementDefaults()},
	})
	var diagnostics bytes.Buffer
	reader, err := config.LoadWith(t.Context(), reg, nil, config.LoadOptions{Stderr: &diagnostics})
	logDiagnostics(t, &diagnostics)
	if err != nil {
		t.Fatalf("loading configuration: %v", err)
	}
	if got, want := decodeSlowStatementThreshold(t, reader), SlowStatementThreshold(); got != want {
		t.Errorf("db.sqlite.slow-statement-threshold = %v, want %v", got, want)
	}
}

// TestSlowStatementConfigReader checks that ConfigReader gives speed the
// threshold from SlowStatementThreshold.
func TestSlowStatementConfigReader(t *testing.T) {
	t.Setenv("GATE_TIME_SCALE", "2")
	reader := ConfigReader(t, "file:slow-test.db")
	if got, want := decodeSlowStatementThreshold(t, reader), SlowStatementThreshold(); got != want {
		t.Errorf("db.sqlite.slow-statement-threshold = %v, want %v", got, want)
	}
}
