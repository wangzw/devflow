package changelogtest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/changelog"
	changelogdb "github.com/vislake/speed/pkg/changelog/db"
	"github.com/vislake/speed/pkg/config"
	jsonformat "github.com/vislake/speed/pkg/config/format/json"
	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/core/coretest"
	speeddb "github.com/vislake/speed/pkg/db"
	"github.com/vislake/speed/pkg/db/sqlite"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/testkit/dbtest"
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

	err = assembly.DB.Transaction(func(tx *gorm.DB) error {
		return assembly.Starter.StartAfter(tx, continuedStream, 10)
	})
	if err != nil {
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
	err = assembly.DB.Transaction(func(tx *gorm.DB) error {
		var appendErr error
		continuedPosition, appendErr = assembly.Log.Append(tx, continuedStream, changelog.Record{Kind: "test.continued"})
		return appendErr
	})
	if err != nil {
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

	t.Run("no drive remains", func(t *testing.T) {
		before := goroutineIDs()
		assembly, stop, err := start(t, Options{},
			[]core.Module{Streams(
				changelog.Stream{Name: "test.duplicate"},
				changelog.Stream{Name: "test.duplicate"},
			)})
		if err == nil {
			if stop != nil {
				if stopErr := stop(); stopErr != nil {
					t.Errorf("stopping a wrongly accepted assembly: %v", stopErr)
				}
			}
			t.Fatal("start accepted duplicate stream declarations")
		}
		if !errors.Is(err, changelogdb.ErrDuplicateStream) {
			t.Errorf("start error = %v, want an error wrapping %v", err, changelogdb.ErrDuplicateStream)
		}
		if assembly != nil {
			t.Errorf("start returned an assembly with error %v", err)
		}
		if stop != nil {
			t.Error("start returned a stop function alongside an error")
		}
		waitForDriveExit(t, coretest.Scale(5*time.Second))
		waitForNoNewGoroutines(t, before, coretest.Scale(5*time.Second))
	})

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
}

const driveGoroutineMarker = "changelogtest.start.func1"

// reporter is the part of testing.TB the goroutine waits use to fail, so a
// test can observe the failure.
type reporter interface {
	Helper()
	Fatalf(format string, args ...any)
}

func waitForDriveExit(r reporter, limit time.Duration) {
	r.Helper()
	waitUntil(r, limit, func() bool {
		return !bytes.Contains(goroutineStacks(), []byte(driveGoroutineMarker))
	}, func() string {
		return fmt.Sprintf("goroutine %s remained after start returned", driveGoroutineMarker)
	})
}

var goroutineHeader = regexp.MustCompile(`(?m)^goroutine (\d+) \[`)

// goroutineIDs returns the IDs of the goroutines alive now. The runtime never
// reuses an ID, so a goroutine missing from an earlier result started later.
func goroutineIDs() map[string]bool {
	ids := make(map[string]bool)
	for _, match := range goroutineHeader.FindAllSubmatch(goroutineStacks(), -1) {
		ids[string(match[1])] = true
	}
	return ids
}

func newGoroutines(before map[string]bool) []string {
	var ids []string
	for _, match := range goroutineHeader.FindAllSubmatch(goroutineStacks(), -1) {
		if id := string(match[1]); !before[id] {
			ids = append(ids, id)
		}
	}
	return ids
}

func waitForNoNewGoroutines(r reporter, before map[string]bool, limit time.Duration) {
	r.Helper()
	waitUntil(r, limit, func() bool {
		return len(newGoroutines(before)) == 0
	}, func() string {
		ids := newGoroutines(before)
		return fmt.Sprintf("goroutines started after the baseline still alive: %d (IDs %s)", len(ids), strings.Join(ids, ", "))
	})
}

// waitUntil polls done until it holds or limit has passed. Exiting goroutines
// need a scheduler turn on a loaded machine, so the limit is a time, not a
// count of yields.
func waitUntil(r reporter, limit time.Duration, done func() bool, failure func() string) {
	r.Helper()
	deadline := time.Now().Add(limit)
	for !done() {
		if !time.Now().Before(deadline) {
			r.Fatalf("%s\n\ngoroutine stacks:\n%s", failure(), goroutineStacks())
			return
		}
		time.Sleep(time.Millisecond)
	}
}

// recorder is a reporter that records the failure instead of stopping the test.
type recorder struct{ failures []string }

func (*recorder) Helper() {}

func (r *recorder) Fatalf(format string, args ...any) {
	r.failures = append(r.failures, fmt.Sprintf(format, args...))
}

// TestWaitForNoNewGoroutinesAcceptsLateExit checks that the wait waits for a
// goroutine which exits well after the wait begins and then accepts it.
func TestWaitForNoNewGoroutinesAcceptsLateExit(t *testing.T) {
	before := goroutineIDs()
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		time.Sleep(100 * time.Millisecond)
	}()
	t.Cleanup(func() { <-exited })

	var r recorder
	waitForNoNewGoroutines(&r, before, coretest.Scale(5*time.Second))
	if len(r.failures) != 0 {
		t.Errorf("the wait failed on a goroutine that exits after 100ms: %v", r.failures)
	}
	select {
	case <-exited:
	default:
		t.Error("the wait returned before the goroutine it waits for exited")
	}
}

