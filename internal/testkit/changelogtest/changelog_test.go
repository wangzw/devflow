package changelogtest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/changelog"
	changelogdb "github.com/vislake/speed/pkg/changelog/db"
	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	"gorm.io/gorm"
)

// TestStartResolvesCapabilities checks that Start delivers the real changelog
// capabilities over the migrated tables and supports append, read, latest and
// StartAfter on the delivered database.
func TestStartResolvesCapabilities(t *testing.T) {
	const (
		appendedStream  = "test.events"
		continuedStream = "test.continued"
	)
	assembly := Start(t, Streams(
		changelog.Stream{Name: appendedStream, Retention: time.Hour},
		changelog.Stream{Name: continuedStream, Retention: time.Hour},
	))
	if assembly == nil {
		t.Fatal("Start returned a nil assembly")
	}
	if assembly.DB == nil {
		t.Fatal("Assembly.DB is nil")
	}
	if assembly.Log == nil {
		t.Fatal("Assembly.Log is nil")
	}
	if assembly.Starter == nil {
		t.Fatal("Assembly.Starter is nil")
	}

	record := changelog.Record{
		Kind:   "test.created",
		Key:    "key-1",
		Tenant: "tenant-1",
		Data:   json.RawMessage(`{"value":1}`),
	}
	var position int64
	if err := assembly.DB.Transaction(func(tx *gorm.DB) error {
		var err error
		position, err = assembly.Log.Append(tx, appendedStream, record)
		return err
	}); err != nil {
		t.Fatalf("appending to %q: %v", appendedStream, err)
	}
	if position != 1 {
		t.Errorf("first Append returned position %d, want 1", position)
	}

	latest, err := assembly.Log.Latest(assembly.DB, appendedStream)
	if err != nil {
		t.Fatalf("Latest of %q: %v", appendedStream, err)
	}
	if latest != 1 {
		t.Errorf("Latest of %q = %d, want 1", appendedStream, latest)
	}
	page, err := assembly.Log.Read(assembly.DB, appendedStream, 0, 10)
	if err != nil {
		t.Fatalf("Read of %q: %v", appendedStream, err)
	}
	if len(page.Entries) != 1 {
		t.Fatalf("Read of %q returned %d entries, want 1", appendedStream, len(page.Entries))
	}
	entry := page.Entries[0]
	if entry.Stream != appendedStream || entry.Position != 1 {
		t.Errorf("read entry stream/position = %q/%d, want %q/1", entry.Stream, entry.Position, appendedStream)
	}
	if entry.Kind != record.Kind || entry.Key != record.Key || entry.Tenant != record.Tenant {
		t.Errorf("read entry fields = kind %q key %q tenant %q, want %q %q %q",
			entry.Kind, entry.Key, entry.Tenant, record.Kind, record.Key, record.Tenant)
	}
	if string(entry.Data) != string(record.Data) {
		t.Errorf("read entry data = %s, want %s", entry.Data, record.Data)
	}

	if got := queryCount(t, assembly.DB, "SELECT COUNT(*) FROM changelog_streams"); got != 1 {
		t.Errorf("changelog_streams rows = %d, want 1", got)
	}
	if got := queryCount(t, assembly.DB, "SELECT COUNT(*) FROM changelog_entries"); got != 1 {
		t.Errorf("changelog_entries rows = %d, want 1", got)
	}
	if got := queryCount(t, assembly.DB, "SELECT COUNT(*) FROM changelog_positions"); got != 0 {
		t.Errorf("changelog_positions rows = %d, want 0", got)
	}
	if got := queryCount(t, assembly.DB,
		"SELECT COUNT(*) FROM db_migrations WHERE module = ? AND file = ?",
		changelogdb.ModuleName, "0001_changelog.sql"); got != 1 {
		t.Errorf("db_migrations rows for changelog.db/0001_changelog.sql = %d, want 1", got)
	}

	if err := assembly.DB.Transaction(func(tx *gorm.DB) error {
		return assembly.Starter.StartAfter(tx, continuedStream, 10)
	}); err != nil {
		t.Fatalf("StartAfter on %q: %v", continuedStream, err)
	}
	latest, err = assembly.Log.Latest(assembly.DB, continuedStream)
	if err != nil {
		t.Fatalf("Latest of %q after StartAfter: %v", continuedStream, err)
	}
	if latest != 10 {
		t.Errorf("Latest of %q after StartAfter(10) = %d, want 10", continuedStream, latest)
	}
	page, err = assembly.Log.Read(assembly.DB, continuedStream, 10, 10)
	if err != nil {
		t.Fatalf("Read of %q after StartAfter: %v", continuedStream, err)
	}
	if len(page.Entries) != 0 || page.Next != 10 || page.Floor != 11 || page.More {
		t.Errorf("Read(10) of started stream %q returned entries %d next %d floor %d more %v, want empty 10 11 false",
			continuedStream, len(page.Entries), page.Next, page.Floor, page.More)
	}
	var continuedPosition int64
	if err := assembly.DB.Transaction(func(tx *gorm.DB) error {
		var err error
		continuedPosition, err = assembly.Log.Append(tx, continuedStream, changelog.Record{Kind: "test.continued"})
		return err
	}); err != nil {
		t.Fatalf("appending after StartAfter on %q: %v", continuedStream, err)
	}
	if continuedPosition != 11 {
		t.Errorf("Append after StartAfter(10) returned position %d, want 11", continuedPosition)
	}
}

