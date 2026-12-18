package l3

import (
	"database/sql"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	_ "github.com/glebarez/go-sqlite"
	collectorlogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	logsv1 "go.opentelemetry.io/proto/otlp/logs/v1"
	"google.golang.org/protobuf/proto"

	"github.com/wangzw/devflow/internal/testkit"
)

// TestTelemetryReceiveRestartAndCorruption checks with the real program that
// telemetry batches are written, a restart starts a new run for the same
// session, a corrupt database refuses startup without changing files, and a
// rebuilt empty database loses telemetry before accepting it again.
func TestTelemetryReceiveRestartAndCorruption(t *testing.T) {
	f := newProcessFixture(t, withProcessConfig(func(c *processConfig) {
		c.PollInterval = 24 * time.Hour
		c.ReconcileInterval = 24 * time.Hour
	}))
	dbPath := filepath.Join(f.dataDir, "state.db")
	const sessionKey = "l3-telemetry-session-key"

	first := restartStartServe(t, f, nil)
	session := testkit.Connect(t, restartBaseURL(f), sessionKey)
	registerSession(t, session, "", "", "engineer-l3")
	if result := session.Export("logs", l3TelemetryLogs(t, 200, 1), false); result.Err != nil || result.Status != http.StatusOK || result.PartialSuccess != nil {
		t.Fatalf("first export = %+v, want 200 without partial success", result)
	}
	restartWaitFor(t, 15*time.Second, "200 telemetry events after first export", func() bool {
		events, err := l3TelemetryCount(f, "telemetry_events")
		return err == nil && events == 200
	})
	if runs, err := l3TelemetryCount(f, "telemetry_runs"); err != nil || runs != 1 {
		t.Fatalf("telemetry runs after first export = %d, err %v; want 1", runs, err)
	}

	stopRes := first.stop(t, syscall.SIGTERM)
	if stopRes.Code != 0 || stopRes.Signal != 0 {
		t.Fatalf("stopping first service = %s, want exit code 0; stderr:\n%s", exitDescription(stopRes.Code, stopRes.Signal), strings.TrimRight(stopRes.Stderr, "\n"))
	}
	assertServeOutputClean(t, stopRes)

	second := restartRestartServe(t, f, nil)
	if result := session.Export("logs", l3TelemetryLogs(t, 200, 201), true); result.Err != nil || result.Status != http.StatusOK || result.PartialSuccess != nil {
		t.Fatalf("second export = %+v, want 200 without partial success", result)
	}
	restartWaitFor(t, 15*time.Second, "400 telemetry events and 2 runs after restart", func() bool {
		events, err := l3TelemetryCount(f, "telemetry_events")
		if err != nil || events != 400 {
			return false
		}
		runs, err := l3TelemetryCount(f, "telemetry_runs")
		return err == nil && runs == 2
	})
	stopRes = second.stop(t, syscall.SIGTERM)
	if stopRes.Code != 0 || stopRes.Signal != 0 {
		t.Fatalf("stopping second service = %s, want exit code 0; stderr:\n%s", exitDescription(stopRes.Code, stopRes.Signal), strings.TrimRight(stopRes.Stderr, "\n"))
	}
	assertServeOutputClean(t, stopRes)

	corruptMiddlePage(t, dbPath)
	corruptSnapshot := snapshotDurableFiles(t, dbPath)
	failed := f.startServe(t)
	failedRes := failed.waitReady(t, f.readyURL())
	if !failedRes.Exited || failedRes.ExitCode != 1 || failedRes.ExitSignal != 0 {
		t.Fatalf("devflow serve with corrupt telemetry database = %+v, want exit code 1", failedRes)
	}
	for _, want := range []string{dbPath, "state.db-wal", "state.db-shm", "Move", "empty ledger"} {
		if !strings.Contains(failedRes.Stderr, want) {
			t.Errorf("corrupt startup stderr %q does not contain %q", failedRes.Stderr, want)
		}
	}
	assertSnapshotUnchanged(t, dbPath, corruptSnapshot, "after failed startup on corrupt telemetry database")

	backupDir := filepath.Join(f.dir, "corrupt-telemetry-backup")
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		t.Fatalf("create backup directory %s: %v", backupDir, err)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		src := dbPath + suffix
		if _, err := os.Stat(src); os.IsNotExist(err) {
			continue
		} else if err != nil {
			t.Fatalf("stat %s: %v", src, err)
		}
		if err := os.Rename(src, filepath.Join(backupDir, filepath.Base(src))); err != nil {
			t.Fatalf("move %s: %v", src, err)
		}
	}

	rebuilt := restartStartServe(t, f, nil)
	if events, err := l3TelemetryCount(f, "telemetry_events"); err != nil || events != 0 {
		t.Fatalf("telemetry events after rebuild = %d, err %v; want 0", events, err)
	}
	if runs, err := l3TelemetryCount(f, "telemetry_runs"); err != nil || runs != 0 {
		t.Fatalf("telemetry runs after rebuild = %d, err %v; want 0", runs, err)
	}
	fresh := testkit.Connect(t, restartBaseURL(f), "l3-telemetry-rebuilt-key")
	registerSession(t, fresh, "", "", "engineer-l3-rebuilt")
	if result := fresh.Export("logs", l3TelemetryLogs(t, 200, 1), false); result.Err != nil || result.Status != http.StatusOK || result.PartialSuccess != nil {
		t.Fatalf("rebuilt export = %+v, want 200 without partial success", result)
	}
	restartWaitFor(t, 15*time.Second, "200 telemetry events after rebuild", func() bool {
		events, err := l3TelemetryCount(f, "telemetry_events")
		return err == nil && events == 200
	})
	stopRes = rebuilt.stop(t, syscall.SIGTERM)
	if stopRes.Code != 0 || stopRes.Signal != 0 {
		t.Fatalf("stopping rebuilt service = %s, want exit code 0; stderr:\n%s", exitDescription(stopRes.Code, stopRes.Signal), strings.TrimRight(stopRes.Stderr, "\n"))
	}
	assertServeOutputClean(t, stopRes)
}

