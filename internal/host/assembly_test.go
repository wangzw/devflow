package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	sqlite "github.com/vislake/speed/pkg/db/sqlite"
	speedhttp "github.com/vislake/speed/pkg/http"
	"github.com/vislake/speed/pkg/webui"

	"github.com/wangzw/devflow/internal/dbtx"
)

// TestStartConfigDocumentValues checks that the generated speed configuration
// document carries the listener and log settings and database locator.
func TestStartConfigDocumentValues(t *testing.T) {
	t.Parallel()
	c := Config{
		DataDir:      filepath.Join(t.TempDir(), "data"),
		LogLevel:     "debug",
		Address:      "127.0.0.1:41234",
		WriteTimeout: 7 * time.Second,
		Drain:        13 * time.Second,
	}
	paths := pathsOf(c.DataDir)
	document, err := speedConfigDocument(c, paths, nil)
	if err != nil {
		t.Fatalf("speedConfigDocument: %v", err)
	}
	var tree map[string]any
	if err := json.Unmarshal(document, &tree); err != nil {
		t.Fatalf("decode document %s: %v", document, err)
	}
	httpSection := tree["http"].(map[string]any)
	listeners := httpSection["listeners"].(map[string]any)
	main := listeners["main"].(map[string]any)
	if main["address"] != c.Address {
		t.Errorf("http.listeners.main.address = %v, want %q", main["address"], c.Address)
	}
	if main["write-timeout"] != c.WriteTimeout.String() {
		t.Errorf("http.listeners.main.write-timeout = %v, want %q", main["write-timeout"], c.WriteTimeout.String())
	}
	if main["drain-timeout"] != c.Drain.String() {
		t.Errorf("http.listeners.main.drain-timeout = %v, want %q", main["drain-timeout"], c.Drain.String())
	}

	logSection := tree["log"].(map[string]any)
	if logSection["level"] != c.LogLevel {
		t.Errorf("log.level = %v, want %q", logSection["level"], c.LogLevel)
	}
	outputs, ok := logSection["outputs"].([]any)
	if !ok || len(outputs) != 1 {
		t.Fatalf("log.outputs = %#v, want one output", logSection["outputs"])
	}
	output := outputs[0].(map[string]any)
	for key, want := range map[string]string{"to": "file", "format": "json", "path": paths.Log} {
		if output[key] != want {
			t.Errorf("log.outputs[0].%s = %v, want %q", key, output[key], want)
		}
	}
	dbSection := tree["db"].(map[string]any)
	sqliteSection := dbSection["sqlite"].(map[string]any)
	if sqliteSection["dsn"] != dbtx.DSN(paths.Database) {
		t.Errorf("db.sqlite.dsn = %v, want %q", sqliteSection["dsn"], dbtx.DSN(paths.Database))
	}
	if _, present := tree["webui"]; present {
		t.Errorf("document carries a webui section without a webui module: %s", document)
	}
}

// TestStartConfigDocumentWebUISection checks that the generated speed
// configuration carries webui.endpoint dashboard exactly when the module list
// contains a webui module.
func TestStartConfigDocumentWebUISection(t *testing.T) {
	t.Parallel()
	c := Config{DataDir: filepath.Join(t.TempDir(), "data")}
	paths := pathsOf(c.DataDir)
	modules := []core.Module{{Name: "external"}, {Name: webui.ModuleName}}
	document, err := speedConfigDocument(c, paths, modules)
	if err != nil {
		t.Fatalf("speedConfigDocument: %v", err)
	}
	var tree map[string]any
	if err := json.Unmarshal(document, &tree); err != nil {
		t.Fatalf("decode document %s: %v", document, err)
	}
	section, ok := tree["webui"].(map[string]any)
	if !ok {
		t.Fatalf("webui section = %#v, want an object; document %s", tree["webui"], document)
	}
	if section["endpoint"] != endpointDashboardName {
		t.Errorf("webui.endpoint = %v, want %q", section["endpoint"], endpointDashboardName)
	}
	if len(section) != 1 {
		t.Errorf("webui section has %d keys, want only endpoint: %#v", len(section), section)
	}
}

// TestStartErrorTypes checks the exported start error kinds, the identity of
// ErrDrainTimeout, and StartError unwrapping.
func TestStartErrorTypes(t *testing.T) {
	t.Parallel()
	if !errors.Is(fmt.Errorf("wrapped: %w", ErrDrainTimeout), speedhttp.ErrDrainTimeout) ||
		!errors.Is(fmt.Errorf("wrapped: %w", speedhttp.ErrDrainTimeout), ErrDrainTimeout) {
		t.Fatal("ErrDrainTimeout is not the same value as speed's http.ErrDrainTimeout")
	}
	kinds := map[StartErrorKind]string{
		StartLocked:           "locked",
		StartConfig:           "config",
		StartDataDir:          "data-dir",
		StartCorrupt:          "corrupt",
		StartUnknownMigration: "unknown-migration",
		StartMigration:        "migration",
		StartPortInUse:        "port-in-use",
		StartModule:           "module",
	}
	for kind, want := range kinds {
		if string(kind) != want {
			t.Errorf("StartErrorKind %q, want %q", kind, want)
		}
	}
	cause := errors.New("cause")
	startErr := &StartError{Kind: StartModule, Detail: "startup failed", Err: cause}
	if !errors.Is(startErr, cause) {
		t.Error("StartError does not unwrap to Err")
	}
	if startErr.Error() != "startup failed" {
		t.Errorf("StartError.Error() = %q, want the explanation", startErr.Error())
	}
}

// TestStartInstanceRetainsHandles checks that a started Instance retains the
// teardown handles and callback closures.
func TestStartInstanceRetainsHandles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	inst := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), nil))
	if inst.cancel == nil {
		t.Error("instance did not keep cancel")
	}
	if inst.lock == nil {
		t.Error("instance did not keep the lock")
	}
	if inst.driveDone == nil {
		t.Error("instance did not keep the Drive completion signal")
	}
	if inst.stderr == nil {
		t.Error("instance did not keep Stderr output")
	}
	if inst.registry == nil {
		t.Error("instance did not keep the registry")
	}
	if inst.dbModule.Name != sqlite.ModuleName {
		t.Errorf("database module name = %q, want %q", inst.dbModule.Name, sqlite.ModuleName)
	}
	if inst.logModule.Name != "log" {
		t.Errorf("log module name = %q, want log", inst.logModule.Name)
	}
	if inst.httpInstance == nil || inst.dbInstance == nil || inst.logInstance == nil {
		t.Errorf("instance did not keep module objects: http=%v db=%v log=%v", inst.httpInstance, inst.dbInstance, inst.logInstance)
	}
	if inst.closeDB == nil || inst.closeLog == nil {
		t.Error("instance did not keep database and log closers")
	}
	if inst.stopping || inst.killed {
		t.Error("a freshly started instance should not be stopping or killed")
	}
}