// TestStartConfiguresChangelogModule checks that changelog.db accepts explicit
// intervals, falls back to speed defaults for empty items, and rejects a
// non-positive poll interval.
func TestStartConfiguresChangelogModule(t *testing.T) {
	t.Run("explicit intervals", func(t *testing.T) {
		assembly := StartWith(t, Options{ChangelogItems: map[string]any{
			"poll-interval": "10ms",
			"retire-every":  "2h",
		}}, Streams(changelog.Stream{Name: "test.events"}))
		if assembly == nil || assembly.DB == nil || assembly.Log == nil || assembly.Starter == nil {
			t.Fatal("StartWith returned an incomplete assembly")
		}
	})

	t.Run("empty items use speed defaults", func(t *testing.T) {
		assembly := StartWith(t, Options{ChangelogItems: map[string]any{}},
			Streams(changelog.Stream{Name: "test.events"}))
		if assembly == nil || assembly.DB == nil || assembly.Log == nil || assembly.Starter == nil {
			t.Fatal("StartWith with empty ChangelogItems returned an incomplete assembly")
		}
	})

	t.Run("zero poll interval", func(t *testing.T) {
		assembly, stop, err := start(t, Options{ChangelogItems: map[string]any{"poll-interval": "0s"}},
			[]core.Module{Streams(changelog.Stream{Name: "test.events"})})
		if err == nil {
			if stop != nil {
				if stopErr := stop(); stopErr != nil {
					t.Errorf("stopping a wrongly accepted assembly: %v", stopErr)
				}
			}
			t.Fatal("start accepted poll-interval 0s")
		}
		if assembly != nil {
			t.Errorf("start returned an assembly with error %v", err)
		}
		if stop != nil {
			t.Error("start returned a stop function alongside an error")
		}
		if !strings.Contains(err.Error(), "changelog.db.poll-interval") {
			t.Errorf("start error %q does not name changelog.db.poll-interval", err)
		}
	})
}

