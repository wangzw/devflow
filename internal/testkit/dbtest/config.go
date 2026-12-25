package dbtest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/vislake/speed/pkg/config"
	jsonformat "github.com/vislake/speed/pkg/config/format/json"
	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	"github.com/vislake/speed/pkg/db/sqlite"
)

// ConfigReader returns the configuration reader dbtest supplies under
// config.ModuleName, loading dsn as db.sqlite.dsn through speed's configuration
// loader. The loader's diagnostics go to t's log, not to standard error. The
// slow-statement threshold in the configuration is SlowStatementThreshold.
func ConfigReader(t testing.TB, dsn string) config.Reader {
	t.Helper()
	reader, err := loadConfigReader(t, t.Context(), dsn)
	if err != nil {
		t.Fatalf("%v", err)
	}
	return reader
}

func loadConfigReader(t testing.TB, ctx context.Context, dsn string) (config.Reader, error) {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"db": map[string]any{
			"sqlite": map[string]any{
				"dsn":                             dsn,
				speeddb.SlowStatementThresholdKey: SlowStatementThreshold().String(),
			},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("dbtest: encoding SQLite configuration: %w", err)
	}
	reg := core.New()
	reg.Register(jsonformat.Module())
	reg.Register(sqlite.Module())
	reg.Register(core.Module{
		Name: "dbtest-config-source",
		Resources: []any{
			config.Source(dbtestConfigSource{document: body}),
			config.HostIdentity{DefaultLocator: "dbtest:config"},
		},
	})
	var diagnostics bytes.Buffer
	reader, err := config.LoadWith(ctx, reg, nil, config.LoadOptions{Stderr: &diagnostics})
	logDiagnostics(t, &diagnostics)
	if err != nil {
		return nil, fmt.Errorf("dbtest: loading SQLite configuration: %w", err)
	}
	return reader, nil
}

func logDiagnostics(t testing.TB, diagnostics *bytes.Buffer) {
	t.Helper()
	for _, line := range strings.Split(strings.TrimSuffix(diagnostics.String(), "\n"), "\n") {
		if line != "" {
			t.Log(line)
		}
	}
}

type dbtestConfigSource struct{ document []byte }

func (dbtestConfigSource) Scheme() string { return "dbtest" }

func (s dbtestConfigSource) Fetch(context.Context, *url.URL) ([]byte, string, error) {
	return bytes.Clone(s.document), "json", nil
}
