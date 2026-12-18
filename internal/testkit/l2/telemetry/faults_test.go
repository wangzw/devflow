package telemetry

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	speeddb "github.com/vislake/speed/pkg/db"
	"gorm.io/gorm"
)

var errTelemetryWriteInjected = errors.New("testkit: injected telemetry write failure")

type callbackProcessor interface {
	Get(string) func(*gorm.DB)
	Replace(string, func(*gorm.DB)) error
}

// telemetryWriteFault is a GORM plugin that fails write statements touching
// telemetry tables while active, leaving session and other writes unaffected.
type telemetryWriteFault struct {
	active atomic.Bool
}

func (f *telemetryWriteFault) Plugin() speeddb.Plugin { return speeddb.Plugin{Plugin: f} }

func (f *telemetryWriteFault) Name() string { return "testkit:telemetry-write-fault" }

func (f *telemetryWriteFault) SetActive(active bool) { f.active.Store(active) }

func (f *telemetryWriteFault) Initialize(g *gorm.DB) error {
	registrations := []struct {
		name string
		proc callbackProcessor
	}{
		{"gorm:create", g.Callback().Create()},
		{"gorm:update", g.Callback().Update()},
		{"gorm:delete", g.Callback().Delete()},
		{"gorm:raw", g.Callback().Raw()},
		{"gorm:query", g.Callback().Query()},
		{"gorm:row", g.Callback().Row()},
	}
	for _, registration := range registrations {
		original := registration.proc.Get(registration.name)
		if original == nil {
			return fmt.Errorf("testkit: GORM callback %q not found", registration.name)
		}
		if err := registration.proc.Replace(registration.name, f.wrap(original)); err != nil {
			return err
		}
	}
	return nil
}

func (f *telemetryWriteFault) wrap(original func(*gorm.DB)) func(*gorm.DB) {
	return func(tx *gorm.DB) {
		if !f.active.Load() || tx.Error != nil || tx.DryRun || tx.Statement == nil || tx.Statement.ConnPool == nil {
			original(tx)
			return
		}
		inner := tx.Statement.ConnPool
		tx.Statement.ConnPool = &telemetryFaultPool{inner: inner, fault: f}
		defer func() { tx.Statement.ConnPool = inner }()
		original(tx)
	}
}

func isTelemetryWrite(query string) bool {
	text := strings.TrimSpace(query)
	upper := strings.ToUpper(text)
	write := false
	for _, prefix := range []string{"INSERT", "UPDATE", "DELETE", "REPLACE"} {
		if strings.HasPrefix(upper, prefix) {
			write = true
			break
		}
	}
	return write && strings.Contains(strings.ToLower(text), "telemetry_")
}

type telemetryFaultPool struct {
	inner gorm.ConnPool
	fault *telemetryWriteFault
}

func (p *telemetryFaultPool) check(query string) error {
	if p.fault.active.Load() && isTelemetryWrite(query) {
		return errTelemetryWriteInjected
	}
	return nil
}

func (p *telemetryFaultPool) PrepareContext(ctx context.Context, query string) (*sql.Stmt, error) {
	if err := p.check(query); err != nil {
		return nil, err
	}
	return p.inner.PrepareContext(ctx, query)
}

func (p *telemetryFaultPool) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if err := p.check(query); err != nil {
		return nil, err
	}
	return p.inner.ExecContext(ctx, query, args...)
}

func (p *telemetryFaultPool) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if err := p.check(query); err != nil {
		return nil, err
	}
	return p.inner.QueryContext(ctx, query, args...)
}

func (p *telemetryFaultPool) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if err := p.check(query); err != nil {
		return failingTelemetryRow(err)
	}
	return p.inner.QueryRowContext(ctx, query, args...)
}

type failingTelemetryConnector struct{ err error }

func (c failingTelemetryConnector) Connect(context.Context) (driver.Conn, error) {
	return nil, c.err
}

func (c failingTelemetryConnector) Driver() driver.Driver {
	return failingTelemetryDriver(c)
}

type failingTelemetryDriver struct{ err error }

func (d failingTelemetryDriver) Open(string) (driver.Conn, error) {
	return nil, d.err
}

var failingRows sync.Map

func failingTelemetryRow(err error) *sql.Row {
	var db *sql.DB
	if cached, ok := failingRows.Load(err); ok {
		db = cached.(*sql.DB)
	} else {
		db = sql.OpenDB(failingTelemetryConnector{err: err})
		failingRows.Store(err, db)
	}
	return db.QueryRowContext(context.Background(), "")
}

// cleanupDeleteProbe records the rows affected by each DELETE statement the
// service runs against telemetry tables.
type cleanupDeleteProbe struct {
	mu      sync.Mutex
	deletes []int64
}

func (p *cleanupDeleteProbe) Plugin() speeddb.Plugin { return speeddb.Plugin{Plugin: p} }

func (p *cleanupDeleteProbe) Name() string { return "testkit:cleanup-delete-probe" }

func (p *cleanupDeleteProbe) Initialize(g *gorm.DB) error {
	raw := g.Callback().Raw()
	original := raw.Get("gorm:raw")
	if original == nil {
		return errors.New(`testkit: GORM callback "gorm:raw" not found`)
	}
	return raw.Replace("gorm:raw", func(tx *gorm.DB) {
		query := ""
		if tx.Statement != nil {
			query = tx.Statement.SQL.String()
		}
		original(tx)
		upper := strings.ToUpper(strings.TrimSpace(query))
		if tx.Error == nil && strings.HasPrefix(upper, "DELETE") && strings.Contains(strings.ToLower(query), "telemetry_") {
			p.mu.Lock()
			p.deletes = append(p.deletes, tx.RowsAffected)
			p.mu.Unlock()
		}
	})
}

func (p *cleanupDeleteProbe) Rows() []int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]int64(nil), p.deletes...)
}
