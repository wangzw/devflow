package peers

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/wangzw/devflow/internal/clock"
)

const (
	joinBackoffInitial = 250 * time.Millisecond
	joinBackoffMax     = 30 * time.Second
)

// newGateway constructs the gateway used by a service; tests replace it.
var newGateway = func(logger *slog.Logger) gateway {
	return newSDKGateway(logger)
}

type registrationAttempt struct {
	cancel context.CancelFunc
}

// callbackPhase tracks one registration attempt from join success until all
// callbacks return. Disconnect or Stop detach it from service.callbackPhase so
// new callers do not wait on it, while existing waiters keep a reference and
// wait for done, closed by handleRegistered once the callback loop exits.
type callbackPhase struct {
	resolved   bool
	registered bool
	done       chan struct{}
}

// service implements the registration lifecycle behind Service.
type service struct {
	dataDir        string
	clock          clock.Clock
	logger         *slog.Logger
	gatewayFactory func(*slog.Logger) gateway

	// beforeCallbacksHook, afterCallbacksHook, onGatewayWaitHook and
	// onStopWaitHook synchronize tests with the registration lifecycle without
	// waiting on real time.
	beforeCallbacksHook func()
	afterCallbacksHook  func()
	onGatewayWaitHook   func()
	onStopWaitHook      func()

	mu                    sync.Mutex
	topic                 string
	started               bool
	stopped               bool
	registered            bool
	versionMismatchLogged bool
	epoch                 uint64
	active                *registrationAttempt
	callbackPhase         *callbackPhase
	callbacks             []func()
	cancel                context.CancelFunc
	bgDone                chan struct{}
	gw                    gateway
	stopDone              chan struct{}

	eventsMu  sync.Mutex
	events    []registrationEvent
	eventWake chan struct{}
}

var _ Service = (*service)(nil)

func newService(o Options, logger *slog.Logger) *service {
	return newServiceWithGateway(o, logger, newGateway)
}

func newServiceWithGateway(o Options, logger *slog.Logger, gatewayFactory func(*slog.Logger) gateway) *service {
	if logger == nil {
		logger = slog.Default()
	}
	if gatewayFactory == nil {
		gatewayFactory = newGateway
	}
	return &service{
		dataDir:        o.DataDir,
		clock:          o.clockOrDefault(),
		logger:         logger,
		gatewayFactory: gatewayFactory,
		eventWake:      make(chan struct{}, 1),
	}
}

// Topic returns the dedicated topic name, or the empty string when the topic
// file was unavailable at Start.
func (s *service) Topic() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.topic
}

// Registered reports whether registration and topic join have completed and
// all registration callbacks have returned.
func (s *service) Registered() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.registered
}

// OnRegistered registers a callback invoked in order after every successful
// registration. Callbacks registered after a registration succeeds are not
// invoked for that registration.
func (s *service) OnRegistered(f func()) {
	if f == nil {
		return
	}
	s.mu.Lock()
	s.callbacks = append(s.callbacks, f)
	s.mu.Unlock()
}

// Start loads the dedicated topic and starts the background registration
// work. It returns immediately and does not fail for peers faults. Repeated
// calls and calls after Stop do nothing.
func (s *service) Start() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started || s.stopped {
		return
	}
	s.started = true

	topic := loadTopic(s.dataDir, s.logger)
	if topic == "" {
		return
	}
	s.topic = topic

	ctx, cancel := context.WithCancel(context.Background())
	gw := s.gatewayFactory(s.logger)
	done := make(chan struct{})
	s.cancel = cancel
	s.gw = gw
	s.bgDone = done
	go func() {
		defer close(done)
		s.run(ctx, gw)
	}()
}

// Stop cancels the background work, waits for it to exit, and closes the
// gateway. Repeated calls and calls before Start are safe; a stopped service
// does not restart.
func (s *service) Stop() {
	s.mu.Lock()
	if s.stopped {
		done := s.stopDone
		s.mu.Unlock()
		if done != nil {
			<-done
		}
		return
	}
	s.stopped = true
	s.registered = false
	s.epoch++
	if s.active != nil {
		s.active.cancel()
	}
	s.callbackPhase = nil
	cancel := s.cancel
	bgDone := s.bgDone
	gw := s.gw
	onStopWait := s.onStopWaitHook
	stopDone := make(chan struct{})
	s.stopDone = stopDone
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if onStopWait != nil {
		onStopWait()
	}
	if bgDone != nil {
		<-bgDone
	}
	if gw != nil {
		if err := gw.Close(); err != nil {
			s.logger.Warn("peers: close gateway", "error", err)
		}
	}
	close(stopDone)
}