// TestWaitForNoNewGoroutinesFailsOnStuckGoroutine checks that a goroutine
// which never exits within the limit fails the wait and the failure carries
// the goroutine stacks.
func TestWaitForNoNewGoroutinesFailsOnStuckGoroutine(t *testing.T) {
	before := goroutineIDs()
	release := make(chan struct{})
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		<-release
	}()
	t.Cleanup(func() {
		close(release)
		<-exited
	})

	var r recorder
	waitForNoNewGoroutines(&r, before, 50*time.Millisecond)
	if len(r.failures) != 1 {
		t.Fatalf("failures = %v, want exactly one", r.failures)
	}
	// The test function's own goroutine is running, not blocked on a channel,
	// so only the stuck goroutine can produce this header and frame.
	stuck := regexp.MustCompile(`goroutine \d+ \[chan receive\]:\n\s*\S*TestWaitForNoNewGoroutinesFailsOnStuckGoroutine\.func\d+\(`)
	if !stuck.MatchString(r.failures[0]) {
		t.Errorf("failure does not carry the stack of the stuck goroutine: %s", r.failures[0])
	}
}

func goroutineStacks() []byte {
	size := 64 << 10
	for {
		buf := make([]byte, size)
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			return buf[:n]
		}
		size *= 2
	}
}

// TestValidateModules checks that caller modules with reserved, empty or
// duplicate names are rejected before the assembly is built.
func TestValidateModules(t *testing.T) {
	reserved := []string{
		config.ModuleName,
		jsonformat.ModuleName,
		sqlite.ModuleName,
		changelogdb.ModuleName,
		configSourceModuleName,
	}
	for _, name := range reserved {
		err := validateModules([]core.Module{{Name: name}})
		if err == nil {
			t.Errorf("validateModules accepted reserved module name %q", name)
			continue
		}
		if !strings.Contains(err.Error(), "reserved") || !strings.Contains(err.Error(), name) {
			t.Errorf("validateModules error for reserved name %q = %v, want it to name the reserved module", name, err)
		}
	}

	err := validateModules([]core.Module{{Name: "test.duplicate"}, {Name: "test.duplicate"}})
	if err == nil {
		t.Fatal("validateModules accepted duplicate module names")
	}
	if !strings.Contains(err.Error(), "duplicate") || !strings.Contains(err.Error(), "test.duplicate") {
		t.Errorf("validateModules error for duplicate names = %v, want it to name the duplicate module", err)
	}

	if err := validateModules([]core.Module{{Name: ""}}); err == nil {
		t.Error("validateModules accepted an empty module name")
	}
	if err := validateModules([]core.Module{{Name: "test.first"}, {Name: "test.second"}}); err != nil {
		t.Errorf("validateModules rejected distinct caller module names: %v", err)
	}
}

// TestStartWithKeepsAssemblyDSN checks that Options.DBItems cannot override the
// dsn the assembly sets for its temporary database.
func TestStartWithKeepsAssemblyDSN(t *testing.T) {
	t.Run("config document", func(t *testing.T) {
		document, err := configDocument(Options{DBItems: map[string]any{
			"dsn":            "file:/forbidden.db",
			"max-open-conns": 7,
		}}, "assembly-dsn")
		if err != nil {
			t.Fatalf("configDocument: %v", err)
		}
		var decoded struct {
			DB struct {
				SQLite map[string]any `json:"sqlite"`
			} `json:"db"`
		}
		if err := json.Unmarshal(document, &decoded); err != nil {
			t.Fatalf("decoding the configuration document: %v", err)
		}
		if got := decoded.DB.SQLite["dsn"]; got != "assembly-dsn" {
			t.Errorf("db.sqlite.dsn = %v, want assembly-dsn", got)
		}
		if got := decoded.DB.SQLite["max-open-conns"]; got != float64(7) {
			t.Errorf("db.sqlite.max-open-conns = %v, want 7", got)
		}
	})

	t.Run("start ignores overriding dsn", func(t *testing.T) {
		unusablePath := t.TempDir()
		assembly := StartWith(t, Options{DBItems: map[string]any{"dsn": unusablePath}},
			Streams(changelog.Stream{Name: "test.events"}))
		if assembly == nil || assembly.DB == nil || assembly.Log == nil {
			t.Fatal("StartWith with an overriding dsn returned an incomplete assembly")
		}
		latest, err := assembly.Log.Latest(assembly.DB, "test.events")
		if err != nil {
			t.Fatalf("Latest on the assembly database: %v", err)
		}
		if latest != 0 {
			t.Errorf("Latest of empty stream = %d, want 0", latest)
		}
	})
}

