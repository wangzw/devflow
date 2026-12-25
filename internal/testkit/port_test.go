package testkit

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"iter"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const (
	portTestCount         = 64
	portTestHelperEnv     = "DEVFLOW_TESTKIT_PORT_HELPER"
	portTestOutputEnv     = "DEVFLOW_TESTKIT_PORT_OUTPUT"
	portTestHeldPortsEnv  = "DEVFLOW_TESTKIT_PORT_HELD_PORTS"
	portTestNoFilesEnv    = "DEVFLOW_TESTKIT_PORT_NO_FILES_HELPER"
	portTestCheckFDsEnv   = "DEVFLOW_TESTKIT_PORT_CHECK_FDS"
	portTestHolderEnv     = "DEVFLOW_TESTKIT_PORT_HOLDER_HELPER"
	portTestNoFilesCount  = 8
	portTestHolderPrefix  = "held port "
	portTestHelperTimeout = time.Minute
	portTestLegacyLockDir = "/tmp/devflow-testkit-ports-%d"
)

// The test's expectation of the documented port rule is written independently
// from literal bounds rather than read back from the implementation.
const (
	testPortMin            = 10000
	testPortPreferredMax   = 19999
	testPortAbsoluteMin    = 1024
	testPortMax            = 65535
	testPortPoolMin        = 4096
	testDefaultServicePort = 40700
	testFallbackPortMin    = 20000
	testFallbackPortMax    = 32000
	testEphemeralRangePath = "/proc/sys/net/ipv4/ip_local_port_range"
)

type portTestTB struct {
	testing.TB
	mu  sync.Mutex
	err error
}

func (b *portTestTB) Helper() {}

func (b *portTestTB) Fatalf(format string, args ...any) {
	b.mu.Lock()
	if b.err == nil {
		b.err = fmt.Errorf(format, args...)
	}
	b.mu.Unlock()
	runtime.Goexit()
}

func (b *portTestTB) errValue() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.err
}

func testReadEphemeralRange(t testing.TB) (int, int, bool) {
	t.Helper()
	data, err := os.ReadFile(testEphemeralRangePath)
	if err != nil {
		return 0, 0, false
	}
	fields := strings.Fields(string(data))
	if len(fields) != 2 {
		return 0, 0, false
	}
	low, lowErr := strconv.Atoi(fields[0])
	high, highErr := strconv.Atoi(fields[1])
	if lowErr != nil || highErr != nil || low < 1 || high > testPortMax || low > high {
		return 0, 0, false
	}
	return low, high, true
}

func testOutsideSpans(minPort, maxPort, low, high int) []portSpan {
	var spans []portSpan
	if low > minPort {
		end := low - 1
		if end > maxPort {
			end = maxPort
		}
		if minPort <= end {
			spans = append(spans, portSpan{min: minPort, max: end})
		}
	}
	if high < maxPort {
		start := high + 1
		if start < minPort {
			start = minPort
		}
		if start <= maxPort {
			spans = append(spans, portSpan{min: start, max: maxPort})
		}
	}
	return spans
}

func testExcludePort(spans []portSpan, port int) []portSpan {
	out := make([]portSpan, 0, len(spans)+1)
	for _, span := range spans {
		if port < span.min || port > span.max {
			out = append(out, span)
			continue
		}
		if span.min < port {
			out = append(out, portSpan{min: span.min, max: port - 1})
		}
		if port < span.max {
			out = append(out, portSpan{min: port + 1, max: span.max})
		}
	}
	return out
}

func testSpanTotal(spans []portSpan) int {
	total := 0
	for _, span := range spans {
		total += span.max - span.min + 1
	}
	return total
}

func testPortInSpans(spans []portSpan, port int) bool {
	for _, span := range spans {
		if port >= span.min && port <= span.max {
			return true
		}
	}
	return false
}

