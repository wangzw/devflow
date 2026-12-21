package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"runtime"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	speedconfig "github.com/vislake/speed/pkg/config"
	jsonformat "github.com/vislake/speed/pkg/config/format/json"
	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	sqlite "github.com/vislake/speed/pkg/db/sqlite"
	speedhttp "github.com/vislake/speed/pkg/http"
	speedlog "github.com/vislake/speed/pkg/log"
	speedmcp "github.com/vislake/speed/pkg/mcp"
	"github.com/vislake/speed/pkg/observability/otel"
	"github.com/vislake/speed/pkg/observability/otlp"
	"github.com/vislake/speed/pkg/observability/stdout"
	speedops "github.com/vislake/speed/pkg/ops"
	"github.com/vislake/speed/pkg/webui"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/metrics"
	"github.com/wangzw/devflow/internal/problem"
)

const (
	startConfigSourceModule = "host-config-document"
	startHostLogName        = "host"
)

type memoryConfigSource struct{ document []byte }

func (memoryConfigSource) Scheme() string { return configSourceScheme }

func (s memoryConfigSource) Fetch(context.Context, *url.URL) ([]byte, string, error) {
	return bytes.Clone(s.document), "json", nil
}

func speedConfigDocument(c Config, paths dataPaths, modules []core.Module) ([]byte, error) {
	document := httpSections(c.Address, c.WriteTimeout, c.Drain)
	if hasModuleNamed(modules, webui.ModuleName) {
		document["webui"] = map[string]any{
			"endpoint": endpointDashboardName,
		}
	}
	for section, value := range runtimeDataSections(c, paths) {
		document[section] = value
	}
	if section, ok := c.observabilityRuntimeSection(); ok {
		document["observability"] = section
	}
	return json.Marshal(document)
}

func metricsModuleEnabled(c Config) bool {
	return c.Observe.Enabled && c.Observe.Metrics
}

func observabilitySpeedModules(c Config) []core.Module {
	names := c.observabilityModules()
	modules := make([]core.Module, 0, len(names))
	for _, name := range names {
		switch name {
		case otel.ModuleName:
			modules = append(modules, otel.Module())
		case otlp.ModuleName:
			modules = append(modules, otlp.Module())
		case stdout.ModuleName:
			modules = append(modules, stdout.Module())
		}
	}
	return modules
}

// runtimeDataSections builds the configuration sections the log and database
// modules read. Serve adds the HTTP and webui sections around them; offline
// migrate supplies only these sections.
func runtimeDataSections(c Config, paths dataPaths) map[string]any {
	return map[string]any{
		"log": map[string]any{
			"level": c.LogLevel,
			"outputs": []any{
				map[string]any{
					"to":     "file",
					"format": "json",
					"path":   paths.Log,
				},
			},
		},
		"db": map[string]any{
			"sqlite": map[string]any{
				"dsn": dbtx.DSN(paths.Database),
			},
		},
	}
}

var startWriteFingerprint = writeFingerprint

