package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	sqlite "github.com/vislake/speed/pkg/db/sqlite"
	speedhttp "github.com/vislake/speed/pkg/http"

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
	document, err := speedConfigDocument(c, paths)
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
		t.Errorf("http.listeners.main.address = %v，想要 %q", main["address"], c.Address)
	}
	if main["write-timeout"] != c.WriteTimeout.String() {
		t.Errorf("http.listeners.main.write-timeout = %v，想要 %q", main["write-timeout"], c.WriteTimeout.String())
	}
	if main["drain-timeout"] != c.Drain.String() {
		t.Errorf("http.listeners.main.drain-timeout = %v，想要 %q", main["drain-timeout"], c.Drain.String())
	}

	logSection := tree["log"].(map[string]any)
	if logSection["level"] != c.LogLevel {
		t.Errorf("log.level = %v，想要 %q", logSection["level"], c.LogLevel)
	}
	outputs, ok := logSection["outputs"].([]any)
	if !ok || len(outputs) != 1 {
		t.Fatalf("log.outputs = %#v，想要一个输出", logSection["outputs"])
	}
	output := outputs[0].(map[string]any)
	for key, want := range map[string]string{"to": "file", "format": "json", "path": paths.Log} {
		if output[key] != want {
			t.Errorf("log.outputs[0].%s = %v，想要 %q", key, output[key], want)
		}
	}
	dbSection := tree["db"].(map[string]any)
	sqliteSection := dbSection["sqlite"].(map[string]any)
	if sqliteSection["dsn"] != dbtx.DSN(paths.Database) {
		t.Errorf("db.sqlite.dsn = %v，想要 %q", sqliteSection["dsn"], dbtx.DSN(paths.Database))
	}
}

// TestStartErrorTypes checks the exported start error kinds, the identity of
// ErrDrainTimeout, and StartError unwrapping.
func TestStartErrorTypes(t *testing.T) {
	t.Parallel()
	if !errors.Is(fmt.Errorf("wrapped: %w", ErrDrainTimeout), speedhttp.ErrDrainTimeout) ||
		!errors.Is(fmt.Errorf("wrapped: %w", speedhttp.ErrDrainTimeout), ErrDrainTimeout) {
		t.Fatal("ErrDrainTimeout 与 speed 的 http.ErrDrainTimeout 不是同一个值")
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
			t.Errorf("StartErrorKind %q，想要 %q", kind, want)
		}
	}
	cause := errors.New("原因")
	startErr := &StartError{Kind: StartModule, Detail: "启动失败", Err: cause}
	if !errors.Is(startErr, cause) {
		t.Error("StartError 没有 unwrap 到 Err")
	}
	if startErr.Error() != "启动失败" {
		t.Errorf("StartError.Error() = %q，想要中文说明", startErr.Error())
	}
}

// TestStartInstanceRetainsHandles checks that a started Instance retains the
// teardown handles and callback closures.
func TestStartInstanceRetainsHandles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	inst := startTestStart(t, context.Background(), startTestOptions(dir, startTestConfig(dir), nil))
	if inst.cancel == nil {
		t.Error("实例没有保留 cancel")
	}
	if inst.lock == nil {
		t.Error("实例没有保留锁")
	}
	if inst.driveDone == nil {
		t.Error("实例没有保留 Drive 完成信号")
	}
	if inst.stderr == nil {
		t.Error("实例没有保留 Stderr 输出")
	}
	if inst.registry == nil {
		t.Error("实例没有保留注册表")
	}
	if inst.dbModule.Name != sqlite.ModuleName {
		t.Errorf("数据库模块名 = %q，想要 %q", inst.dbModule.Name, sqlite.ModuleName)
	}
	if inst.logModule.Name != "log" {
		t.Errorf("日志模块名 = %q，想要 log", inst.logModule.Name)
	}
	if inst.httpInstance == nil || inst.dbInstance == nil || inst.logInstance == nil {
		t.Errorf("实例没有保留模块对象：http=%v db=%v log=%v", inst.httpInstance, inst.dbInstance, inst.logInstance)
	}
	if inst.closeDB == nil || inst.closeLog == nil {
		t.Error("实例没有保留数据库和日志关闭器")
	}
	if inst.stopping || inst.killed {
		t.Error("刚启动的实例不应处于停止或中断状态")
	}
}