func testExpectedPortSpans(t testing.TB) []portSpan {
	t.Helper()
	low, high, ok := testReadEphemeralRange(t)
	if !ok {
		return testExcludePort([]portSpan{{min: testFallbackPortMin, max: testFallbackPortMax}}, testDefaultServicePort)
	}
	preferred := testOutsideSpans(testPortMin, testPortPreferredMax, low, high)
	if len(preferred) == 1 && preferred[0].min == testPortMin && preferred[0].max == testPortPreferredMax {
		return testExcludePort(preferred, testDefaultServicePort)
	}
	spans := testOutsideSpans(testPortMin, testPortMax, low, high)
	if testSpanTotal(spans) < testPortPoolMin {
		spans = testOutsideSpans(testPortAbsoluteMin, testPortMax, low, high)
	}
	return testExcludePort(spans, testDefaultServicePort)
}

// TestPortConcurrentUniqueness checks concurrent Port calls return distinct
// ports within the documented spans and outside the OS ephemeral range.
func TestPortConcurrentUniqueness(t *testing.T) {
	t.Parallel()
	ports := make([]int, portTestCount)
	errs := make(chan error, portTestCount)
	var wg sync.WaitGroup
	for i := range ports {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tb := &portTestTB{TB: t}
			defer func() {
				if err := tb.errValue(); err != nil {
					errs <- err
				}
			}()
			ports[i] = Port(tb)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("Port failed in a worker goroutine: %v", err)
	}
	checkPortSet(t, ports)
}

// TestPortCrossProcessUniqueness checks that a process with its own TMPDIR,
// GOTMPDIR, HOME and working directory, like a test run in another worktree,
// can neither take nor bind the UDP port of any port this process holds and
// receives none of them from Port.
func TestPortCrossProcessUniqueness(t *testing.T) {
	if os.Getenv(portTestHelperEnv) == "1" {
		checkPortsHeldByParent(t)
		ports := make([]int, portTestCount)
		for i := range ports {
			ports[i] = Port(t)
		}
		checkPortSet(t, ports)
		output := os.Getenv(portTestOutputEnv)
		if output == "" {
			t.Fatal("missing port helper output path")
		}
		data, err := json.Marshal(ports)
		if err != nil {
			t.Fatalf("encode helper ports: %v", err)
		}
		if err := os.WriteFile(output, data, 0o600); err != nil {
			t.Fatalf("write helper ports: %v", err)
		}
		return
	}
	t.Parallel()

	parent := make([]int, portTestCount)
	for i := range parent {
		parent[i] = Port(t)
	}
	checkPortSet(t, parent)

	heldPorts := make([]string, len(parent))
	for i, port := range parent {
		heldPorts[i] = strconv.Itoa(port)
	}
	output := filepath.Join(t.TempDir(), "child-ports.json")
	out, err := runPortTestHelper(t, "^TestPortCrossProcessUniqueness$", newPortTestChildDirs(t),
		portTestHelperEnv+"=1",
		portTestOutputEnv+"="+output,
		portTestHeldPortsEnv+"="+strings.Join(heldPorts, ","),
	)
	if err != nil {
		t.Fatalf("port helper process failed: %v\n%s", err, out)
	}
	data, err := os.ReadFile(output)
	if err != nil {
		t.Fatalf("read helper ports: %v", err)
	}
	var child []int
	if err := json.Unmarshal(data, &child); err != nil {
		t.Fatalf("decode helper ports: %v", err)
	}
	if len(child) != portTestCount {
		t.Fatalf("helper returned %d ports, want %d", len(child), portTestCount)
	}
	checkPortSet(t, child)
	held := make(map[int]struct{}, len(parent))
	for _, port := range parent {
		held[port] = struct{}{}
	}
	for _, port := range child {
		if _, ok := held[port]; ok {
			t.Errorf("port %d was returned to both parent and helper process", port)
		}
	}
}

func checkPortSet(t *testing.T, ports []int) {
	t.Helper()
	expected := testExpectedPortSpans(t)
	low, high, haveRange := testReadEphemeralRange(t)
	seen := make(map[int]struct{}, len(ports))
	for i, port := range ports {
		if !testPortInSpans(expected, port) {
			t.Errorf("port[%d] = %d, want within documented spans", i, port)
		}
		if haveRange && port >= low && port <= high {
			t.Errorf("port[%d] = %d, want outside ephemeral range %d..%d", i, port, low, high)
		}
		if port == testDefaultServicePort {
			t.Errorf("port[%d] = 40700, the default service port", i)
		}
		if _, dup := seen[port]; dup {
			t.Errorf("port %d returned more than once", port)
		}
		seen[port] = struct{}{}
	}
}

