// Package changelogtest starts speed's real changelog.db module on a temporary
// SQLite database and delivers its changelog capabilities to unit tests.
package changelogtest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/changelog"
	changelogdb "github.com/vislake/speed/pkg/changelog/db"
	"github.com/vislake/speed/pkg/config"
	jsonformat "github.com/vislake/speed/pkg/config/format/json"
	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	"github.com/vislake/speed/pkg/db/sqlite"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

// StreamsModuleName is the module name of the module returned by Streams.
const StreamsModuleName = "changelogtest-streams"

const (
	configSourceModuleName = "changelogtest-config-source"
	configSourceScheme     = "changelogtest"
	configSourceLocator    = "changelogtest:config"
)

// Options adjusts the configuration of an assembly started by StartWith.
type Options struct {
	// DBItems is merged into the db.sqlite configuration section. The dsn
	// item is always set by the assembly and cannot be overridden; BusyTimeout
	// is the only option that changes it. Without a slow-statement-threshold
	// item, the threshold is dbtest.SlowStatementThreshold.
	DBItems map[string]any
	// ChangelogItems is placed under the changelog.db configuration section.
	// An empty map uses speed's defaults.
	ChangelogItems map[string]any
	// BusyTimeout is how long the assembly's connections wait for a database
	// lock, rounded up to a whole millisecond and written into the dsn by
	// dbtx.DSNWithBusyTimeout. Zero uses dbtx.DSN and its five seconds; a
	// negative value makes StartWith fail the test. The wait is nominal: the
	// driver's busy handler, busyHandler in modernc.org/sqlite, counts it by
	// attempts, so under load a connection waits longer.
	BusyTimeout time.Duration
}

// Assembly holds the capabilities and database of a running changelog
// assembly. Its database handle is the connection pool changelog.db was
// delivered on.
type Assembly struct {
	Log     changelog.Log
	Starter changelog.Starter
	DB      *gorm.DB
}

// Start starts an assembly with default configuration and the given caller
// modules. It fails the test when the assembly cannot start and stops the
// assembly when the test cleans up. The configuration loader's diagnostics go
// to t's log.
func Start(t testing.TB, modules ...core.Module) *Assembly {
	t.Helper()
	return StartWith(t, Options{}, modules...)
}

// StartWith starts an assembly with opts and the given caller modules. It fails
// the test when the assembly cannot start and reports stop failures as test
// errors when the test cleans up. The configuration loader's diagnostics go to
// t's log.
func StartWith(t testing.TB, opts Options, modules ...core.Module) *Assembly {
	t.Helper()
	assembly, stop, err := start(t, opts, modules)
	if err != nil {
		t.Fatalf("changelogtest: starting the assembly: %v", err)
		return nil
	}
	t.Cleanup(func() {
		if err := stop(); err != nil {
			t.Errorf("changelogtest: stopping the assembly: %v", err)
		}
	})
	return assembly
}

// Streams returns a module named StreamsModuleName that declares streams in
// changelog.db.
func Streams(streams ...changelog.Stream) core.Module {
	resources := make([]any, 0, len(streams))
	for _, stream := range streams {
		resources = append(resources, stream)
	}
	return core.Module{
		Name:      StreamsModuleName,
		Resources: resources,
		Prepare: func(context.Context, *core.Registry) (core.Enablement, error) {
			return core.Enablement{State: core.StateEnabled}, nil
		},
	}
}

