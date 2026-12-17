package testkit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const (
	portTestCount           = 64
	portTestTMPDIRCount     = 32
	portTestHelperEnv       = "DEVFLOW_TESTKIT_PORT_HELPER"
	portTestOutputEnv       = "DEVFLOW_TESTKIT_PORT_OUTPUT"
	portTestHeldPortEnv     = "DEVFLOW_TESTKIT_PORT_HELD_PORT"
	portTestTMPDIRHelperEnv = "DEVFLOW_TESTKIT_PORT_TMPDIR_HELPER"
	portTestTMPDIROutputEnv = "DEVFLOW_TESTKIT_PORT_TMPDIR_OUTPUT"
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

// TestPortCrossProcessUniqueness checks that ports taken by another process
// re-executing this test binary do not overlap ports held by this process.
func TestPortCrossProcessUniqueness(t *testing.T) {
	if os.Getenv(portTestHelperEnv) == "1" {
		if held := os.Getenv(portTestHeldPortEnv); held != "" {
			heldPort, err := strconv.Atoi(held)
			if err != nil {
				t.Fatalf("invalid held port %q: %v", held, err)
			}
			dir, err := portLockDir()
			if err != nil {
				t.Fatalf("portLockDir: %v", err)
			}
			if reserved, ok := reservePort(t, dir, heldPort, defaultPortListener); ok {
				t.Fatalf("helper reserved port %d held by parent process", reserved)
			}
		}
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

	output := filepath.Join(t.TempDir(), "child-ports.json")
	cmd := exec.Command(os.Args[0], "-test.run=^TestPortCrossProcessUniqueness$")
	cmd.Env = append(os.Environ(),
		"GORACE=atexit_sleep_ms=0",
		portTestHelperEnv+"=1",
		portTestOutputEnv+"="+output,
		portTestHeldPortEnv+"="+strconv.Itoa(parent[0]),
	)
	var logs bytes.Buffer
	cmd.Stdout = &logs
	cmd.Stderr = &logs
	if err := cmd.Run(); err != nil {
		t.Fatalf("port helper process failed: %v\n%s", err, logs.String())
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

// TestPortLockDirIndependentOfTMPDIR checks that the lock directory does not
// depend on TMPDIR: two processes with different TMPDIR values share locks and
// never receive the same port.
func TestPortLockDirIndependentOfTMPDIR(t *testing.T) {
	if os.Getenv(portTestTMPDIRHelperEnv) == "1" {
		if held := os.Getenv(portTestHeldPortEnv); held != "" {
			heldPort, err := strconv.Atoi(held)
			if err != nil {
				t.Fatalf("invalid held port %q: %v", held, err)
			}
			dir, err := portLockDir()
			if err != nil {
				t.Fatalf("portLockDir: %v", err)
			}
			if reserved, ok := reservePort(t, dir, heldPort, defaultPortListener); ok {
				t.Fatalf("helper reserved port %d held by parent process", reserved)
			}
		}
		ports := make([]int, portTestTMPDIRCount)
		for i := range ports {
			ports[i] = Port(t)
		}
		checkPortSet(t, ports)
		output := os.Getenv(portTestTMPDIROutputEnv)
		if output == "" {
			t.Fatal("missing TMPDIR helper output path")
		}
		data, err := json.Marshal(ports)
		if err != nil {
			t.Fatalf("encode TMPDIR helper ports: %v", err)
		}
		if err := os.WriteFile(output, data, 0o600); err != nil {
			t.Fatalf("write TMPDIR helper ports: %v", err)
		}
		return
	}

	parentTmp := t.TempDir()
	childTmp := t.TempDir()
	t.Setenv("TMPDIR", parentTmp)
	parent := make([]int, portTestTMPDIRCount)
	for i := range parent {
		parent[i] = Port(t)
	}
	checkPortSet(t, parent)

	parentDir, err := portLockDir()
	if err != nil {
		t.Fatalf("portLockDir with parent TMPDIR: %v", err)
	}
	t.Setenv("TMPDIR", childTmp)
	childDir, err := portLockDir()
	if err != nil {
		t.Fatalf("portLockDir with child TMPDIR: %v", err)
	}
	if parentDir != childDir {
		t.Errorf("portLockDir changed with TMPDIR: %q with %q, %q with %q", parentDir, parentTmp, childDir, childTmp)
	}
	t.Setenv("TMPDIR", parentTmp)

	output := filepath.Join(parentTmp, "tmpdir-ports.json")
	cmd := exec.Command(os.Args[0], "-test.run=^TestPortLockDirIndependentOfTMPDIR$")
	env := os.Environ()
	env = portTestEnvWith(env, "TMPDIR", childTmp)
	env = portTestEnvWith(env, portTestTMPDIRHelperEnv, "1")
	env = portTestEnvWith(env, portTestTMPDIROutputEnv, output)
	env = portTestEnvWith(env, portTestHeldPortEnv, strconv.Itoa(parent[0]))
	cmd.Env = env
	var logs bytes.Buffer
	cmd.Stdout = &logs
	cmd.Stderr = &logs
	if runErr := cmd.Run(); runErr != nil {
		t.Fatalf("TMPDIR helper process failed: %v\n%s", runErr, logs.String())
	}
	data, err := os.ReadFile(output)
	if err != nil {
		t.Fatalf("read TMPDIR helper ports: %v", err)
	}
	var child []int
	if err := json.Unmarshal(data, &child); err != nil {
		t.Fatalf("decode TMPDIR helper ports: %v", err)
	}
	if len(child) != portTestTMPDIRCount {
		t.Fatalf("TMPDIR helper returned %d ports, want %d", len(child), portTestTMPDIRCount)
	}
	checkPortSet(t, child)
	held := make(map[int]struct{}, len(parent))
	for _, port := range parent {
		held[port] = struct{}{}
	}
	overlaps := 0
	for _, port := range child {
		if _, ok := held[port]; ok {
			overlaps++
		}
	}
	if overlaps != 0 {
		t.Errorf("%d ports were returned to both processes despite their different TMPDIR", overlaps)
	}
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
}

func occupyUnlockedPort(
	t testing.TB,
	spans []portSpan,
	listen func(candidate int) (net.Listener, error),
) (net.Listener, int, int) {
	t.Helper()
	dir, err := portLockDir()
	if err != nil {
		t.Fatalf("portLockDir: %v", err)
	}
	index := 0
	for _, span := range spans {
		for candidate := span.min; candidate <= span.max; candidate++ {
			current := index
			index++
			path := filepath.Join(dir, strconv.Itoa(candidate))
			//nolint:gosec // G304: the lock file path is built from the port lock directory and a port number.
			f, openErr := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
			if openErr != nil {
				t.Fatalf("open port lock %s: %v", path, openErr)
			}
			locked, lockErr := lockPortFile(f)
			if lockErr != nil {
				_ = f.Close()
				t.Fatalf("probe lock %s: %v", path, lockErr)
			}
			if !locked {
				_ = f.Close()
				continue
			}
			ln, listenErr := listen(candidate)
			_ = f.Close()
			if listenErr != nil {
				continue
			}
			return ln, current, candidate
		}
	}
	return nil, -1, 0
}

type portTestStubListener struct{}

func (portTestStubListener) Accept() (net.Conn, error) { return nil, net.ErrClosed }
func (portTestStubListener) Close() error              { return nil }
func (portTestStubListener) Addr() net.Addr            { return &net.TCPAddr{} }

// TestPortSkipsOccupiedPortDoesNotProbeLockedPort checks that reservePort takes
// a candidate's lock before probing it with a listener.
func TestPortSkipsOccupiedPortDoesNotProbeLockedPort(t *testing.T) {
	expected := testExpectedPortSpans(t)
	dir, err := portLockDir()
	if err != nil {
		t.Fatalf("portLockDir: %v", err)
	}
	var lockedPort int
	var lockFile *os.File
search:
	for _, span := range expected {
		for candidate := span.min; candidate <= span.max; candidate++ {
			path := filepath.Join(dir, strconv.Itoa(candidate))
			//nolint:gosec // G304: the lock file path is built from the port lock directory and a port number.
			f, openErr := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
			if openErr != nil {
				t.Fatalf("open port lock %s: %v", path, openErr)
			}
			locked, lockErr := lockPortFile(f)
			if lockErr != nil {
				_ = f.Close()
				t.Fatalf("probe lock %s: %v", path, lockErr)
			}
			if locked {
				lockedPort = candidate
				lockFile = f
				break search
			}
			_ = f.Close()
		}
	}
	if lockFile == nil {
		t.Fatal("could not lock a port in the allowed range")
	}
	t.Cleanup(func() { _ = lockFile.Close() })

	probedLocked := false
	if _, ok := reservePort(t, dir, lockedPort, func(int) (net.Listener, error) {
		probedLocked = true
		return portTestStubListener{}, nil
	}); ok {
		t.Fatalf("reservePort reserved locked port %d", lockedPort)
	}
	if probedLocked {
		t.Fatalf("reservePort probed locked port %d before acquiring its lock", lockedPort)
	}

	for _, span := range expected {
		for candidate := span.min; candidate <= span.max; candidate++ {
			if candidate == lockedPort {
				continue
			}
			probeCalled := false
			lockHeld := false
			reserved, ok := reservePort(t, dir, candidate, func(port int) (net.Listener, error) {
				probeCalled = true
				path := filepath.Join(dir, strconv.Itoa(port))
				//nolint:gosec // G304: the lock file path is built from the port lock directory and a port number.
				f, openErr := os.OpenFile(path, os.O_RDWR, 0)
				if openErr != nil {
					t.Fatalf("open held port lock %s: %v", path, openErr)
					return nil, openErr
				}
				defer func() { _ = f.Close() }()
				held, lockErr := lockPortFile(f)
				if lockErr != nil {
					t.Fatalf("probe held port lock %s: %v", path, lockErr)
					return nil, lockErr
				}
				lockHeld = !held
				return portTestStubListener{}, nil
			})
			if !ok {
				continue
			}
			if reserved != candidate || !probeCalled {
				t.Fatalf("reservePort(%d) = %d, probe called %v; want reserved candidate after probe", candidate, reserved, probeCalled)
			}
			if !lockHeld {
				t.Fatalf("reservePort probed port %d without holding its lock", candidate)
			}
			return
		}
	}
	t.Fatalf("could not reserve an unlocked port in %s", formatPortSpans(expected))
}

// TestPortLockReleasedAfterTest checks that a port's lock file can be locked
// again once the test that reserved the port has finished.
func TestPortLockReleasedAfterTest(t *testing.T) {
	var port int
	t.Run("reserve", func(t *testing.T) {
		port = Port(t)
	})
	if port == 0 {
		t.Fatal("no port was reserved")
	}
	dir, err := portLockDir()
	if err != nil {
		t.Fatalf("portLockDir: %v", err)
	}
	path := filepath.Join(dir, strconv.Itoa(port))
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("open port lock %s: %v", path, err)
	}
	defer f.Close()
	locked, err := lockPortFile(f)
	if err != nil {
		t.Fatalf("acquire port lock after test: %v", err)
	}
	if !locked {
		t.Fatalf("port %d lock file is still held after the reserving test ended", port)
	}
}

// TestPortLockFileHeld checks that the lock file for a returned port stays
// locked until the test finishes.
func TestPortLockFileHeld(t *testing.T) {
	t.Parallel()
	port := Port(t)
	dir, err := portLockDir()
	if err != nil {
		t.Fatalf("portLockDir: %v", err)
	}
	path := filepath.Join(dir, strconv.Itoa(port))
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("open port lock %s: %v", path, err)
	}
	defer f.Close()
	if locked, err := lockPortFile(f); err != nil {
		t.Fatalf("probe port lock: %v", err)
	} else if locked {
		t.Fatalf("port %d lock file is not held until test cleanup", port)
	}
}