// TestPortReturnsPortOutsideEphemeralRange checks that Port follows the
// documented priority and excludes the default service port.
func TestPortReturnsPortOutsideEphemeralRange(t *testing.T) {
	t.Parallel()
	expected := testExpectedPortSpans(t)
	port := Port(t)
	if !testPortInSpans(expected, port) {
		t.Fatalf("Port returned %d, want within documented spans %v", port, expected)
	}
	low, high, haveRange := testReadEphemeralRange(t)
	if haveRange && port >= low && port <= high {
		t.Fatalf("Port returned %d inside ephemeral range %d..%d", port, low, high)
	}
	if haveRange && (low > testPortPreferredMax || high < testPortMin) &&
		(port < testPortMin || port > testPortPreferredMax) {
		t.Fatalf("Port returned %d, want preferred interval %d..%d when it does not overlap ephemeral range",
			port, testPortMin, testPortPreferredMax)
	}
	if port == testDefaultServicePort {
		t.Fatalf("Port returned %d, the default service port", port)
	}
}

// TestPortSpansOutsideEphemeralRange checks that port spans follow the
// documented priority, lie outside given ephemeral ranges, exclude the default
// service port, and fall back to the fixed interval when the range is unavailable.
func TestPortSpansOutsideEphemeralRange(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		low       int
		high      int
		haveRange bool
		want      []portSpan
	}{
		{
			name:      "preferred interval used when ephemeral range starts above it",
			low:       20000,
			high:      65535,
			haveRange: true,
			want:      []portSpan{{min: 10000, max: 19999}},
		},
		{
			name:      "preferred interval used for typical kernel range",
			low:       32768,
			high:      60999,
			haveRange: true,
			want:      []portSpan{{min: 10000, max: 19999}},
		},
		{
			name:      "overlap widens and lower floor used when preferred has too few ports",
			low:       12000,
			high:      65000,
			haveRange: true,
			want:      []portSpan{{min: 1024, max: 11999}, {min: 65001, max: 65535}},
		},
		{
			name:      "default service port excluded after overlap",
			low:       15000,
			high:      40000,
			haveRange: true,
			want:      []portSpan{{min: 10000, max: 14999}, {min: 40001, max: 40699}, {min: 40701, max: 65535}},
		},
		{
			name:      "ephemeral range covering preferred interval uses upper range",
			low:       10000,
			high:      19999,
			haveRange: true,
			want:      []portSpan{{min: 20000, max: 40699}, {min: 40701, max: 65535}},
		},
		{
			name:      "unreadable range uses fixed interval",
			haveRange: false,
			want:      []portSpan{{min: 20000, max: 32000}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := buildPortSpans(tc.low, tc.high, tc.haveRange)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("buildPortSpans(%d, %d, %v) = %v, want %v", tc.low, tc.high, tc.haveRange, got, tc.want)
			}
			for _, span := range got {
				if tc.haveRange && span.min <= tc.high && span.max >= tc.low {
					t.Errorf("span %d..%d overlaps ephemeral range %d..%d", span.min, span.max, tc.low, tc.high)
				}
				if span.min <= testDefaultServicePort && testDefaultServicePort <= span.max {
					t.Errorf("span %d..%d contains the default service port %d", span.min, span.max, testDefaultServicePort)
				}
			}
		})
	}
}

// TestParseEphemeralPortRange checks that port ranges are parsed from two
// integers and that malformed or out-of-bounds input is rejected.
func TestParseEphemeralPortRange(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		text      string
		low       int
		high      int
		haveRange bool
	}{
		{name: "kernel file format", text: "20000\t65535\n", low: 20000, high: 65535, haveRange: true},
		{name: "surrounding spaces", text: " 32768 60999 ", low: 32768, high: 60999, haveRange: true},
		{name: "empty", text: "", haveRange: false},
		{name: "one field", text: "32768", haveRange: false},
		{name: "non-numeric", text: "low high", haveRange: false},
		{name: "zero lower bound", text: "0 60999", haveRange: false},
		{name: "upper bound too large", text: "32768 70000", haveRange: false},
		{name: "inverted range", text: "60000 30000", haveRange: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			low, high, ok := parseEphemeralPortRange(tc.text)
			if ok != tc.haveRange || low != tc.low || high != tc.high {
				t.Fatalf("parseEphemeralPortRange(%q) = (%d, %d, %v), want (%d, %d, %v)",
					tc.text, low, high, ok, tc.low, tc.high, tc.haveRange)
			}
		})
	}
}