// TestStartFailsOnStreamErrors checks that invalid or duplicate stream
// declarations fail start with changelog.db's sentinels and leave no drive
// running.
func TestStartFailsOnStreamErrors(t *testing.T) {
	cases := []struct {
		name    string
		modules []core.Module
		want    error
	}{
		{
			name: "duplicate stream in one module",
			modules: []core.Module{Streams(
				changelog.Stream{Name: "test.duplicate"},
				changelog.Stream{Name: "test.duplicate"},
			)},
			want: changelogdb.ErrDuplicateStream,
		},
		{
			name:    "empty stream name",
			modules: []core.Module{Streams(changelog.Stream{Name: ""})},
			want:    changelogdb.ErrInvalidStream,
		},
		{
			name:    "stream name over limit",
			modules: []core.Module{Streams(changelog.Stream{Name: strings.Repeat("a", 201)})},
			want:    changelogdb.ErrInvalidStream,
		},
		{
			name: "negative retention",
			modules: []core.Module{Streams(changelog.Stream{
				Name:      "test.negative",
				Retention: -time.Second,
			})},
			want: changelogdb.ErrInvalidStream,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assembly, stop, err := start(t, Options{}, tc.modules)
			if err == nil {
				if stop != nil {
					if stopErr := stop(); stopErr != nil {
						t.Errorf("stopping a wrongly accepted assembly: %v", stopErr)
					}
				}
				t.Fatal("start accepted invalid stream declarations")
			}
			if assembly != nil {
				t.Errorf("start returned an assembly with error %v", err)
			}
			if stop != nil {
				t.Error("start returned a stop function alongside an error")
			}
			if !errors.Is(err, tc.want) {
				t.Errorf("start error = %v, want an error wrapping %v", err, tc.want)
			}
		})
	}

	t.Run("no drive remains", func(t *testing.T) {
		assembly, stop, err := start(t, Options{},
			[]core.Module{Streams(changelog.Stream{Name: "test.events"})})
		if err != nil {
			t.Fatalf("start after failed stream declarations: %v", err)
		}
		if assembly == nil || stop == nil {
			t.Fatal("start returned an incomplete handle for a valid assembly")
		}
		if err := stop(); err != nil {
			t.Fatalf("stopping the follow-up assembly: %v", err)
		}
	})
}

type probeCapability interface {
	probeMarker()
}

type probeProduct struct {
	stream string

	mu        sync.Mutex
	phases    []string
	log       changelog.Log
	starter   changelog.Starter
	latest    int64
	latestErr error
}

func (*probeProduct) probeMarker() {}

func enabledPrepare(context.Context, *core.Registry) (core.Enablement, error) {
	return core.Enablement{State: core.StateEnabled}, nil
}

func probeModule(stream string) (core.Module, *probeProduct) {
	product := &probeProduct{stream: stream}
	record := func(phase string, logCap changelog.Log, starter changelog.Starter) {
		product.mu.Lock()
		defer product.mu.Unlock()
		product.phases = append(product.phases, phase)
		product.log = logCap
		product.starter = starter
	}
	return core.Module{
		Name: "test.probe",
		Requires: []core.Requirement{
			{Token: (*changelog.Log)(nil)},
			{Token: (*changelog.Starter)(nil)},
			{Token: (*speeddb.Database)(nil)},
		},
		Provides: []core.Provision{{Token: (*probeCapability)(nil)}},
		Prepare:  enabledPrepare,
		New: func(_ context.Context, reg *core.Registry) (any, error) {
			logCap, err := core.Resolve[changelog.Log](reg)
			if err != nil {
				return nil, err
			}
			starter, err := core.Resolve[changelog.Starter](reg)
			if err != nil {
				return nil, err
			}
			record("new", logCap, starter)
			return product, nil
		},
		Init: func(_ context.Context, reg *core.Registry, _ any) error {
			logCap, err := core.Resolve[changelog.Log](reg)
			if err != nil {
				return err
			}
			starter, err := core.Resolve[changelog.Starter](reg)
			if err != nil {
				return err
			}
			record("init", logCap, starter)
			return nil
		},
		Start: func(_ context.Context, reg *core.Registry, instance any) error {
			logCap, err := core.Resolve[changelog.Log](reg)
			if err != nil {
				return err
			}
			starter, err := core.Resolve[changelog.Starter](reg)
			if err != nil {
				return err
			}
			database, err := core.Resolve[speeddb.Database](reg)
			if err != nil {
				return err
			}
			latest, latestErr := logCap.Latest(database.DB(), product.stream)
			product.mu.Lock()
			product.phases = append(product.phases, "start")
			product.log = logCap
			product.starter = starter
			product.latest = latest
			product.latestErr = latestErr
			product.mu.Unlock()
			if latestErr != nil {
				return latestErr
			}
			if _, ok := instance.(probeCapability); !ok {
				return fmt.Errorf("probe instance %T does not provide probeCapability", instance)
			}
			return nil
		},
	}, product
}