func startRegistry(
	ctx context.Context,
	lock *dirLock,
	paths dataPaths,
	c Config,
	modules []core.Module,
	stderr io.Writer,
	backupPath string,
	fingerprint string,
) (*Instance, error) {
	document, err := speedConfigDocument(c, paths, modules)
	if err != nil {
		return nil, &StartError{Kind: StartModule, Detail: "failed to build runtime configuration: " + err.Error(), Err: err}
	}
	webuiPresent := hasModuleNamed(modules, webui.ModuleName)

	capture := &addressCapture{}
	httpBaseModule := speedhttp.Module()
	httpModule := wrapHTTPModule(httpBaseModule)
	logModule := newCaptureLogModule(capture)
	dbModule := sqlite.Module()

	reg := core.New()
	reg.Register(guardModulePanics(speedconfig.Module()))
	reg.Register(guardModulePanics(jsonformat.Module()))
	reg.Register(core.Module{
		Name:      startConfigSourceModule,
		Resources: []any{speedconfig.Source(memoryConfigSource{document: document})},
	})
	reg.Register(guardModulePanics(logModule))
	reg.Register(guardModulePanics(dbModule))
	reg.Register(guardModulePanics(problem.Module()))
	reg.Register(guardModulePanics(httpModule))
	reg.Register(guardModulePanics(speedmcp.Module()))
	reg.Register(guardModulePanics(speedops.Module()))
	reg.Register(guardModulePanics(webModule(webuiPresent)))
	for _, module := range observabilitySpeedModules(c) {
		reg.Register(guardModulePanics(module))
	}
	if metricsModuleEnabled(c) {
		reg.Register(guardModulePanics(metrics.Module()))
	}
	for _, module := range modules {
		reg.Register(guardModulePanics(module))
	}

	reader, err := speedconfig.Load(ctx, reg, []string{"--config", configSourceLocator})
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, startContextError(ctxErr)
		}
		return nil, &StartError{Kind: StartModule, Detail: "failed to load runtime configuration: " + err.Error(), Err: err}
	}
	reg.Supply(reader, speedconfig.ModuleName)

	runCtx, cancel := context.WithCancel(context.Background())
	inst := &Instance{
		stopRequested:  make(chan struct{}),
		killDone:       make(chan struct{}),
		cancel:         cancel,
		lock:           lock,
		driveDone:      make(chan struct{}),
		stderr:         stderr,
		connectionWait: defaultConnectionWait,
		httpBaseModule: httpBaseModule,
		dbModule:       dbModule,
		logModule:      logModule,
	}

	actionReady := make(chan struct{})
	var startupAborted atomic.Bool
	action := func(actionCtx context.Context, actionReg *core.Registry) error {
		if captureErr := inst.captureRuntime(actionReg, capture); captureErr != nil {
			return captureErr
		}
		if writeErr := startWriteFingerprint(paths.Fingerprint, fingerprint); writeErr != nil {
			return &fingerprintWriteError{path: paths.Fingerprint, err: writeErr}
		}
		close(actionReady)
		select {
		case <-inst.stopRequested:
			return nil
		case <-actionCtx.Done():
			if startupAborted.Load() {
				return actionCtx.Err()
			}
			runtime.Goexit()
			return nil
		}
	}

	go inst.runDrive(runCtx, reg, moduleNames(reg), action)

	select {
	case <-actionReady:
		return inst, nil
	case <-inst.driveDone:
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, startContextError(ctxErr)
		}
		if inst.driveErr == nil {
			return nil, &StartError{
				Kind:   StartModule,
				Detail: "startup stopped before listening began",
				Err:    errors.New("host: assembly stopped before serving"),
			}
		}
		return nil, classifyDriveError(inst.driveErr, c.Address, paths, backupPath)
	case <-ctx.Done():
		startupAborted.Store(true)
		cancel()
		<-inst.driveDone
		return nil, startContextError(ctx.Err())
	}
}

func moduleNames(reg *core.Registry) []string {
	modules := reg.Modules()
	names := make([]string, len(modules))
	for i, module := range modules {
		names[i] = module.Name
	}
	return names
}

func hasModuleNamed(modules []core.Module, name string) bool {
	for _, module := range modules {
		if module.Name == name {
			return true
		}
	}
	return false
}

func (i *Instance) runDrive(
	ctx context.Context,
	reg *core.Registry,
	participants []string,
	action func(context.Context, *core.Registry) error,
) {
	var err error
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("module runtime panic: %v\n%s", recovered, debug.Stack())
			i.finishDrive(err)
		}
		close(i.driveDone)
	}()
	err = reg.Drive(ctx, core.Drive{
		Depth:        core.StageServe,
		Participants: participants,
		Action:       action,
	})
	i.finishDrive(err)
}

func (i *Instance) finishDrive(err error) {
	i.cancel()
	if i.openConnections != nil {
		i.waitForOpenConnections(i.openConnections, i.connectionWait, orderedStopConnectionWaitMsg)
	}
	if releaseErr := i.lock.Release(); releaseErr != nil {
		err = errors.Join(err, releaseErr)
	}
	i.driveErr = err
}

func (i *Instance) waitForOpenConnections(openConnections func() int, limit time.Duration, message string) {
	if limit <= 0 {
		limit = defaultConnectionWait
	}
	deadline := time.Now().Add(limit)
	for {
		count := openConnections()
		if count == 0 {
			return
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			if i.stderr != nil {
				_, _ = fmt.Fprintf(i.stderr, message, limit.Seconds(), count)
			}
			return
		}
		wait := connectionPoll
		if remaining < wait {
			wait = remaining
		}
		time.Sleep(wait)
	}
}

func (i *Instance) captureRuntime(reg *core.Registry, capture *addressCapture) error {
	addr := capture.address()
	if addr == "" {
		return errors.New("no listening address was captured")
	}
	router, err := core.Resolve[speedhttp.Router](reg)
	if err != nil {
		return err
	}
	database, err := core.Resolve[speeddb.Database](reg)
	if err != nil {
		return err
	}
	logger, err := core.Resolve[speedlog.Logger](reg)
	if err != nil {
		return err
	}

	i.address = addr
	i.registry = reg
	i.httpInstance = any(router)
	i.dbInstance = any(database)
	i.logInstance = any(logger)
	if pool, poolErr := database.DB().DB(); poolErr == nil && pool != nil {
		i.openConnections = func() int { return pool.Stats().OpenConnections }
	}
	i.killHTTP = func(ctx context.Context) error {
		return i.httpBaseModule.Stop(ctx, reg, i.httpInstance)
	}
	i.closeDB = func(ctx context.Context) error {
		return i.dbModule.Close(ctx, reg, i.dbInstance)
	}
	i.closeLog = func(ctx context.Context) error {
		return i.logModule.Close(ctx, reg, i.logInstance)
	}
	return nil
}