func portTestEnvWith(env []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if !strings.HasPrefix(entry, prefix) {
			out = append(out, entry)
		}
	}
	return append(out, prefix+value)
}

// TestPortSkipsOccupiedPort checks that port selection probes a listening
// conflict and skips the occupied port.
func TestPortSkipsOccupiedPort(t *testing.T) {
	expected := testExpectedPortSpans(t)
	occupied, occupiedIndex, occupiedPort := occupyUnlockedPort(t, expected, func(candidate int) (net.Listener, error) {
		return net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(candidate)))
	})
	if occupied == nil {
		t.Fatal("could not occupy a port in the allowed range")
	}
	t.Cleanup(func() { _ = occupied.Close() })

	got := portFrom(t, expected, occupiedIndex)
	if got == occupiedPort {
		t.Fatalf("port selection returned occupied port %d", occupiedPort)
	}
	if !testPortInSpans(expected, got) {
		t.Fatalf("port selection returned %d, want within documented spans %v", got, expected)
	}
	conn, err := portTestBindUDP(occupiedPort)
	if err != nil {
		t.Fatalf("UDP port %d of the skipped port was not released: %v", occupiedPort, err)
	}
	if closeErr := conn.Close(); closeErr != nil {
		t.Fatalf("closing UDP port %d: %v", occupiedPort, closeErr)
	}
}

// TestPortFailsOnUnexpectedBindError checks that a UDP bind failure other than
// the port being in use fails the test at once instead of trying the next port.
func TestPortFailsOnUnexpectedBindError(t *testing.T) {
	t.Parallel()
	tb := &portTestTB{TB: t}
	listenerCalled := false
	done := make(chan struct{})
	go func() {
		defer close(done)
		reservePort(tb, portMax+1, func(int) (net.Listener, error) {
			listenerCalled = true
			return portTestStubListener{}, nil
		})
	}()
	<-done
	err := tb.errValue()
	if err == nil {
		t.Fatalf("reservePort(%d) did not fail the test", portMax+1)
	}
	if !strings.Contains(err.Error(), strconv.Itoa(portMax+1)) {
		t.Fatalf("failure %q does not name port %d", err, portMax+1)
	}
	if listenerCalled {
		t.Fatalf("reservePort probed port %d after the UDP bind failed", portMax+1)
	}
}

func occupyUnlockedPort(
	t testing.TB,
	spans []portSpan,
	listen func(candidate int) (net.Listener, error),
) (net.Listener, int, int) {
	t.Helper()
	for index, candidate := range portTestCandidates(spans) {
		hold, err := portTestBindUDP(candidate)
		if err != nil {
			if !errors.Is(err, syscall.EADDRINUSE) {
				t.Fatalf("binding UDP port %d: %v", candidate, err)
			}
			continue
		}
		_ = hold.Close()
		ln, listenErr := listen(candidate)
		if listenErr != nil {
			continue
		}
		return ln, index, candidate
	}
	return nil, -1, 0
}

type portTestStubListener struct{}

func (portTestStubListener) Accept() (net.Conn, error) { return nil, net.ErrClosed }
func (portTestStubListener) Close() error              { return nil }
func (portTestStubListener) Addr() net.Addr            { return &net.TCPAddr{} }