func l3TelemetryLogs(t *testing.T, count int, startSequence int64) []byte {
	t.Helper()
	at := time.Now().UTC().Add(-time.Second)
	records := make([]*logsv1.LogRecord, count)
	for i := range records {
		attrs := map[string]*commonv1.AnyValue{
			"event.name":      {Value: &commonv1.AnyValue_StringValue{StringValue: "user_prompt"}},
			"event.sequence":  {Value: &commonv1.AnyValue_IntValue{IntValue: startSequence + int64(i)}},
			"event.timestamp": {Value: &commonv1.AnyValue_StringValue{StringValue: at.Format(time.RFC3339Nano)}},
			"prompt_length":   {Value: &commonv1.AnyValue_IntValue{IntValue: 10}},
		}
		values := make([]*commonv1.KeyValue, 0, len(attrs))
		for _, key := range []string{"event.name", "event.sequence", "event.timestamp", "prompt_length"} {
			values = append(values, &commonv1.KeyValue{Key: key, Value: attrs[key]})
		}
		records[i] = &logsv1.LogRecord{
			EventName:    "user_prompt",
			TimeUnixNano: uint64(at.UnixNano()),
			Attributes:   values,
		}
	}
	data, err := proto.Marshal(&collectorlogs.ExportLogsServiceRequest{
		ResourceLogs: []*logsv1.ResourceLogs{{
			ScopeLogs: []*logsv1.ScopeLogs{{LogRecords: records}},
		}},
	})
	if err != nil {
		t.Fatalf("marshal telemetry logs: %v", err)
	}
	return data
}

func l3TelemetryCount(f *processFixture, table string) (int64, error) {
	path := filepath.Join(f.dataDir, "state.db")
	db, err := sql.Open("sqlite", readOnlyDSN(path))
	if err != nil {
		return 0, err
	}
	defer func() { _ = db.Close() }()
	var count int64
	query := fmt.Sprintf(`SELECT count(*) FROM %s`, table)
	if err := db.QueryRow(query).Scan(&count); err != nil {
		return 0, err
	}
	return count, nil
}