// TestStartWithBusyTimeout checks that Options.BusyTimeout sets the lock wait
// of the assembly's connections rounded up to a whole millisecond, that zero
// keeps five seconds and that a negative value is refused.
func TestStartWithBusyTimeout(t *testing.T) {
	for _, tc := range []struct {
		name    string
		timeout time.Duration
		want    int64
	}{
		{"zero", 0, 5000},
		{"whole milliseconds", 2500 * time.Millisecond, 2500},
		{"rounded up", 1499*time.Millisecond + 500*time.Microsecond, 1500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assembly := StartWith(t, Options{BusyTimeout: tc.timeout}, Streams(changelog.Stream{Name: "test.events"}))
			if got := queryCount(t, assembly.DB, "PRAGMA busy_timeout"); got != tc.want {
				t.Errorf("PRAGMA busy_timeout = %d, want %d", got, tc.want)
			}
		})
	}
	t.Run("negative", func(t *testing.T) {
		if _, _, err := start(t, Options{BusyTimeout: -time.Second}, nil); err == nil {
			t.Fatal("start with a negative busy timeout succeeded, want an error")
		}
	})
}

// TestSlowStatementConfigDocument checks that the configuration document gives
// speed the test slow-statement threshold unless DBItems sets one.
func TestSlowStatementConfigDocument(t *testing.T) {
	t.Setenv("GATE_TIME_SCALE", "2")
	threshold := func(t *testing.T, opts Options) any {
		t.Helper()
		document, err := configDocument(opts, "assembly-dsn")
		if err != nil {
			t.Fatalf("configDocument: %v", err)
		}
		var decoded struct {
			DB struct {
				SQLite map[string]any `json:"sqlite"`
			} `json:"db"`
		}
		if err := json.Unmarshal(document, &decoded); err != nil {
			t.Fatalf("decoding the configuration document: %v", err)
		}
		return decoded.DB.SQLite["slow-statement-threshold"]
	}
	t.Run("default", func(t *testing.T) {
		if got, want := threshold(t, Options{}), dbtest.SlowStatementThreshold().String(); got != want {
			t.Errorf("db.sqlite.slow-statement-threshold = %v, want %v", got, want)
		}
	})
	t.Run("DBItems wins", func(t *testing.T) {
		got := threshold(t, Options{DBItems: map[string]any{"slow-statement-threshold": "1s"}})
		if got != "1s" {
			t.Errorf("db.sqlite.slow-statement-threshold = %v, want 1s", got)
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

const configDiagnosticsChildEnv = "CHANGELOGTEST_CONFIG_DIAGNOSTICS_CHILD"

// TestConfigDiagnostics checks that starting an assembly sends the configuration loader's diagnostics to the test log and not to the process's standard error.
func TestConfigDiagnostics(t *testing.T) {
	if os.Getenv(configDiagnosticsChildEnv) == "1" {
		Start(t)
		return
	}
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+regexp.QuoteMeta(t.Name())+"$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), configDiagnosticsChildEnv+"=1")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("child test timed out:\nstdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
	}
	if err != nil {
		t.Fatalf("child test failed: %v\nstdout:\n%s\nstderr:\n%s", err, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "--- PASS: "+t.Name()) {
		t.Fatalf("child test did not run %s:\nstdout:\n%s\nstderr:\n%s", t.Name(), stdout.String(), stderr.String())
	}

	items := []string{"db.sqlite.dsn", "db.sqlite.encryption-key", "db.sqlite.encryption-retired-keys"}
	lines := 0
	for _, line := range strings.Split(stdout.String(), "\n") {
		if strings.Contains(line, "config: sensitive item") {
			lines++
		}
	}
	if lines != len(items) {
		t.Errorf("stdout has %d config: sensitive item lines, want %d:\nstdout:\n%s", lines, len(items), stdout.String())
	}
	for _, item := range items {
		if got := strings.Count(stdout.String(), `"`+item+`"`); got != 1 {
			t.Errorf("stdout names %q %d times, want 1", item, got)
		}
	}
	for _, line := range strings.Split(stderr.String(), "\n") {
		if strings.HasPrefix(line, "config: ") {
			t.Errorf("stderr has a configuration diagnostic %q:\nstderr:\n%s", line, stderr.String())
			break
		}
	}
}
