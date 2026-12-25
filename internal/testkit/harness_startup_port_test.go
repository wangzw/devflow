package testkit

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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

func parseListenPort(address string) (int, error) {
	_, portText, err := net.SplitHostPort(address)
	if err != nil {
		return 0, fmt.Errorf("splitting listen address %q: %w", address, err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		return 0, fmt.Errorf("parsing listen port in %q: %w", address, err)
	}
	return port, nil
}

func listeningSocketAddrs() ([]string, error) {
	var addrs []string
	if err := eachTestFD(func(fd int, _ string) {
		sa, err := syscall.Getsockname(fd)
		if err != nil {
			return
		}
		accepting, err := syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_ACCEPTCONN)
		if err != nil || accepting != 1 {
			return
		}
		switch a := sa.(type) {
		case *syscall.SockaddrInet4:
			addrs = append(addrs, net.JoinHostPort(net.IPv4(a.Addr[0], a.Addr[1], a.Addr[2], a.Addr[3]).String(), strconv.Itoa(a.Port)))
		case *syscall.SockaddrInet6:
			addrs = append(addrs, net.JoinHostPort(net.IP(a.Addr[:]).String(), strconv.Itoa(a.Port)))
		default:
			addrs = append(addrs, fmt.Sprintf("%T:%v", sa, sa))
		}
	}); err != nil {
		return nil, err
	}
	slices.Sort(addrs)
	return addrs, nil
}

func portHoldSockets() ([]string, error) {
	var holds []string
	if err := eachTestFD(func(fd int, _ string) {
		socketType, err := syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_TYPE)
		if err != nil || socketType != syscall.SOCK_DGRAM {
			return
		}
		sa, err := syscall.Getsockname(fd)
		if err != nil {
			return
		}
		inet, ok := sa.(*syscall.SockaddrInet4)
		if !ok || inet.Addr != [4]byte{127, 0, 0, 1} {
			return
		}
		if _, peerErr := syscall.Getpeername(fd); !errors.Is(peerErr, syscall.ENOTCONN) {
			return
		}
		holds = append(holds, net.JoinHostPort("127.0.0.1", strconv.Itoa(inet.Port)))
	}); err != nil {
		return nil, err
	}
	slices.Sort(holds)
	return holds, nil
}

func addedEntries(before, after []string) []string {
	var added []string
	for _, entry := range after {
		if !slices.Contains(before, entry) {
			added = append(added, entry)
		}
	}
	return added
}

func eachTestFD(fn func(fd int, target string)) error {
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		fd, err := strconv.Atoi(entry.Name())
		if err != nil || fd < 3 {
			continue
		}
		target, err := os.Readlink(filepath.Join("/proc/self/fd", entry.Name()))
		if err != nil {
			continue
		}
		fn(fd, target)
	}
	return nil
}