// TestStartDrivesProbeModule checks that a consumer module depending only on
// the changelog capabilities receives them at every stage through StageStart
// and can read the log without knowing how changelog.db is assembled.
func TestStartDrivesProbeModule(t *testing.T) {
	const stream = "test.probe"
	module, product := probeModule(stream)
	assembly := Start(t, Streams(changelog.Stream{Name: stream}), module)

	product.mu.Lock()
	phases := slices.Clone(product.phases)
	logCap := product.log
	starter := product.starter
	latest := product.latest
	latestErr := product.latestErr
	product.mu.Unlock()

	if !slices.Equal(phases, []string{"new", "init", "start"}) {
		t.Errorf("probe phases = %v, want [new init start]", phases)
	}
	if latestErr != nil {
		t.Errorf("probe Latest at StageStart: %v", latestErr)
	}
	if latest != 0 {
		t.Errorf("probe Latest of empty stream = %d, want 0", latest)
	}
	if logCap == nil || logCap != assembly.Log {
		t.Error("probe resolved a changelog.Log different from Assembly.Log")
	}
	if starter == nil || starter != assembly.Starter {
		t.Error("probe resolved a changelog.Starter different from Assembly.Starter")
	}
}

type stopToken interface {
	stopMarker()
}

type stopProduct struct{}

func (*stopProduct) stopMarker() {}

type stopRecorder struct {
	mu    sync.Mutex
	stops []string
}

func (r *stopRecorder) record(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stops = append(r.stops, name)
}

func (r *stopRecorder) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.stops)
}

func stopOrderModules(recorder *stopRecorder) []core.Module {
	stopping := func(name string) func(context.Context, *core.Registry, any) error {
		return func(context.Context, *core.Registry, any) error {
			recorder.record(name)
			return nil
		}
	}
	first := core.Module{
		Name:     "test.first",
		Provides: []core.Provision{{Token: (*stopToken)(nil)}},
		Prepare:  enabledPrepare,
		New: func(context.Context, *core.Registry) (any, error) {
			return &stopProduct{}, nil
		},
		Stop: stopping("test.first"),
	}
	second := core.Module{
		Name:     "test.second",
		Requires: []core.Requirement{{Token: (*stopToken)(nil)}},
		Prepare:  enabledPrepare,
		New: func(_ context.Context, reg *core.Registry) (any, error) {
			if _, err := core.Resolve[stopToken](reg); err != nil {
				return nil, err
			}
			return &stopProduct{}, nil
		},
		Stop: stopping("test.second"),
	}
	return []core.Module{first, second}
}

// TestStartCleanupStopsModule checks that automatic and explicit cleanup stop
// modules in reverse dependency order.
func TestStartCleanupStopsModule(t *testing.T) {
	automatic := &stopRecorder{}
	t.Run("automatic cleanup", func(t *testing.T) {
		Start(t, stopOrderModules(automatic)...)
	})
	if got, want := automatic.snapshot(), []string{"test.second", "test.first"}; !slices.Equal(got, want) {
		t.Fatalf("automatic cleanup stopped modules in order %v, want %v", got, want)
	}

	explicit := &stopRecorder{}
	assembly, stop, err := start(t, Options{}, stopOrderModules(explicit))
	if err != nil {
		t.Fatalf("starting the assembly: %v", err)
	}
	if assembly == nil {
		t.Fatal("start returned a nil assembly")
	}
	if stop == nil {
		t.Fatal("start returned a nil stop function")
	}
	if err := stop(); err != nil {
		t.Fatalf("stopping the assembly: %v", err)
	}
	if err := stop(); err != nil {
		t.Errorf("stopping the assembly a second time: %v", err)
	}
	if got, want := explicit.snapshot(), []string{"test.second", "test.first"}; !slices.Equal(got, want) {
		t.Errorf("explicit cleanup stopped modules in order %v, want %v", got, want)
	}
}

func queryCount(t *testing.T, db *gorm.DB, query string, args ...any) int64 {
	t.Helper()
	var count int64
	if err := db.Raw(query, args...).Scan(&count).Error; err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return count
}