// TestPortSkipsOccupiedPortDoesNotProbeLockedPort checks that reservePort holds
// a candidate's UDP port before probing it with a listener.
func TestPortSkipsOccupiedPortDoesNotProbeLockedPort(t *testing.T) {
	expected := testExpectedPortSpans(t)
	var heldPort int
	var hold *net.UDPConn
	for _, candidate := range portTestCandidates(expected) {
		conn, err := portTestBindUDP(candidate)
		if err == nil {
			heldPort, hold = candidate, conn
			break
		}
		if !errors.Is(err, syscall.EADDRINUSE) {
			t.Fatalf("binding UDP port %d: %v", candidate, err)
		}
	}
	if hold == nil {
		t.Fatal("could not hold a port in the allowed range")
	}
	t.Cleanup(func() { _ = hold.Close() })

	probedHeld := false
	if _, ok := reservePort(t, heldPort, func(int) (net.Listener, error) {
		probedHeld = true
		return portTestStubListener{}, nil
	}); ok {
		t.Fatalf("reservePort reserved port %d held by another socket", heldPort)
	}
	if probedHeld {
		t.Fatalf("reservePort probed held port %d before holding it", heldPort)
	}

	for _, candidate := range portTestCandidates(expected) {
		if candidate == heldPort {
			continue
		}
		probeCalled := false
		var probeHeldErr error
		reserved, ok := reservePort(t, candidate, func(port int) (net.Listener, error) {
			probeCalled = true
			probeHeldErr = portTestUDPHeld(port)
			return portTestStubListener{}, nil
		})
		if !ok {
			continue
		}
		if reserved != candidate || !probeCalled {
			t.Fatalf("reservePort(%d) = %d, probe called %v; want reserved candidate after probe", candidate, reserved, probeCalled)
		}
		if probeHeldErr != nil {
			t.Fatalf("reservePort probed port %d without holding it: %v", candidate, probeHeldErr)
		}
		return
	}
	t.Fatalf("could not reserve an unheld port in %s", formatPortSpans(expected))
}

// TestPortLockReleasedAfterTest checks that a port can be bound and taken again
// once the test that reserved it has finished.
func TestPortLockReleasedAfterTest(t *testing.T) {
	var port int
	t.Run("reserve", func(t *testing.T) {
		port = Port(t)
	})
	if port == 0 {
		t.Fatal("no port was reserved")
	}
	conn, err := portTestBindUDP(port)
	if err != nil {
		t.Fatalf("binding UDP port %d after the reserving test ended: %v", port, err)
	}
	if closeErr := conn.Close(); closeErr != nil {
		t.Fatalf("closing UDP port %d: %v", port, closeErr)
	}
	got, err := portTestTakeOnly(t, port)
	if err != nil {
		t.Fatalf("portFrom could not take port %d after the reserving test ended: %v", port, err)
	}
	if got != port {
		t.Fatalf("portFrom returned %d, want port %d after the reserving test ended", got, port)
	}
}

// TestPortLockHeld checks that a returned port stays held until the test
// finishes.
func TestPortLockHeld(t *testing.T) {
	t.Parallel()
	port := Port(t)
	if err := portTestUDPHeld(port); err != nil {
		t.Fatalf("port %d is not held until the test finishes: %v", port, err)
	}
	if got, err := portTestTakeOnly(t, port); err == nil {
		t.Fatalf("portFrom took port %d (returned %d) before the test that reserved it finished", port, got)
	}
	checkPortHeldOnlyOnLoopbackAddress(t, port)
}

// checkPortHeldOnlyOnLoopbackAddress checks that the hold binds 127.0.0.1 and
// not a wider address: 127.0.0.2 on the same port is still free.
func checkPortHeldOnlyOnLoopbackAddress(t *testing.T, port int) {
	t.Helper()
	other, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 2), Port: port})
	switch {
	case err == nil:
		if closeErr := other.Close(); closeErr != nil {
			t.Fatalf("closing UDP port %d on 127.0.0.2: %v", port, closeErr)
		}
	case errors.Is(err, syscall.EADDRNOTAVAIL):
		t.Logf("skipping the 127.0.0.2 check: this system has no 127.0.0.2: %v", err)
	default:
		t.Fatalf("UDP port %d on 127.0.0.2 could not be bound, so the hold is not limited to 127.0.0.1: %v", port, err)
	}
	holds, err := portHoldSockets()
	if err != nil {
		t.Logf("skipping the held socket address check: reading /proc/self/fd: %v", err)
		return
	}
	if want := net.JoinHostPort("127.0.0.1", strconv.Itoa(port)); !slices.Contains(holds, want) {
		t.Fatalf("held sockets %v do not include %s", holds, want)
	}
}

