package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"syscall"
	"time"

	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	speedhttp "github.com/vislake/speed/pkg/http"
	speedlog "github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/worker"
)

const (
	defaultConnectionWait        = 5 * time.Second
	connectionPoll               = 10 * time.Millisecond
	orderedStopConnectionWaitMsg = "stopping the service: waited over %g seconds for active transactions to release database connections; open connections: %d\n"
	killConnectionWaitMsg        = "killing the service: waited over %g seconds for active transactions to release database connections; open connections: %d\n"
)

// StartOptions holds the inputs needed to start one service instance.
type StartOptions struct {
	DataDir string                       // the directory whose lock is taken; production passes DataDirOf
	Load    func() (Config, error)       // called after the lock is held; production passes LoadConfig
	Clock   clock.Clock                  // supplies the startup time
	Modules func(c Config) []core.Module // business modules, called once after the lock and configuration are available
	Stderr  io.Writer                    // discarded when nil

	ConfigDiagnostics io.Writer // receives the diagnostics speed writes while loading the runtime configuration, only before Start returns; os.Stderr when nil
}

// StartErrorKind names the class of a startup failure.
type StartErrorKind string

const (
	StartLocked           StartErrorKind = "locked"
	StartConfig           StartErrorKind = "config"
	StartDataDir          StartErrorKind = "data-dir" // the data directory or a file in it cannot be read or written, including an unreadable database
	StartCorrupt          StartErrorKind = "corrupt"
	StartUnknownMigration StartErrorKind = "unknown-migration"
	StartBackup           StartErrorKind = "backup" // the pre-migration safety backup failed
	StartMigration        StartErrorKind = "migration"
	StartPortInUse        StartErrorKind = "port-in-use"
	StartModule           StartErrorKind = "module" // every other startup failure
)

// ErrDrainTimeout is speed's HTTP drain timeout sentinel.
var ErrDrainTimeout error = speedhttp.ErrDrainTimeout

// StartError reports a startup failure with its class and an explanation.
type StartError struct {
	Kind   StartErrorKind
	Detail string
	Err    error
}

func (e *StartError) Error() string {
	if e.Detail != "" {
		return e.Detail
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return string(e.Kind)
}

func (e *StartError) Unwrap() error { return e.Err }

// Instance is one running service assembled by Start.
type Instance struct {
	address string

	stopRequested chan struct{}
	mu            sync.Mutex
	stopping      bool
	killed        bool
	killDone      chan struct{}

	cancel          context.CancelFunc
	lock            *dirLock
	driveDone       chan struct{}
	driveErr        error
	stderr          io.Writer
	registry        *core.Registry
	openConnections func() int
	connectionWait  time.Duration

	httpBaseModule core.Module
	httpInstance   any
	killHTTP       func(context.Context) error

	dbModule   core.Module
	dbInstance any
	closeDB    func(context.Context) error

	logModule   core.Module
	logInstance any
	closeLog    func(context.Context) error
}

// Start takes the data directory lock, loads and checks configuration and the
// database, and assembles the speed modules up to an open HTTP listener. Any
// failure is a *StartError and releases the lock. The context covers only the
// startup; cancelling it after Start returns does not stop the instance.
func Start(ctx context.Context, o StartOptions) (*Instance, error) {
	clk := o.Clock
	if clk == nil {
		clk = clock.Real()
	}
	stderr := o.Stderr
	if stderr == nil {
		stderr = io.Discard
	}

	paths := pathsOf(o.DataDir)
	lock, err := acquireLock(paths, clk.Now())
	if err != nil {
		return nil, classifyAcquireError(err)
	}
	handedToInstance := false
	defer func() {
		if !handedToInstance {
			_ = lock.Release()
		}
	}()

	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, startContextError(ctxErr)
	}
	if o.Load == nil {
		return nil, &StartError{Kind: StartConfig, Detail: "no configuration loader was provided", Err: errors.New("host: StartOptions.Load is nil")}
	}
	c, err := o.Load()
	if err != nil {
		return nil, &StartError{Kind: StartConfig, Detail: err.Error(), Err: err}
	}
	if c.DataDir != o.DataDir {
		return nil, &StartError{
			Kind:   StartConfig,
			Detail: fmt.Sprintf("data directory %s in the configuration differs from the data directory %s used at startup", c.DataDir, o.DataDir),
		}
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, startContextError(ctxErr)
	}

	var modules []core.Module
	if o.Modules != nil {
		modules = o.Modules(c)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, startContextError(ctxErr)
	}

	modules, err = withDormantTrainMigrations(ctx, paths, modules)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, startContextError(ctxErr)
		}
		return nil, &StartError{Kind: StartModule, Detail: "prepare migrations: " + err.Error(), Err: err}
	}
	fingerprint, backupPath, err := prepareMigrations(ctx, paths, c, modules, clk.Now())
	if err != nil {
		return nil, err
	}

	inst, err := startRegistry(ctx, lock, paths, c, modules, stderr, o.ConfigDiagnostics, backupPath, fingerprint)
	if err != nil {
		return nil, err
	}
	handedToInstance = true
	if err := lock.SetAddress(inst.Addr()); err != nil {
		_ = inst.Stop(context.Background())
		return nil, &StartError{Kind: StartDataDir, Detail: err.Error(), Err: err}
	}
	return inst, nil
}

