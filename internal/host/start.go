package host

import (
	"context"
	"io"

	"github.com/vislake/speed/pkg/core"
	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/clock"
)

type StartOptions struct {
	DataDir string                       // the directory whose lock is taken; production passes DataDirOf
	Load    func() (Config, error)       // called after the lock is held; production passes LoadConfig
	Clock   clock.Clock                  // supplies the startup time
	Modules func(c Config) []core.Module // business modules, called once after the lock and configuration are available
	Stderr  io.Writer                    // discarded when nil
}

type StartErrorKind string

const (
	StartLocked           StartErrorKind = "locked"
	StartConfig           StartErrorKind = "config"
	StartDataDir          StartErrorKind = "data-dir" // the data directory or a file in it cannot be read or written, including an unreadable database
	StartCorrupt          StartErrorKind = "corrupt"
	StartUnknownMigration StartErrorKind = "unknown-migration"
	StartMigration        StartErrorKind = "migration"
	StartPortInUse        StartErrorKind = "port-in-use"
	StartModule           StartErrorKind = "module" // every other startup failure
)

var ErrDrainTimeout error = speedhttp.ErrDrainTimeout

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

type Instance struct{}

func Start(context.Context, StartOptions) (*Instance, error) {
	return nil, &StartError{Kind: StartModule, Detail: "启动服务尚未实现"}
}

func (i *Instance) Addr() string { return "" }

func (i *Instance) Idle() bool { return true }

func (i *Instance) Stop(context.Context) error { return nil }
