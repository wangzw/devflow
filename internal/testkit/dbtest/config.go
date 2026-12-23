package dbtest

import (
	"bytes"
	"context"
	"encoding/json"
	"net/url"
	"testing"

	"github.com/vislake/speed/pkg/config"
	jsonformat "github.com/vislake/speed/pkg/config/format/json"
	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/db/sqlite"
)

// ConfigReader returns the configuration reader dbtest supplies under
// config.ModuleName, loading dsn as db.sqlite.dsn through speed's configuration
// loader.
func ConfigReader(t testing.TB, dsn string) config.Reader {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"db": map[string]any{
			"sqlite": map[string]any{"dsn": dsn},
		},
	})
	if err != nil {
		t.Fatalf("dbtest: encoding SQLite configuration: %v", err)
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
	reader, err := config.Load(t.Context(), reg, nil)
	if err != nil {
		t.Fatalf("dbtest: loading SQLite configuration: %v", err)
	}
	return reader
}

type dbtestConfigSource struct{ document []byte }

func (dbtestConfigSource) Scheme() string { return "dbtest" }

func (s dbtestConfigSource) Fetch(context.Context, *url.URL) ([]byte, string, error) {
	return bytes.Clone(s.document), "json", nil
}