// TestHarnessStartupDoesNotHoldPort checks that module Init sees port 0 on the
// first default Start without any pre-selected port or occupied listener, and
// an unbound reused port on restart.
func TestHarnessStartupDoesNotHoldPort(t *testing.T) {
	if os.Getenv(competingPortHookEnv) != "1" {
		out := runTestkitChildTest(t, "^TestHarnessStartupDoesNotHoldPort$", competingPortHookEnv+"=1")
		if strings.Contains(out, "competing port hook") {
			t.Fatalf("default first Start invoked testkit.Port port pre-selection:\n%s", out)
		}
	}
	state := &inheritedListenerState{}
	t.Cleanup(state.stopChildren)
	var mu sync.Mutex
	var moduleAddresses []string
	var firstPort int
	var firstStarted bool
	var firstURL string
	var firstListeners []string
	var firstPortHolds []string
	var moduleCalls int
	var h *Harness
	modules := func(c host.Config, clk clock.Clock) []core.Module {
		mu.Lock()
		moduleCalls++
		startNumber := moduleCalls
		address := c.Address
		moduleAddresses = append(moduleAddresses, address)
		mu.Unlock()
		return []core.Module{{
			Name: "harness-startup-port-probe",
			Init: func(context.Context, *core.Registry, any) error {
				if startNumber == 1 {
					h.mu.Lock()
					port := h.port
					started := h.started
					url := h.url
					h.mu.Unlock()
					listeners, listenersErr := listeningSocketAddrs()
					holds, holdsErr := portHoldSockets()
					mu.Lock()
					firstPort = port
					firstStarted = started
					firstURL = url
					firstListeners = listeners
					firstPortHolds = holds
					mu.Unlock()
					if listenersErr != nil {
						return listenersErr
					}
					return holdsErr
				}
				port, err := parseListenPort(address)
				if err != nil {
					return err
				}
				state.addBindable(portBindable(address))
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
				return nil
			},
			Stop: func(context.Context, *core.Registry, any) error {
				state.stopChildren()
				return nil
			},
		}}
	}
	h = NewHarness(t, withTestModules(modules))
	baselineListeners, err := listeningSocketAddrs()
	if err != nil {
		t.Fatalf("listing baseline listeners: %v", err)
	}
	baselinePortHolds, err := portHoldSockets()
	if err != nil {
		t.Fatalf("listing baseline port hold sockets: %v", err)
	}
	h.mu.Lock()
	initialPort := h.port
	h.mu.Unlock()
	if initialPort != 0 {
		t.Fatalf("Harness port before first Start = %d, want unset", initialPort)
	}
	h.Start()
	firstURLActual := h.URL()
	boundAddress := strings.TrimPrefix(firstURLActual, "http://")
	portHoldsAfterFirstStart, err := portHoldSockets()
	if err != nil {
		t.Fatalf("listing port hold sockets after first Start: %v", err)
	}
	if added := addedEntries(baselinePortHolds, portHoldsAfterFirstStart); len(added) > 0 {
		t.Fatalf("port hold sockets opened by first Start = %v", added)
	}
	h.Restart()
	if h.URL() != firstURLActual {
		t.Fatalf("URL after Restart = %q, want %q", h.URL(), firstURLActual)
	}
	h.Stop()
	bindable, found, spawned := state.snapshot()
	mu.Lock()
	calls := moduleCalls
	addresses := append([]string(nil), moduleAddresses...)
	firstObservedPort := firstPort
	firstObservedStarted := firstStarted
	firstObservedURL := firstURL
	firstObservedListeners := append([]string(nil), firstListeners...)
	firstObservedPortHolds := append([]string(nil), firstPortHolds...)
	mu.Unlock()
	if calls != 2 {
		t.Fatalf("module config callback count = %d, want 2", calls)
	}
	if len(addresses) != 2 || addresses[0] != "127.0.0.1:0" || addresses[1] != boundAddress {
		t.Fatalf("module config addresses = %v, want [127.0.0.1:0 %s]", addresses, boundAddress)
	}
	if firstObservedPort != 0 || firstObservedStarted || firstObservedURL != "" {
		t.Fatalf("first module Init saw harness port=%d started=%v url=%q, want unset",
			firstObservedPort, firstObservedStarted, firstObservedURL)
	}
	if added := addedEntries(baselineListeners, firstObservedListeners); len(added) > 0 {
		t.Fatalf("first module Init listening sockets added during first Start = %v", added)
	}
	if added := addedEntries(baselinePortHolds, firstObservedPortHolds); len(added) > 0 {
		t.Fatalf("first module Init port hold sockets added during first Start = %v", added)
	}
	if len(bindable) != 1 || !bindable[0] {
		t.Fatalf("restart module Init port bindable observations = %v, want [true]", bindable)
	}
	if found != 0 {
		t.Fatalf("module Init found %d bound listener sockets during startup, want 0", found)
	}
	if spawned != 0 {
		t.Fatalf("module Init inherited %d listener sockets, want 0", spawned)
	}
}

