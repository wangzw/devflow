package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"

	speedconfig "github.com/vislake/speed/pkg/config"
	jsonformat "github.com/vislake/speed/pkg/config/format/json"
	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	sqlite "github.com/vislake/speed/pkg/db/sqlite"
	speedlog "github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/train"
)

// migrateModulesFunc lists the modules the offline migrate command considers.
// Production uses DefaultModules, which respects train.enabled; tests inject a
// fake migration-declaring module through runMigrateWithModules.
type migrateModulesFunc func(c Config, clk clock.Clock) []core.Module

// migrateModuleList is the module list the CLI uses. Tests replace it to
// inject a fake migration-declaring module. Production uses DefaultModules, so
// runtime train assembly follows train.enabled; a disabled train still
// contributes its migration descriptor as dormant schema when the database
// already records a shipped train migration.
var migrateModuleList migrateModulesFunc = DefaultModules

// migrateClock supplies the clock for offline migration. Tests replace it with
// a fixed clock to cover backup timestamp selection.
var migrateClock = clock.Real

func runMigrate(ctx context.Context, configPath string, stderr io.Writer, configDiagnostics io.Writer) error {
	if err := runMigrateWithModules(ctx, configPath, migrateModuleList, configDiagnostics); err != nil {
		writeFailure(stderr, err.Error())
		return &cliError{code: migrateFailureExitCode(err)}
	}
	return nil
}

func migrateFailureExitCode(err error) int {
	var startErr *StartError
	if errors.As(err, &startErr) && startErr.Kind == StartConfig {
		return cliExitUsage
	}
	return cliExitRuntime
}

// runMigrateWithModules applies all declared SQLite migrations offline under
// the same data directory lock as serve. It does not open a listener or start
// module services: migration-declaring modules are registered for their
// declarations only. The schema fingerprint is written only after migrations
// succeed, and a migration failure names the safety backup when one was made.
// The diagnostics written while reading the configuration file and loading the
// migration configuration go to configDiagnostics, only before the function
// returns; os.Stderr when nil.
func runMigrateWithModules(ctx context.Context, configPath string, modules migrateModulesFunc, configDiagnostics io.Writer) (err error) {
	if modules == nil {
		return &StartError{Kind: StartConfig, Detail: "no module list was provided for migration", Err: errors.New("host: migrate module list is nil")}
	}
	dataDir, err := DataDirOf(configPath)
	if err != nil {
		return &StartError{Kind: StartConfig, Detail: err.Error(), Err: err}
	}
	clk := migrateClock()
	paths := pathsOf(dataDir)
	lock, err := acquireLock(paths, clk.Now())
	if err != nil {
		return classifyAcquireError(err)
	}
	defer func() {
		if releaseErr := lock.Release(); releaseErr != nil {
			err = errors.Join(err, releaseErr)
		}
	}()
	if ctxErr := ctx.Err(); ctxErr != nil {
		return startContextError(ctxErr)
	}
	c, err := loadConfig(configPath, configDiagnostics)
	if err != nil {
		return &StartError{Kind: StartConfig, Detail: err.Error(), Err: err}
	}
	if c.DataDir != dataDir {
		return &StartError{
			Kind:   StartConfig,
			Detail: fmt.Sprintf("data directory %s in the configuration differs from the data directory %s used at migration", c.DataDir, dataDir),
		}
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return startContextError(ctxErr)
	}
	moduleList := modules(c, clk)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return startContextError(ctxErr)
	}
	return runMigrateLocked(ctx, paths, c, clk, moduleList, configDiagnostics)
}