// prepareMigrations checks the declared migrations and database integrity,
// prepares the data directory, computes the schema fingerprint, and takes a
// safety backup when the database exists and its fingerprint changed. Start and
// the offline migrate command share this path so they back up and migrate the
// same database the same way.
func prepareMigrations(ctx context.Context, paths dataPaths, c Config, modules []core.Module, now time.Time) (fingerprint, backupPath string, err error) {
	declared, err := declaredMigrations(modules)
	if err != nil {
		return "", "", &StartError{Kind: StartModule, Detail: err.Error(), Err: err}
	}
	if checkErr := checkDatabase(ctx, paths.Database, declared); checkErr != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", "", startContextError(ctxErr)
		}
		return "", "", classifyDatabaseCheckError(checkErr)
	}
	_, statErr := os.Stat(paths.Database)
	databaseExisted := statErr == nil
	if prepareErr := prepareFiles(paths); prepareErr != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", "", startContextError(ctxErr)
		}
		return "", "", &StartError{Kind: StartDataDir, Detail: prepareErr.Error(), Err: prepareErr}
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", "", startContextError(ctxErr)
	}
	fingerprint, err = computeFingerprintModules(modules)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", "", startContextError(ctxErr)
		}
		return "", "", &StartError{Kind: StartModule, Detail: "compute schema fingerprint: " + err.Error(), Err: err}
	}
	if databaseExisted {
		backupAt := startupBackupTime(paths.Backups, now)
		backupPath, err = maybeBackupDatabase(paths.Database, paths.Fingerprint, paths.Backups, c.BackupKeep, backupAt, fingerprint)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return "", "", startContextError(ctxErr)
			}
			return "", "", &StartError{Kind: StartBackup, Detail: err.Error(), Err: err}
		}
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", "", startContextError(ctxErr)
	}
	return fingerprint, backupPath, nil
}

// Addr returns the address the main HTTP listener actually bound.
func (i *Instance) Addr() string { return i.address }

// Idle reports whether every module with background work reports itself idle.
func (i *Instance) Idle() bool {
	if i.registry == nil {
		return true
	}
	for _, idler := range core.ResolveAll[worker.Idler](i.registry) {
		if !idler.Idle() {
			return false
		}
	}
	return true
}

// Stop performs an ordered shutdown and releases the data directory lock. It
// returns ErrDrainTimeout when requests were cut and the context's error if the
// caller stops waiting before the shutdown finishes, while the shutdown
// continues. Repeated and concurrent calls return the same result; after Kill
// it returns nil.
func (i *Instance) Stop(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	i.mu.Lock()
	if i.killed {
		killDone := i.killDone
		i.mu.Unlock()
		select {
		case <-killDone:
			return nil
		default:
		}
		select {
		case <-killDone:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if !i.stopping {
		i.stopping = true
		close(i.stopRequested)
	}
	i.mu.Unlock()
	select {
	case <-i.driveDone:
		return i.driveErr
	default:
	}
	select {
	case <-i.driveDone:
		return i.driveErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

func classifyAcquireError(err error) *StartError {
	var locked *lockedError
	if errors.As(err, &locked) {
		return &StartError{Kind: StartLocked, Detail: err.Error(), Err: err}
	}
	return &StartError{Kind: StartDataDir, Detail: err.Error(), Err: err}
}

func classifyDatabaseCheckError(err error) *StartError {
	var corrupt *corruptError
	if errors.As(err, &corrupt) {
		return &StartError{Kind: StartCorrupt, Detail: err.Error(), Err: err}
	}
	var unknown *unknownMigrationError
	if errors.As(err, &unknown) {
		return &StartError{Kind: StartUnknownMigration, Detail: err.Error(), Err: err}
	}
	return &StartError{Kind: StartDataDir, Detail: err.Error(), Err: err}
}

type fingerprintWriteError struct {
	path string
	err  error
}

func (e *fingerprintWriteError) Error() string {
	return fmt.Sprintf("write schema fingerprint %s: %v", e.path, e.err)
}

func (e *fingerprintWriteError) Unwrap() error { return e.err }

func classifyDriveError(err error, address string, paths dataPaths, backupPath string) *StartError {
	var fingerprintErr *fingerprintWriteError
	switch {
	case errors.Is(err, speeddb.ErrMigrationFailed):
		wrapped := wrapMigrationError(err, backupPath)
		detail := "database migration failed: " + err.Error() + "; " + backupAvailability(backupPath)
		return &StartError{Kind: StartMigration, Detail: detail, Err: wrapped}
	case errors.As(err, &fingerprintErr):
		return &StartError{Kind: StartDataDir, Detail: fingerprintErr.Error(), Err: fingerprintErr}
	case errors.Is(err, speeddb.ErrConnectFailed):
		return &StartError{Kind: StartDataDir, Detail: fmt.Sprintf("cannot open database %s: %v", paths.Database, err), Err: err}
	case errors.Is(err, speedlog.ErrOutputUnavailable):
		return &StartError{Kind: StartDataDir, Detail: fmt.Sprintf("cannot open log file %s: %v", paths.Log, err), Err: err}
	case errors.Is(err, syscall.EADDRINUSE):
		return &StartError{Kind: StartPortInUse, Detail: fmt.Sprintf("listen address %s is already in use: %v", address, err), Err: err}
	default:
		return &StartError{Kind: StartModule, Detail: "failed to start modules: " + err.Error(), Err: err}
	}
}

func onlyDrainTimeout(err error) bool {
	if err == nil {
		return true
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		children := joined.Unwrap()
		if len(children) == 0 {
			return errors.Is(err, ErrDrainTimeout)
		}
		for _, child := range children {
			if !onlyDrainTimeout(child) {
				return false
			}
		}
		return true
	}
	if wrapped := errors.Unwrap(err); wrapped != nil {
		return onlyDrainTimeout(wrapped)
	}
	return errors.Is(err, ErrDrainTimeout)
}

func startContextError(ctxErr error) *StartError {
	return &StartError{Kind: StartModule, Detail: "startup did not complete: " + ctxErr.Error(), Err: ctxErr}
}