// TestHarnessDefaultStartUsesPortZero checks that the first default Start passes
// 127.0.0.1:0 to module and WithConfig callbacks while exposing the system-assigned
// address, and that later default starts reuse that bound address.
func TestHarnessDefaultStartUsesPortZero(t *testing.T) {
	var mu sync.Mutex
	var moduleAddresses []string
	var configAddresses []string
	modules := withTestModules(func(c host.Config, _ clock.Clock) []core.Module {
		mu.Lock()
		moduleAddresses = append(moduleAddresses, c.Address)
		mu.Unlock()
		return nil
	})
	h := NewHarness(t, modules, WithConfig(func(c *host.Config) {
		mu.Lock()
		configAddresses = append(configAddresses, c.Address)
		mu.Unlock()
	}))
	if got := h.Config(); got != (host.Config{}) {
		t.Fatalf("Config before Start = %+v, want zero Config", got)
	}
	h.Start()
	firstURL := h.URL()
	boundAddress := strings.TrimPrefix(firstURL, "http://")
	hostPart, portText, err := net.SplitHostPort(boundAddress)
	if err != nil {
		t.Fatalf("splitting first URL %q: %v", firstURL, err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port <= 0 || hostPart != "127.0.0.1" {
		t.Fatalf("first URL = %q, want http://127.0.0.1:<non-zero port>", firstURL)
	}
	if got := h.Config().Address; got != boundAddress {
		t.Fatalf("Config().Address after Start = %q, want %q", got, boundAddress)
	}
	h.mu.Lock()
	internalPort := h.port
	h.mu.Unlock()
	if internalPort != port {
		t.Fatalf("Harness port after Start = %d, want %d", internalPort, port)
	}
	checkAddresses := func(want ...string) {
		t.Helper()
		mu.Lock()
		gotModules := append([]string(nil), moduleAddresses...)
		gotConfigs := append([]string(nil), configAddresses...)
		mu.Unlock()
		expected := strings.Join(want, ",")
		if got := strings.Join(gotModules, ","); got != expected {
			t.Fatalf("module config addresses = %q, want %q", got, expected)
		}
		if got := strings.Join(gotConfigs, ","); got != expected {
			t.Fatalf("WithConfig callback addresses = %q, want %q", got, expected)
		}
	}
	checkAddresses("127.0.0.1:0")
	h.Restart()
	if h.URL() != firstURL {
		t.Fatalf("URL after Restart = %q, want %q", h.URL(), firstURL)
	}
	if got := h.Config().Address; got != boundAddress {
		t.Fatalf("Config().Address after Restart = %q, want %q", got, boundAddress)
	}
	checkAddresses("127.0.0.1:0", boundAddress)
	h.Stop()
	h.Start()
	if h.URL() != firstURL {
		t.Fatalf("URL after Stop restart = %q, want %q", h.URL(), firstURL)
	}
	if got := h.Config().Address; got != boundAddress {
		t.Fatalf("Config().Address after Stop restart = %q, want %q", got, boundAddress)
	}
	checkAddresses("127.0.0.1:0", boundAddress, boundAddress)
	h.Kill()
	h.Restart()
	if h.URL() != firstURL {
		t.Fatalf("URL after Kill restart = %q, want %q", h.URL(), firstURL)
	}
	if got := h.Config().Address; got != boundAddress {
		t.Fatalf("Config().Address after Kill restart = %q, want %q", got, boundAddress)
	}
	checkAddresses("127.0.0.1:0", boundAddress, boundAddress, boundAddress)
	h.Stop()
}

// TestHarnessWithConfigExplicitAddress checks that explicit fixed and port 0
// Address values from WithConfig are honored and later default restarts reuse
// the resulting bound address.
func TestHarnessWithConfigExplicitAddress(t *testing.T) {
	var mu sync.Mutex
	var moduleAddresses []string
	var configAddresses []string
	snapshot := func() (modules, configs []string) {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), moduleAddresses...), append([]string(nil), configAddresses...)
	}
	recordConfig := func(c *host.Config) {
		mu.Lock()
		configAddresses = append(configAddresses, c.Address)
		mu.Unlock()
	}
	firstAddress := "127.0.0.1:" + strconv.Itoa(Port(t))
	h := NewHarness(t,
		withTestModules(func(c host.Config, _ clock.Clock) []core.Module {
			mu.Lock()
			moduleAddresses = append(moduleAddresses, c.Address)
			mu.Unlock()
			return nil
		}),
		WithConfig(func(c *host.Config) {
			recordConfig(c)
			c.Address = firstAddress
		}),
	)
	h.Start()
	if h.URL() != "http://"+firstAddress {
		t.Fatalf("URL after explicit first address = %q, want %q", h.URL(), "http://"+firstAddress)
	}
	if got := h.Config().Address; got != firstAddress {
		t.Fatalf("Config().Address after explicit first address = %q, want %q", got, firstAddress)
	}
	modules, configs := snapshot()
	if len(modules) != 1 || modules[0] != firstAddress {
		t.Fatalf("module config addresses after explicit first address = %v, want [%s]", modules, firstAddress)
	}
	if len(configs) != 1 || configs[0] != "127.0.0.1:0" {
		t.Fatalf("WithConfig callback addresses after explicit first address = %v, want [127.0.0.1:0]", configs)
	}

	h.Stop()
	h.Restart(WithConfig(recordConfig))
	if h.URL() != "http://"+firstAddress {
		t.Fatalf("URL after default restart = %q, want %q", h.URL(), "http://"+firstAddress)
	}
	if got := h.Config().Address; got != firstAddress {
		t.Fatalf("Config().Address after default restart = %q, want %q", got, firstAddress)
	}
	modules, configs = snapshot()
	if len(modules) != 2 || modules[1] != firstAddress {
		t.Fatalf("module config addresses after default restart = %v, want second %s", modules, firstAddress)
	}
	if len(configs) != 2 || configs[1] != firstAddress {
		t.Fatalf("WithConfig callback addresses after default restart = %v, want second %s", configs, firstAddress)
	}

	secondAddress := "127.0.0.1:" + strconv.Itoa(Port(t))
	h.Restart(WithConfig(func(c *host.Config) { c.Address = secondAddress }))
	if h.URL() != "http://"+secondAddress {
		t.Fatalf("URL after explicit second address = %q, want %q", h.URL(), "http://"+secondAddress)
	}
	if got := h.Config().Address; got != secondAddress {
		t.Fatalf("Config().Address after explicit second address = %q, want %q", got, secondAddress)
	}
	modules, _ = snapshot()
	if len(modules) != 3 || modules[2] != secondAddress {
		t.Fatalf("module config addresses after explicit second address = %v, want third %s", modules, secondAddress)
	}

	h.Restart(WithConfig(recordConfig))
	if h.URL() != "http://"+secondAddress {
		t.Fatalf("URL after default restart of second address = %q, want %q", h.URL(), "http://"+secondAddress)
	}
	if got := h.Config().Address; got != secondAddress {
		t.Fatalf("Config().Address after default restart of second address = %q, want %q", got, secondAddress)
	}
	modules, configs = snapshot()
	if len(modules) != 4 || modules[3] != secondAddress {
		t.Fatalf("module config addresses after default restart of second address = %v, want fourth %s", modules, secondAddress)
	}
	if len(configs) != 3 || configs[2] != secondAddress {
		t.Fatalf("WithConfig callback addresses after default restart of second address = %v, want third %s", configs, secondAddress)
	}

	h.Restart(WithConfig(func(c *host.Config) { c.Address = "127.0.0.1:0" }))
	newURL := h.URL()
	newBoundAddress := strings.TrimPrefix(newURL, "http://")
	hostPart, portText, err := net.SplitHostPort(newBoundAddress)
	if err != nil {
		t.Fatalf("splitting explicit port 0 URL %q: %v", newURL, err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port <= 0 || hostPart != "127.0.0.1" {
		t.Fatalf("explicit port 0 URL = %q, want http://127.0.0.1:<non-zero port>", newURL)
	}
	if got := h.Config().Address; got != newBoundAddress {
		t.Fatalf("Config().Address after explicit port 0 = %q, want %q", got, newBoundAddress)
	}
	modules, _ = snapshot()
	if len(modules) != 5 || modules[4] != "127.0.0.1:0" {
		t.Fatalf("module config addresses after explicit port 0 = %v, want fifth 127.0.0.1:0", modules)
	}

	h.Restart(WithConfig(recordConfig))
	if h.URL() != newURL {
		t.Fatalf("URL after default restart of port 0 result = %q, want %q", h.URL(), newURL)
	}
	if got := h.Config().Address; got != newBoundAddress {
		t.Fatalf("Config().Address after default restart of port 0 result = %q, want %q", got, newBoundAddress)
	}
	modules, configs = snapshot()
	if len(modules) != 6 || modules[5] != newBoundAddress {
		t.Fatalf("module config addresses after default restart of port 0 result = %v, want sixth %s", modules, newBoundAddress)
	}
	if len(configs) != 4 || configs[3] != newBoundAddress {
		t.Fatalf("WithConfig callback addresses after default restart of port 0 result = %v, want fourth %s", configs, newBoundAddress)
	}
	h.Stop()
}

// TestHarnessConfigFailedStartKeepsPrevious checks that a failed Start leaves
// Config and URL at the last successful Start's bound values.
func TestHarnessConfigFailedStartKeepsPrevious(t *testing.T) {
	rec := newHarnessTB(t)
	var h *Harness
	runInHarnessGoroutine(func() { h = newHarness(rec, withTestModules(staticModules())) })
	if got := h.Config(); got != (host.Config{}) {
		t.Fatalf("Config before Start = %+v, want zero Config", got)
	}
	runInHarnessGoroutine(func() { h.Start() })
	started := h.Config()
	startedURL := h.URL()
	if started.Address != strings.TrimPrefix(startedURL, "http://") {
		t.Fatalf("Config().Address after Start = %q, want %q", started.Address, strings.TrimPrefix(startedURL, "http://"))
	}
	runInHarnessGoroutine(func() {
		h.Restart(WithConfig(func(c *host.Config) {
			c.DataDir = c.DataDir + "-changed"
		}))
	})
	if !rec.didFail() {
		t.Fatalf("Restart with a changed DataDir did not fail the test")
	}
	if got := h.Config(); got != started {
		t.Fatalf("Config after failed Start = %+v, want previous %+v", got, started)
	}
	if got := h.URL(); got != startedURL {
		t.Fatalf("URL after failed Start = %q, want %q", got, startedURL)
	}
	rec.runCleanups()
}

// TestHarnessConfigFailedFirstStartKeepsZero checks that a failed first Start
// leaves Config at its zero value.
func TestHarnessConfigFailedFirstStartKeepsZero(t *testing.T) {
	rec := newHarnessTB(t)
	var h *Harness
	runInHarnessGoroutine(func() {
		h = newHarness(rec, withTestModules(staticModules()), WithConfig(func(c *host.Config) {
			c.DataDir = c.DataDir + "-changed"
		}))
	})
	runInHarnessGoroutine(func() { h.Start() })
	if !rec.didFail() {
		t.Fatalf("Start with a changed DataDir did not fail the test")
	}
	if got := h.Config(); got != (host.Config{}) {
		t.Fatalf("Config after failed first Start = %+v, want zero Config", got)
	}
	rec.runCleanups()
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
