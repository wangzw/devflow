package evals

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// GateDirEnv names the directory the fake claude runtime uses to send gate
	// requests to the evaluation world.
	GateDirEnv = "DEVFLOW_EVALS_GATE_DIR"

	gateDirName      = "evals-gate"
	gateRequestExt   = ".req"
	gateAckExt       = ".ack"
	gateToolPrefix   = "tool:"
	gatePollInterval = 2 * time.Millisecond
	gateTimeout      = 3 * time.Minute
	gateDirPerm      = 0o700
	gateFilePerm     = 0o600

	gateShutdownTimeout = 2 * time.Second
)

// GateFunc handles one gate request from the fake claude runtime. The tool
// string is the full request, such as "tool:name". A panic is recovered and
// returned to the requester as an error.
type GateFunc func(w *World, tool string)

type gateState struct {
	mu                sync.Mutex
	enabled           bool
	fn                GateFunc
	dir               string
	dirErr            error
	svc               *gateService
	stopped           bool
	cleanupRegistered bool
}

var gateRegistry = struct {
	mu     sync.Mutex
	states map[*World]*gateState
}{states: map[*World]*gateState{}}

func gateStateFor(w *World) *gateState {
	gateRegistry.mu.Lock()
	defer gateRegistry.mu.Unlock()
	st := gateRegistry.states[w]
	if st == nil {
		st = &gateState{}
		gateRegistry.states[w] = st
	}
	return st
}

func lookupGateState(w *World) *gateState {
	gateRegistry.mu.Lock()
	defer gateRegistry.mu.Unlock()
	return gateRegistry.states[w]
}

func forgetGateState(w *World) {
	gateRegistry.mu.Lock()
	delete(gateRegistry.states, w)
	gateRegistry.mu.Unlock()
}

func gateDirForTemp(tempDir string) (string, error) {
	if strings.TrimSpace(tempDir) == "" {
		return "", nil
	}
	return filepath.Abs(filepath.Join(tempDir, gateDirName))
}

// EnableGate opts the world into the deterministic gate service and installs
// fn as its handler. It must be called before the tested session starts; nil
// disables handling while still enabling the service. Calling it registers a
// test cleanup that stops the service and removes its directory.
func (w *World) EnableGate(fn GateFunc) {
	if w == nil {
		panic("evals: EnableGate called on nil World")
	}
	st := gateStateFor(w)
	st.mu.Lock()
	st.fn = fn
	if !st.enabled {
		dir, err := gateDirForTemp(w.tempRoot)
		st.dir = dir
		st.dirErr = err
		st.enabled = true
	}
	registerCleanup := !st.cleanupRegistered && w.t != nil
	if registerCleanup {
		st.cleanupRegistered = true
	}
	st.mu.Unlock()
	if registerCleanup {
		w.t.Cleanup(func() {
			w.stopGateService()
			forgetGateState(w)
		})
	}
}