type addressCapture struct {
	mu   sync.Mutex
	addr string
}

func (c *addressCapture) set(addr string) {
	c.mu.Lock()
	c.addr = addr
	c.mu.Unlock()
}

func (c *addressCapture) address() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.addr
}

type captureLogger struct {
	inner   speedlog.Logger
	capture *addressCapture
}

func (l *captureLogger) Named(name string) *slog.Logger {
	base := l.inner.Named(name)
	if name != speedhttp.ModuleName {
		return base
	}
	return slog.New(&captureHandler{next: base.Handler(), capture: l.capture})
}

func (l *captureLogger) Redaction() speedlog.Redaction { return l.inner.Redaction() }

type captureHandler struct {
	next    slog.Handler
	capture *addressCapture
}

func (h *captureHandler) Enabled(ctx context.Context, level slog.Level) bool {
	if level <= slog.LevelInfo {
		return true
	}
	return h.next.Enabled(ctx, level)
}

func (h *captureHandler) Handle(ctx context.Context, record slog.Record) error {
	if addr, ok := recordedListeningAddress(record); ok {
		h.capture.set(addr)
	}
	if h.next.Enabled(ctx, record.Level) {
		return h.next.Handle(ctx, record)
	}
	return nil
}

func (h *captureHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &captureHandler{next: h.next.WithAttrs(attrs), capture: h.capture}
}

func (h *captureHandler) WithGroup(name string) slog.Handler {
	return &captureHandler{next: h.next.WithGroup(name), capture: h.capture}
}

func recordedListeningAddress(record slog.Record) (string, bool) {
	var listener, address string
	record.Attrs(func(attr slog.Attr) bool {
		switch attr.Key {
		case "listener":
			if attr.Value.Kind() == slog.KindString {
				listener = attr.Value.String()
			}
		case "address":
			if attr.Value.Kind() == slog.KindString {
				address = attr.Value.String()
			}
		}
		return true
	})
	if listener == mainListenerName && address != "" {
		return address, true
	}
	return "", false
}

func newCaptureLogModule(capture *addressCapture) core.Module {
	base := speedlog.Module()
	module := base
	module.New = func(ctx context.Context, reg *core.Registry) (any, error) {
		product, err := base.New(ctx, reg)
		if err != nil {
			return nil, err
		}
		inner, ok := product.(speedlog.Logger)
		if !ok {
			return nil, fmt.Errorf("log module delivered %T, which does not implement log.Logger", product)
		}
		return &captureLogger{inner: inner, capture: capture}, nil
	}
	module.Close = func(ctx context.Context, reg *core.Registry, instance any) error {
		if wrapper, ok := instance.(*captureLogger); ok {
			return base.Close(ctx, reg, wrapper.inner)
		}
		return base.Close(ctx, reg, instance)
	}
	return module
}

// guardModulePanics converts a panic in a module lifecycle callback into an error
// so speed can finish the remaining lifecycle steps and shut down cleanly.
func guardModulePanics(module core.Module) core.Module {
	module.Start = guardModuleCallback(module.Name, "Start", module.Start)
	module.Stop = guardModuleCallback(module.Name, "Stop", module.Stop)
	module.Close = guardModuleCallback(module.Name, "Close", module.Close)
	return module
}

func guardModuleCallback(name, stage string, callback func(context.Context, *core.Registry, any) error) func(context.Context, *core.Registry, any) error {
	if callback == nil {
		return nil
	}
	return func(ctx context.Context, reg *core.Registry, instance any) (err error) {
		defer func() {
			if recovered := recover(); recovered != nil {
				err = fmt.Errorf("module %s %s callback panicked: %v\n%s", name, stage, recovered, debug.Stack())
			}
		}()
		return callback(ctx, reg, instance)
	}
}

func wrapHTTPModule(base core.Module) core.Module {
	module := base
	stop := base.Stop
	module.Stop = func(ctx context.Context, reg *core.Registry, instance any) error {
		err := stop(ctx, reg, instance)
		if errors.Is(err, ErrDrainTimeout) && reg != nil {
			if delivered, resolveErr := core.Resolve[speedlog.Logger](reg); resolveErr == nil {
				delivered.Named(startHostLogName).Warn(
					"HTTP listener drain timeout expired; remaining requests were cut",
					"error", err,
				)
			}
		}
		return err
	}
	return module
}