// TestPortWritesNoFiles checks that choosing and holding ports opens no file or
// directory, leaves TMPDIR, GOTMPDIR, HOME and the working directory empty and
// creates no lock directory under /tmp.
func TestPortWritesNoFiles(t *testing.T) {
	if os.Getenv(portTestNoFilesEnv) == "1" {
		holdPortsCheckingDescriptors(t)
		return
	}
	t.Parallel()
	legacyDir := fmt.Sprintf(portTestLegacyLockDir, os.Getuid())
	legacyExisted := portTestPathExists(t, legacyDir)
	checkFDs := "1"
	if _, err := os.ReadDir("/proc/self/fd"); err != nil {
		checkFDs = "0"
		t.Logf("skipping the open descriptor check: reading /proc/self/fd: %v", err)
	}
	dirs := newPortTestChildDirs(t)
	out, err := runPortTestHelper(t, "^TestPortWritesNoFiles$", dirs,
		portTestNoFilesEnv+"=1",
		portTestCheckFDsEnv+"="+checkFDs,
	)
	if err != nil {
		t.Errorf("port helper process failed: %v\n%s", err, out)
	}
	for _, dir := range dirs.all() {
		entries, readErr := os.ReadDir(dir)
		if readErr != nil {
			t.Errorf("reading %s after choosing ports: %v", dir, readErr)
			continue
		}
		names := make([]string, len(entries))
		for i, entry := range entries {
			names[i] = entry.Name()
		}
		if len(names) > 0 {
			t.Errorf("%s is not empty after choosing ports: %v", dir, names)
		}
	}
	if !legacyExisted && portTestPathExists(t, legacyDir) {
		t.Errorf("choosing ports created %s", legacyDir)
	}
}

func holdPortsCheckingDescriptors(t *testing.T) {
	t.Helper()
	checkFDs := os.Getenv(portTestCheckFDsEnv) == "1"
	var before map[int]string
	if checkFDs {
		// Start the runtime network poller first: its descriptors are not sockets.
		poller, err := portTestBindUDP(0)
		if err != nil {
			t.Fatalf("starting the network poller: %v", err)
		}
		if closeErr := poller.Close(); closeErr != nil {
			t.Fatalf("closing the network poller probe: %v", closeErr)
		}
		before = portTestFDTargets(t)
	}
	for range portTestNoFilesCount {
		Port(t)
	}
	if !checkFDs {
		return
	}
	var opened []string
	for fd, target := range portTestFDTargets(t) {
		if before[fd] != target && !strings.HasPrefix(target, "socket:[") {
			opened = append(opened, fmt.Sprintf("%d -> %s", fd, target))
		}
	}
	slices.Sort(opened)
	if len(opened) > 0 {
		t.Errorf("descriptors opened while choosing ports that are not sockets: %v", opened)
	}
}

func portTestFDTargets(t *testing.T) map[int]string {
	t.Helper()
	dir, err := os.Open("/proc/self/fd")
	if err != nil {
		t.Fatalf("opening /proc/self/fd: %v", err)
	}
	defer dir.Close()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		t.Fatalf("reading /proc/self/fd: %v", err)
	}
	self := int(dir.Fd())
	targets := make(map[int]string, len(names))
	for _, name := range names {
		fd, convErr := strconv.Atoi(name)
		if convErr != nil || fd == self {
			continue
		}
		target, linkErr := os.Readlink("/proc/self/fd/" + name)
		if linkErr != nil {
			continue
		}
		targets[fd] = target
	}
	return targets
}

func portTestPathExists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Lstat(path)
	if err == nil {
		return true
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("checking %s: %v", path, err)
	}
	return false
}

// TestPortReleasedAfterHolderExits checks that a port held by another process
// can be neither taken nor bound while that process runs and can be taken as
// soon as it exits or is killed.
func TestPortReleasedAfterHolderExits(t *testing.T) {
	if os.Getenv(portTestHolderEnv) == "1" {
		if _, err := fmt.Fprintf(os.Stdout, "%s%d\n", portTestHolderPrefix, Port(t)); err != nil {
			t.Fatalf("writing the held port: %v", err)
		}
		if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
			t.Fatalf("reading standard input: %v", err)
		}
		return
	}
	t.Run("exit", func(t *testing.T) { checkPortReleasedAfterHolder(t, false) })
	t.Run("kill", func(t *testing.T) { checkPortReleasedAfterHolder(t, true) })
}

