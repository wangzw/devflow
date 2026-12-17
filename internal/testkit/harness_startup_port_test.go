package testkit

import (
	"context"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/host"
)

const inheritedListenerChildEnv = "DEVFLOW_TESTKIT_INHERITED_LISTENER_CHILD"

// TestHarnessInheritedListenerChild is the helper process that keeps every
// inherited file descriptor open for TestHarnessStartupDoesNotHoldPort.
func TestHarnessInheritedListenerChild(t *testing.T) {
	if os.Getenv(inheritedListenerChildEnv) != "1" {
		t.Skip("helper process for TestHarnessStartupDoesNotHoldPort")
	}
	time.Sleep(30 * time.Second)
}

type inheritedListenerState struct {
	mu       sync.Mutex
	bindable []bool
	found    int
	spawned  int
	children []*exec.Cmd
}

func (s *inheritedListenerState) addBindable(ok bool) {
	s.mu.Lock()
	s.bindable = append(s.bindable, ok)
	s.mu.Unlock()
}

func (s *inheritedListenerState) addFound() {
	s.mu.Lock()
	s.found++
	s.mu.Unlock()
}

func (s *inheritedListenerState) addChild(cmd *exec.Cmd) {
	s.mu.Lock()
	s.spawned++
	s.children = append(s.children, cmd)
	s.mu.Unlock()
}

func (s *inheritedListenerState) stopChildren() {
	s.mu.Lock()
	children := s.children
	s.children = nil
	s.mu.Unlock()
	for _, cmd := range children {
		if cmd == nil || cmd.Process == nil {
			continue
		}
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
}

func (s *inheritedListenerState) snapshot() (bindable []bool, found, spawned int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]bool(nil), s.bindable...), s.found, s.spawned
}

func listenerFDForPort(port int) int {
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return -1
	}
	for _, entry := range entries {
		fd, err := strconv.Atoi(entry.Name())
		if err != nil || fd < 3 {
			continue
		}
		sa, err := syscall.Getsockname(fd)
		if err != nil {
			continue
		}
		inet, ok := sa.(*syscall.SockaddrInet4)
		if !ok || inet.Port != port {
			continue
		}
		accepting, err := syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_ACCEPTCONN)
		if err == nil && accepting == 1 {
			return fd
		}
	}
	return -1
}

func portBindable(address string) bool {
	ln, err := net.Listen("tcp", address)
	if err != nil {
		return false
	}
	_ = ln.Close()
	return true
}

func listenPort(t *testing.T, address string) int {
	t.Helper()
	_, portText, err := net.SplitHostPort(address)
	if err != nil {
		t.Fatalf("splitting listen address %q: %v", address, err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatalf("parsing listen port in %q: %v", address, err)
	}
	return port
}

// TestHarnessStartupDoesNotHoldPort checks that Harness does not keep a
// listening socket bound to the selected port while module callbacks run. A
// reserved listener inherited by a forked child (gh or git during module
// startup) stays open after Close until the child execs and blocks the HTTP
// listener with EADDRINUSE, so module startup must see the port unbound.
func TestHarnessStartupDoesNotHoldPort(t *testing.T) {
	state := &inheritedListenerState{}
	t.Cleanup(state.stopChildren)
	var moduleCalls int
	modules := func(c host.Config, clk clock.Clock) []core.Module {
		moduleCalls++
		startNumber := moduleCalls
		port := listenPort(t, c.Address)
		return []core.Module{{
			Name: "harness-startup-port-probe",
			Init: func(context.Context, *core.Registry, any) error {
				state.addBindable(portBindable(c.Address))
				if startNumber == 2 {
					if fd := listenerFDForPort(port); fd >= 0 {
						state.addFound()
						if err := clearCloseOnExec(fd); err != nil {
							return err
						}
						cmd, err := startListenerChild()
						if err != nil {
							return err
						}
						state.addChild(cmd)
					}
				}
				return nil
			},
			Stop: func(context.Context, *core.Registry, any) error {
				state.stopChildren()
				return nil
			},
		}}
	}
	h := NewHarness(t, withTestModules(modules))
	h.Start()
	firstURL := h.URL()
	h.Restart()
	if h.URL() != firstURL {
		t.Fatalf("URL after Restart = %q, want %q", h.URL(), firstURL)
	}
	h.Stop()
	bindable, found, spawned := state.snapshot()
	if len(bindable) != 2 {
		t.Fatalf("module Init observations = %d, want 2", len(bindable))
	}
	for i, ok := range bindable {
		if !ok {
			t.Fatalf("service port was bound during module Init of start %d", i+1)
		}
	}
	if moduleCalls != 2 {
		t.Fatalf("module config callback count = %d, want 2", moduleCalls)
	}
	if found != 0 {
		t.Fatalf("module Init found %d bound listener sockets during startup, want 0", found)
	}
	if spawned != 0 {
		t.Fatalf("module Init inherited %d listener sockets, want 0", spawned)
	}
}

// TestHarnessStartSelectsAnotherPortWhenCandidateOccupied checks that a
// competing listener on the chosen port before Start makes the harness pick
// another free port and run host.Start and configuration callbacks once.
func TestHarnessStartSelectsAnotherPortWhenCandidateOccupied(t *testing.T) {
	recorder := &lifecycleRecorder{}
	moduleCalls := 0
	h := NewHarness(t, withTestModules(func(host.Config, clock.Clock) []core.Module {
		moduleCalls++
		return []core.Module{lifecycleModule("harness-selected-port", recorder, nil)}
	}))
	h.mu.Lock()
	port := h.port
	h.mu.Unlock()
	address := "127.0.0.1:" + strconv.Itoa(port)
	competitor, err := net.Listen("tcp", address)
	if err != nil {
		t.Fatalf("occupying selected port %s: %v", address, err)
	}
	t.Cleanup(func() { _ = competitor.Close() })

	h.Start()
	if h.URL() == "http://"+address {
		t.Fatalf("Start bound occupied candidate %s", address)
	}
	if moduleCalls != 1 {
		t.Fatalf("module config callback count after Start = %d, want 1", moduleCalls)
	}
	if got, want := strings.Join(recorder.snapshot(), ","), "new,start"; got != want {
		t.Fatalf("lifecycle events after Start = %s, want %s", got, want)
	}
	h.Stop()
	if got, want := strings.Join(recorder.snapshot(), ","), "new,start,stop"; got != want {
		t.Fatalf("lifecycle events after Stop = %s, want %s", got, want)
	}
}

func clearCloseOnExec(fd int) error {
	_, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_SETFD, 0)
	if errno != 0 {
		return errno
	}
	return nil
}

func startListenerChild() (*exec.Cmd, error) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestHarnessInheritedListenerChild$", "-test.count=1")
	cmd.Env = append(os.Environ(), inheritedListenerChildEnv+"=1")
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return cmd, nil
}