func start(t testing.TB, opts Options, modules []core.Module) (*Assembly, func() error, error) {
	t.Helper()
	if err := validateModules(modules); err != nil {
		return nil, nil, err
	}
	if opts.BusyTimeout < 0 {
		return nil, nil, fmt.Errorf("changelogtest: negative busy timeout %v", opts.BusyTimeout)
	}
	path := filepath.Join(t.TempDir(), "state.db")
	dsn := dbtx.DSN(path)
	if opts.BusyTimeout > 0 {
		dsn = dbtx.DSNWithBusyTimeout(path, (opts.BusyTimeout + time.Millisecond - 1).Truncate(time.Millisecond))
	}
	document, err := configDocument(opts, dsn)
	if err != nil {
		return nil, nil, err
	}
	reg := core.New()
	reg.Register(config.Module())
	reg.Register(jsonformat.Module())
	reg.Register(core.Module{
		Name: configSourceModuleName,
		Resources: []any{
			config.Source(memoryConfigSource{document: document}),
			config.HostIdentity{DefaultLocator: configSourceLocator},
		},
	})
	reg.Register(sqlite.Module())
	reg.Register(changelogdb.Module())
	for _, module := range modules {
		reg.Register(module)
	}
	var diagnostics bytes.Buffer
	reader, err := config.LoadWith(t.Context(), reg, []string{"--config", configSourceLocator}, config.LoadOptions{Stderr: &diagnostics})
	logDiagnostics(t, &diagnostics)
	if err != nil {
		return nil, nil, fmt.Errorf("changelogtest: loading the configuration: %w", err)
	}
	reg.Supply(reader, config.ModuleName)

	delivered := make(chan *Assembly, 1)
	release := make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		finished <- reg.Drive(context.Background(), core.Drive{
			Depth:        core.StageStart,
			Participants: moduleNames(reg),
			Action: func(_ context.Context, actionReg *core.Registry) error {
				logCap, err := core.Resolve[changelog.Log](actionReg)
				if err != nil {
					return err
				}
				starter, err := core.Resolve[changelog.Starter](actionReg)
				if err != nil {
					return err
				}
				database, err := core.Resolve[speeddb.Database](actionReg)
				if err != nil {
					return err
				}
				delivered <- &Assembly{Log: logCap, Starter: starter, DB: database.DB()}
				<-release
				return nil
			},
		})
	}()

	select {
	case assembly := <-delivered:
		var once sync.Once
		var stopErr error
		stop := func() error {
			once.Do(func() {
				close(release)
				stopErr = <-finished
			})
			return stopErr
		}
		return assembly, stop, nil
	case err := <-finished:
		if err == nil {
			return nil, nil, errors.New("changelogtest: the assembly stopped before delivering its capabilities")
		}
		return nil, nil, fmt.Errorf("changelogtest: driving the assembly: %w", err)
	}
}

func logDiagnostics(t testing.TB, diagnostics *bytes.Buffer) {
	t.Helper()
	for _, line := range strings.Split(strings.TrimSuffix(diagnostics.String(), "\n"), "\n") {
		if line != "" {
			t.Log(line)
		}
	}
}

func validateModules(modules []core.Module) error {
	reserved := map[string]struct{}{
		config.ModuleName:      {},
		jsonformat.ModuleName:  {},
		sqlite.ModuleName:      {},
		changelogdb.ModuleName: {},
		configSourceModuleName: {},
	}
	seen := make(map[string]struct{}, len(modules))
	for _, module := range modules {
		if module.Name == "" {
			return errors.New("changelogtest: a caller module has an empty name")
		}
		if _, ok := reserved[module.Name]; ok {
			return fmt.Errorf("changelogtest: module name %q is reserved by the assembly", module.Name)
		}
		if _, ok := seen[module.Name]; ok {
			return fmt.Errorf("changelogtest: duplicate module name %q", module.Name)
		}
		seen[module.Name] = struct{}{}
	}
	return nil
}

func configDocument(opts Options, dsn string) ([]byte, error) {
	section := make(map[string]any, len(opts.DBItems)+2)
	for key, value := range opts.DBItems {
		section[key] = value
	}
	if _, ok := section[speeddb.SlowStatementThresholdKey]; !ok {
		section[speeddb.SlowStatementThresholdKey] = dbtest.SlowStatementThreshold().String()
	}
	section["dsn"] = dsn
	document := map[string]any{
		"db": map[string]any{"sqlite": section},
	}
	if len(opts.ChangelogItems) > 0 {
		items := make(map[string]any, len(opts.ChangelogItems))
		for key, value := range opts.ChangelogItems {
			items[key] = value
		}
		document["changelog"] = map[string]any{"db": items}
	}
	encoded, err := json.Marshal(document)
	if err != nil {
		return nil, fmt.Errorf("changelogtest: encoding the configuration: %w", err)
	}
	return encoded, nil
}

func moduleNames(reg *core.Registry) []string {
	modules := reg.Modules()
	names := make([]string, len(modules))
	for i, module := range modules {
		names[i] = module.Name
	}
	return names
}

type memoryConfigSource struct{ document []byte }

func (memoryConfigSource) Scheme() string { return configSourceScheme }

func (s memoryConfigSource) Fetch(context.Context, *url.URL) ([]byte, string, error) {
	return bytes.Clone(s.document), "json", nil
}