func checkPortReleasedAfterHolder(t *testing.T, kill bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), portTestHelperTimeout)
	defer cancel()
	cmd, err := portTestHelperCommand(ctx, "^TestPortReleasedAfterHolderExits$", portTestHolderEnv+"=1")
	if err != nil {
		t.Fatal(err)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("holder stdin: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("holder stdout: %v", err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if startErr := cmd.Start(); startErr != nil {
		t.Fatalf("starting the holder process: %v", startErr)
	}
	reader := bufio.NewReader(stdout)
	wait := func() (string, error) {
		rest, _ := io.ReadAll(reader)
		waitErr := cmd.Wait()
		return string(rest) + stderr.String(), waitErr
	}
	abort := func(format string, args ...any) {
		t.Helper()
		_ = cmd.Process.Kill()
		out, _ := wait()
		t.Fatalf("%s\nholder output:\n%s", fmt.Sprintf(format, args...), out)
	}

	line, readErr := reader.ReadString('\n')
	portText, found := strings.CutPrefix(strings.TrimSpace(line), portTestHolderPrefix)
	port, convErr := strconv.Atoi(portText)
	if readErr != nil || !found || convErr != nil {
		abort("reading the holder's port: line %q, read error %v", line, readErr)
	}
	if heldErr := portTestUDPHeld(port); heldErr != nil {
		abort("port %d is not held while the holder process runs: %v", port, heldErr)
	}
	if got, takeErr := portTestTakeOnly(t, port); takeErr == nil {
		abort("portFrom took port %d (returned %d) while the holder process runs", port, got)
	}

	how := "exited"
	if kill {
		how = "was killed"
		if signalErr := cmd.Process.Signal(syscall.SIGKILL); signalErr != nil {
			abort("killing the holder process: %v", signalErr)
		}
	} else if closeErr := stdin.Close(); closeErr != nil {
		abort("closing the holder's standard input: %v", closeErr)
	}
	out, waitErr := wait()
	if ctx.Err() != nil {
		t.Fatalf("holder process timed out after %s:\n%s", portTestHelperTimeout, out)
	}
	if !kill && waitErr != nil {
		t.Fatalf("holder process failed: %v\n%s", waitErr, out)
	}
	got, takeErr := portTestTakeOnly(t, port)
	if takeErr != nil {
		t.Fatalf("portFrom could not take port %d after the holder process %s: %v", port, how, takeErr)
	}
	if got != port {
		t.Fatalf("portFrom returned %d, want port %d after the holder process %s", got, port, how)
	}
}

// TestPortSkipsPortWithOccupiedUDP checks that port selection skips a port
// whose UDP port on 127.0.0.1 another socket holds.
func TestPortSkipsPortWithOccupiedUDP(t *testing.T) {
	expected := testExpectedPortSpans(t)
	hold, index, port := holdUDPOfFreePort(t, expected)
	if hold == nil {
		t.Fatal("could not find a free port in the allowed range")
	}
	t.Cleanup(func() { _ = hold.Close() })

	got := portFrom(t, expected, index)
	if got == port {
		t.Fatalf("port selection returned port %d whose UDP port another socket holds", port)
	}
	if !testPortInSpans(expected, got) {
		t.Fatalf("port selection returned %d, want within documented spans %v", got, expected)
	}
}

func holdUDPOfFreePort(t testing.TB, spans []portSpan) (*net.UDPConn, int, int) {
	t.Helper()
	for index, candidate := range portTestCandidates(spans) {
		hold, err := portTestBindUDP(candidate)
		if err != nil {
			if !errors.Is(err, syscall.EADDRINUSE) {
				t.Fatalf("binding UDP port %d: %v", candidate, err)
			}
			continue
		}
		ln, listenErr := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(candidate)))
		if listenErr != nil {
			_ = hold.Close()
			continue
		}
		if closeErr := ln.Close(); closeErr != nil {
			_ = hold.Close()
			continue
		}
		return hold, index, candidate
	}
	return nil, -1, 0
}

// portTestCandidates yields every port in spans with its index in the order
// portFrom walks them from start 0.
func portTestCandidates(spans []portSpan) iter.Seq2[int, int] {
	return func(yield func(int, int) bool) {
		index := 0
		for _, span := range spans {
			for candidate := span.min; candidate <= span.max; candidate++ {
				if !yield(index, candidate) {
					return
				}
				index++
			}
		}
	}
}