func runMigrateLocked(ctx context.Context, paths dataPaths, c Config, clk clock.Clock, modules []core.Module, configDiagnostics io.Writer) error {
	modules, err := withDormantTrainMigrations(ctx, paths, modules)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return startContextError(ctxErr)
		}
		return &StartError{Kind: StartModule, Detail: "prepare migrations: " + err.Error(), Err: err}
	}
	fingerprint, backupPath, err := prepareMigrations(ctx, paths, c, modules, clk.Now())
	if err != nil {
		return err
	}
	driveErr := driveMigrations(ctx, paths, c, modules, fingerprint, configDiagnostics)
	if driveErr == nil {
		return nil
	}
	var startErr *StartError
	if errors.As(driveErr, &startErr) {
		return startErr
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return startContextError(ctxErr)
	}
	return classifyDriveError(driveErr, c.Address, paths, backupPath)
}

func driveMigrations(ctx context.Context, paths dataPaths, c Config, modules []core.Module, fingerprint string, configDiagnostics io.Writer) error {
	document, err := json.Marshal(runtimeDataSections(c, paths))
	if err != nil {
		return &StartError{Kind: StartModule, Detail: "failed to build migration configuration: " + err.Error(), Err: err}
	}
	reg := core.New()
	reg.Register(speedconfig.Module())
	reg.Register(jsonformat.Module())
	reg.Register(core.Module{
		Name:      startConfigSourceModule,
		Resources: []any{speedconfig.Source(memoryConfigSource{document: document})},
	})
	reg.Register(speedlog.Module())
	reg.Register(sqlite.Module())
	var declarations []core.Declaration
	for _, module := range modules {
		if !moduleDeclaresMigrations(module) {
			continue
		}
		reg.Register(module)
		declarations = append(declarations, core.Declaration{Name: module.Name, AllResources: true})
	}
	reader, err := speedconfig.LoadWith(ctx, reg, []string{"--config", configSourceLocator}, speedconfig.LoadOptions{Stderr: configDiagnostics})
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return startContextError(ctxErr)
		}
		return &StartError{Kind: StartModule, Detail: "failed to load migration configuration: " + err.Error(), Err: err}
	}
	reg.Supply(reader, speedconfig.ModuleName)
	return reg.Drive(ctx, core.Drive{
		Depth: core.StageMigrate,
		Participants: []string{
			speedconfig.ModuleName,
			jsonformat.ModuleName,
			speedlog.ModuleName,
			sqlite.ModuleName,
		},
		DeclaringOnly: declarations,
		Action: func(context.Context, *core.Registry) error {
			if writeErr := startWriteFingerprint(paths.Fingerprint, fingerprint); writeErr != nil {
				return &fingerprintWriteError{path: paths.Fingerprint, err: writeErr}
			}
			return nil
		},
	})
}

// dormantTrainMigrationModule supplies the train migration descriptor used for
// dormant schema. Tests replace it to exercise pending train migrations.
var dormantTrainMigrationModule = train.MigrationModule

// withDormantTrainMigrations appends the migration-only train descriptor when
// modules do not assemble train and the database already records any shipped
// train migration. The returned list is used only for migration checks,
// fingerprinting and pending migration application; runtime module assembly is
// unchanged.
func withDormantTrainMigrations(ctx context.Context, paths dataPaths, modules []core.Module) ([]core.Module, error) {
	if hasModuleNamed(modules, train.ModuleName) {
		return modules, nil
	}
	descriptor := dormantTrainMigrationModule()
	declared, err := declaredMigrations([]core.Module{descriptor})
	if err != nil {
		return nil, err
	}
	if len(declared) == 0 {
		return modules, nil
	}
	shipped := make(map[string]struct{}, len(declared))
	for _, id := range declared {
		shipped[id.File] = struct{}{}
	}
	recorded, err := recordedMigrationFiles(ctx, paths.Database, train.ModuleName)
	if err != nil {
		return nil, err
	}
	for _, file := range recorded {
		if _, ok := shipped[file]; ok {
			return append(slices.Clone(modules), descriptor), nil
		}
	}
	return modules, nil
}

func moduleDeclaresMigrations(module core.Module) bool {
	for _, resource := range module.Resources {
		if _, ok := resource.(speeddb.Migrations); ok {
			return true
		}
	}
	return false
}
