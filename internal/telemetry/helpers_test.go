package telemetry

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/vislake/speed/pkg/core"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

func loadMigrationFiles(t testing.TB) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join("migrations", "sqlite"))
	if err != nil {
		t.Fatalf("read migration directory: %v", err)
	}
	files := make(map[string]string, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		data, readErr := os.ReadFile(filepath.Join("migrations", "sqlite", entry.Name()))
		if readErr != nil {
			t.Fatalf("read migration %s: %v", entry.Name(), readErr)
		}
		files[entry.Name()] = string(data)
	}
	if len(files) == 0 {
		t.Fatal("no migration files found")
	}
	return files
}

func openTelemetryTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	return dbtest.Open(t, dbtest.Migrations(t, loadMigrationFiles(t)))
}

func openTelemetryTestDBWithFault(t *testing.T) (*gorm.DB, *dbtest.WriteFault) {
	t.Helper()
	fault := dbtest.NewWriteFault()
	module := core.Module{
		Name:      "test-telemetry-fault",
		Resources: []any{fault.Plugin()},
	}
	return dbtest.Open(t, dbtest.Migrations(t, loadMigrationFiles(t)), module), fault
}

func storeBatch(t testing.TB, db *gorm.DB, batch Batch, cached map[string]RunID) (WriteResult, error) {
	t.Helper()
	var result WriteResult
	err := dbtx.Write(context.Background(), db, func(tx *gorm.DB) error {
		var storeErr error
		result, storeErr = StoreBatch(tx, batch, cached)
		return storeErr
	})
	return result, err
}

func mustStoreBatch(t testing.TB, db *gorm.DB, batch Batch, cached map[string]RunID) WriteResult {
	t.Helper()
	result, err := storeBatch(t, db, batch, cached)
	if err != nil {
		t.Fatalf("StoreBatch: %v", err)
	}
	return result
}

func mustWhitelistEvent(t testing.TB, record LogRecord) Event {
	t.Helper()
	event, kept := WhitelistEvent(record)
	if !kept {
		t.Fatalf("WhitelistEvent(%q) not kept", record.Name)
	}
	return event
}

func mustWhitelistPoint(t testing.TB, record MetricPoint) Point {
	t.Helper()
	point, kept := WhitelistPoint(record)
	if !kept {
		t.Fatalf("WhitelistPoint(%q) not kept", record.Name)
	}
	return point
}

func makeBatchEvent(t testing.TB, key string, sid session.SessionID, receivedAt time.Time, name string, sequence int64, at time.Time, attrs map[string]AttributeValue) BatchEvent {
	t.Helper()
	return BatchEvent{
		Key:        key,
		SessionID:  sid,
		ReceivedAt: receivedAt,
		Event: mustWhitelistEvent(t, LogRecord{
			Name:     name,
			Sequence: sequence,
			At:       at,
			Attrs:    attrs,
		}),
	}
}

func makeBatchPoint(t testing.TB, key string, sid session.SessionID, receivedAt time.Time, metric string, startAt, at time.Time, value float64, attrs map[string]AttributeValue) BatchPoint {
	t.Helper()
	return BatchPoint{
		Key:        key,
		SessionID:  sid,
		ReceivedAt: receivedAt,
		Point: mustWhitelistPoint(t, MetricPoint{
			Name:    metric,
			StartAt: startAt,
			At:      at,
			Value:   value,
			Attrs:   attrs,
		}),
	}
}