func portTestBindUDP(port int) (*net.UDPConn, error) {
	return net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
}

// portTestUDPHeld returns nil when binding the UDP port on 127.0.0.1 fails
// because another socket holds it.
func portTestUDPHeld(port int) error {
	conn, err := portTestBindUDP(port)
	if err == nil {
		if closeErr := conn.Close(); closeErr != nil {
			return fmt.Errorf("closing UDP port %d on 127.0.0.1: %w", port, closeErr)
		}
		return fmt.Errorf("UDP port %d on 127.0.0.1 could be bound", port)
	}
	if !errors.Is(err, syscall.EADDRINUSE) {
		return fmt.Errorf("binding UDP port %d on 127.0.0.1: %w, want EADDRINUSE", port, err)
	}
	return nil
}

// portTestTakeOnly runs portFrom over the single port and returns the port it
// reserved for t, or the failure it reported instead of failing t.
func portTestTakeOnly(t testing.TB, port int) (int, error) {
	tb := &portTestTB{TB: t}
	var got int
	done := make(chan struct{})
	go func() {
		defer close(done)
		got = portFrom(tb, []portSpan{{min: port, max: port}}, 0)
	}()
	<-done
	if err := tb.errValue(); err != nil {
		return 0, err
	}
	return got, nil
}

func checkPortsHeldByParent(t *testing.T) {
	t.Helper()
	var taken []int
	var notHeld []error
	for _, text := range strings.Split(os.Getenv(portTestHeldPortsEnv), ",") {
		port, err := strconv.Atoi(text)
		if err != nil {
			t.Fatalf("invalid held port %q: %v", text, err)
		}
		if _, takeErr := portTestTakeOnly(t, port); takeErr == nil {
			taken = append(taken, port)
		}
		if heldErr := portTestUDPHeld(port); heldErr != nil {
			notHeld = append(notHeld, heldErr)
		}
	}
	if len(taken) > 0 {
		t.Errorf("portFrom took ports held by the parent process: %v", taken)
	}
	if len(notHeld) > 0 {
		t.Errorf("ports held by the parent process are not held here:\n%v", errors.Join(notHeld...))
	}
}

type portTestChildDirs struct {
	tmp   string
	goTmp string
	home  string
	work  string
}

func newPortTestChildDirs(t *testing.T) portTestChildDirs {
	t.Helper()
	root := t.TempDir()
	dirs := portTestChildDirs{
		tmp:   filepath.Join(root, "tmp"),
		goTmp: filepath.Join(root, "gotmp"),
		home:  filepath.Join(root, "home"),
		work:  filepath.Join(root, "work"),
	}
	for _, dir := range dirs.all() {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatalf("creating %s: %v", dir, err)
		}
	}
	return dirs
}

func (d portTestChildDirs) all() []string {
	return []string{d.tmp, d.goTmp, d.home, d.work}
}

// runPortTestHelper re-executes the test binary for pattern with dirs as its
// TMPDIR, GOTMPDIR, HOME and working directory and returns its combined output.
func runPortTestHelper(t *testing.T, pattern string, dirs portTestChildDirs, env ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), portTestHelperTimeout)
	defer cancel()
	env = append([]string{"TMPDIR=" + dirs.tmp, "GOTMPDIR=" + dirs.goTmp, "HOME=" + dirs.home}, env...)
	cmd, err := portTestHelperCommand(ctx, pattern, env...)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Dir = dirs.work
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("helper %s timed out after %s:\n%s", pattern, portTestHelperTimeout, out)
	}
	return string(out), err
}

func portTestHelperCommand(ctx context.Context, pattern string, env ...string) (*exec.Cmd, error) {
	executable, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("locating the test binary: %w", err)
	}
	cmd := exec.CommandContext(ctx, executable, "-test.run="+pattern, "-test.count=1")
	cmd.Env = os.Environ()
	for _, entry := range append([]string{"GORACE=atexit_sleep_ms=0"}, env...) {
		key, value, _ := strings.Cut(entry, "=")
		cmd.Env = portTestEnvWith(cmd.Env, key, value)
	}
	return cmd, nil
}
