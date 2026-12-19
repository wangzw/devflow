package telemetry

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/vislake/speed/pkg/core"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/ledger"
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

type fakeChangeCall struct {
	After int64
	Limit int
}

type fakeLedger struct {
	ledger.Service
	mu                sync.Mutex
	links             []ledger.AgentLink
	changes           []ledger.Change
	agentLinkFilters  []ledger.LinkFilter
	changeCalls       []fakeChangeCall
	agentLinkFailures []error
	changeFailures    []error

	agentLinksEnter   chan struct{}
	agentLinksRelease chan struct{}
	agentLinksHookErr error
}

func newFakeLedger() *fakeLedger { return &fakeLedger{} }

func (f *fakeLedger) setLinks(links []ledger.AgentLink) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.links = append([]ledger.AgentLink(nil), links...)
}

func (f *fakeLedger) setChanges(changes []ledger.Change) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.changes = append([]ledger.Change(nil), changes...)
	sort.Slice(f.changes, func(i, j int) bool { return f.changes[i].Seq < f.changes[j].Seq })
}

func (f *fakeLedger) failNextAgentLinks(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.agentLinkFailures = append(f.agentLinkFailures, err)
}

func (f *fakeLedger) blockNextAgentLinks(entered, release chan struct{}, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.agentLinksEnter = entered
	f.agentLinksRelease = release
	f.agentLinksHookErr = err
}

func (f *fakeLedger) failNextChanges(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.changeFailures = append(f.changeFailures, err)
}

func (f *fakeLedger) agentLinkFilterSnapshot() []ledger.LinkFilter {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]ledger.LinkFilter(nil), f.agentLinkFilters...)
}

func (f *fakeLedger) changeCallSnapshot() []fakeChangeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeChangeCall(nil), f.changeCalls...)
}

func (f *fakeLedger) AgentLinks(_ *gorm.DB, filter ledger.LinkFilter) ([]ledger.AgentLink, error) {
	f.mu.Lock()
	f.agentLinkFilters = append(f.agentLinkFilters, filter)
	var fail error
	if len(f.agentLinkFailures) > 0 {
		fail = f.agentLinkFailures[0]
		f.agentLinkFailures = f.agentLinkFailures[1:]
	}
	enter, release, hookErr := f.agentLinksEnter, f.agentLinksRelease, f.agentLinksHookErr
	f.agentLinksEnter, f.agentLinksRelease, f.agentLinksHookErr = nil, nil, nil
	links := append([]ledger.AgentLink(nil), f.links...)
	f.mu.Unlock()
	if enter != nil {
		close(enter)
		<-release
		return nil, hookErr
	}
	if fail != nil {
		return nil, fail
	}
	out := make([]ledger.AgentLink, 0, len(links))
	for _, link := range links {
		if filter.Active && !link.RemovedAt.IsZero() {
			continue
		}
		if filter.Project != 0 && link.Project != filter.Project {
			continue
		}
		if filter.Kind != "" && link.Kind != filter.Kind {
			continue
		}
		if filter.Ref != "" && link.Ref != filter.Ref {
			continue
		}
		if filter.ID != 0 && link.ID != filter.ID {
			continue
		}
		if len(filter.Items) > 0 {
			found := false
			for _, item := range filter.Items {
				if item == link.Item {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}
		out = append(out, link)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (f *fakeLedger) Changes(_ *gorm.DB, after int64, limit int) ([]ledger.Change, error) {
	f.mu.Lock()
	f.changeCalls = append(f.changeCalls, fakeChangeCall{After: after, Limit: limit})
	var fail error
	if len(f.changeFailures) > 0 {
		fail = f.changeFailures[0]
		f.changeFailures = f.changeFailures[1:]
	}
	changes := append([]ledger.Change(nil), f.changes...)
	f.mu.Unlock()
	if fail != nil {
		return nil, fail
	}
	if limit <= 0 {
		return nil, fmt.Errorf("telemetry test: Changes limit %d must be positive", limit)
	}
	sort.Slice(changes, func(i, j int) bool { return changes[i].Seq < changes[j].Seq })
	out := make([]ledger.Change, 0, limit)
	for _, change := range changes {
		if change.Seq <= after {
			continue
		}
		out = append(out, change)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}