func (w *World) gateEnabled() bool {
	st := lookupGateState(w)
	if st == nil {
		return false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.enabled
}

func (w *World) gateDir() string {
	st := lookupGateState(w)
	if st == nil {
		return ""
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if !st.enabled || st.dirErr != nil {
		return ""
	}
	return st.dir
}

func (w *World) gateStopped() bool {
	st := lookupGateState(w)
	if st == nil {
		return false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.stopped
}

func (w *World) gateServiceRunning() bool {
	st := lookupGateState(w)
	if st == nil {
		return false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.svc != nil
}

func (w *World) startGateService() error {
	st := lookupGateState(w)
	if st == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if !st.enabled || st.svc != nil {
		return nil
	}
	if st.dirErr != nil {
		return fmt.Errorf("evals: resolving gate directory: %w", st.dirErr)
	}
	if st.dir == "" {
		return fmt.Errorf("evals: gate is enabled without a gate directory")
	}
	if err := os.MkdirAll(st.dir, gateDirPerm); err != nil {
		return fmt.Errorf("evals: creating gate directory %s: %w", st.dir, err)
	}
	svc := &gateService{
		dir:  st.dir,
		stop: make(chan struct{}),
		done: make(chan struct{}),
	}
	st.svc = svc
	st.stopped = false
	go svc.run(w, st)
	return nil
}

func (w *World) stopGateService() {
	st := lookupGateState(w)
	if st == nil {
		return
	}
	st.mu.Lock()
	svc := st.svc
	dir := st.dir
	enabled := st.enabled
	st.svc = nil
	if svc != nil {
		st.stopped = true
	}
	st.mu.Unlock()
	if svc != nil {
		svc.shutdown()
	}
	if enabled && dir != "" {
		_ = os.RemoveAll(dir)
	}
}

type gateService struct {
	dir  string
	stop chan struct{}
	done chan struct{}
	once sync.Once
}

func (s *gateService) shutdown() {
	s.once.Do(func() { close(s.stop) })
	timer := time.NewTimer(gateShutdownTimeout)
	defer timer.Stop()
	select {
	case <-s.done:
	case <-timer.C:
	}
}

func (s *gateService) stopping() bool {
	select {
	case <-s.stop:
		return true
	default:
		return false
	}
}

func (s *gateService) run(w *World, st *gateState) {
	defer close(s.done)
	ticker := time.NewTicker(gatePollInterval)
	defer ticker.Stop()
	for {
		if s.stopping() {
			return
		}
		if s.processRequests(w, st) {
			continue
		}
		select {
		case <-s.stop:
			return
		case <-ticker.C:
		}
	}
}

func (s *gateService) processRequests(w *World, st *gateState) bool {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return false
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, gateRequestExt) || strings.HasSuffix(name, ".tmp") {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	processed := false
	for _, name := range names {
		if s.stopping() {
			return processed
		}
		path := filepath.Join(s.dir, name)
		data, err := os.ReadFile(path) //nolint:gosec // Reads a request file under the gate directory.
		if err != nil {
			continue
		}
		processed = true
		request := strings.TrimSpace(string(data))
		response, handled := runGateHandler(w, st, request, s.stop)
		if !handled || s.stopping() {
			_ = os.Remove(path)
			return processed
		}
		ackPath := strings.TrimSuffix(path, gateRequestExt) + gateAckExt
		publishGateAck(path, ackPath, response)
	}
	return processed
}

// runGateHandler runs the handler on its own goroutine so a panic or a
// runtime.Goexit from a failed test wait is reported as an error ack instead of
// killing the gate service. It stops waiting when the service shuts down.
func runGateHandler(w *World, st *gateState, request string, stop <-chan struct{}) (string, bool) {
	st.mu.Lock()
	fn := st.fn
	st.mu.Unlock()
	if fn == nil {
		return "", true
	}
	response := make(chan string, 1)
	go func() {
		completed := false
		defer func() {
			if recovered := recover(); recovered != nil {
				response <- fmt.Sprintf("evals: gate %q handler panic: %v", request, recovered)
				return
			}
			if !completed {
				response <- fmt.Sprintf("evals: gate %q handler aborted: test failure", request)
			}
		}()
		fn(w, request)
		completed = true
		response <- ""
	}()
	select {
	case result := <-response:
		return result, true
	case <-stop:
		return "", false
	}
}

// publishGateAck writes the response and consumes the request. If the
// requester already abandoned the request (timeout cleanup), the ack written
// for it is removed again so no orphan response remains in the directory.
func publishGateAck(reqPath, ackPath, response string) {
	writeGateAck(ackPath, response)
	if err := os.Remove(reqPath); errors.Is(err, os.ErrNotExist) {
		_ = os.Remove(ackPath)
	}
}

func writeGateAck(path, response string) {
	tmpPath := path + ".tmp"
	if err := os.WriteFile(tmpPath, []byte(response), gateFilePerm); err != nil {
		return
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
	}
}

type gateRequest struct {
	request string
	reqPath string
	ackPath string
}

var gateSeq atomic.Uint64

func sendGateRequest(dir, request string) (gateRequest, error) {
	if strings.TrimSpace(dir) == "" {
		return gateRequest{}, fmt.Errorf("evals: gate request %q has no gate directory", request)
	}
	seq := gateSeq.Add(1)
	base := fmt.Sprintf("%08d-%d", seq, os.Getpid())
	req := gateRequest{
		request: request,
		reqPath: filepath.Join(dir, base+gateRequestExt),
		ackPath: filepath.Join(dir, base+gateAckExt),
	}
	tmpPath := req.reqPath + ".tmp"
	if err := os.WriteFile(tmpPath, []byte(request), gateFilePerm); err != nil {
		return gateRequest{}, fmt.Errorf("evals: writing gate request %q: %w", request, err)
	}
	if err := os.Rename(tmpPath, req.reqPath); err != nil {
		_ = os.Remove(tmpPath)
		return gateRequest{}, fmt.Errorf("evals: publishing gate request %q: %w", request, err)
	}
	return req, nil
}

func (req gateRequest) cleanup() {
	_ = os.Remove(req.reqPath)
	_ = os.Remove(req.ackPath)
	_ = os.Remove(req.reqPath + ".tmp")
	_ = os.Remove(req.ackPath + ".tmp")
}

func (req gateRequest) readAck() (string, bool, error) {
	data, err := os.ReadFile(req.ackPath) //nolint:gosec // Reads a response file under the gate directory.
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	req.cleanup()
	return strings.TrimSpace(string(data)), true, nil
}

func waitGateResponse(req gateRequest, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = gateTimeout
	}
	deadline := time.Now().Add(timeout)
	for {
		response, ok, err := req.readAck()
		if err != nil {
			req.cleanup()
			return fmt.Errorf("evals: reading gate response for %q: %w", req.request, err)
		}
		if ok {
			if response != "" {
				return errors.New(response)
			}
			return nil
		}
		if _, err := os.Stat(req.reqPath); errors.Is(err, os.ErrNotExist) {
			response, ok, readErr := req.readAck()
			if readErr != nil {
				req.cleanup()
				return fmt.Errorf("evals: reading gate response for %q: %w", req.request, readErr)
			}
			if ok {
				if response != "" {
					return errors.New(response)
				}
				return nil
			}
			req.cleanup()
			return fmt.Errorf("evals: gate request %q was removed without a response", req.request)
		}
		if !time.Now().Before(deadline) {
			req.cleanup()
			return fmt.Errorf("evals: gate request %q timed out after %s", req.request, timeout)
		}
		time.Sleep(gatePollInterval)
	}
}

func waitGate(gateDir, request string, timeout time.Duration) error {
	if strings.TrimSpace(gateDir) == "" {
		return nil
	}
	req, err := sendGateRequest(gateDir, request)
	if err != nil {
		return err
	}
	return waitGateResponse(req, timeout)
}

func waitGateTool(gateDir, tool string, timeout time.Duration) error {
	if strings.TrimSpace(gateDir) == "" {
		return nil
	}
	if strings.TrimSpace(tool) == "" {
		return fmt.Errorf("evals: gate tool name is empty")
	}
	return waitGate(gateDir, gateToolPrefix+tool, timeout)
}
