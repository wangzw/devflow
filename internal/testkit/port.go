package testkit

import (
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
)

const (
	portMin                 = 10000
	portPreferredMax        = 19999
	portAbsoluteMin         = 1024
	portMax                 = 65535
	portPoolMin             = 4096
	defaultServicePort      = 40700
	fallbackPortMin         = 20000
	fallbackPortMax         = 32000
	ephemeralRangePath      = "/proc/sys/net/ipv4/ip_local_port_range"
	competingPortHookEnv    = "DEVFLOW_TESTKIT_COMPETING_PORT_HOOK"
	competingPortHookSpares = 5
)

var competingPortHookUsed atomic.Bool

type portSpan struct {
	min int
	max int
}

func (s portSpan) count() int { return s.max - s.min + 1 }

// Port returns a free local TCP port outside the OS automatic ephemeral port
// range that no other call to Port in this or another process in the same
// network namespace can receive until t finishes. It prefers 10000..19999; when
// that range overlaps the OS range it takes ports from outside the OS range
// within 10000..65535, widening to 1024..65535 when fewer than 4096 ports
// remain. When the OS range cannot be read it chooses from 20000..32000. It
// always excludes the default service port 40700. It holds the port by binding
// the UDP port with the same number on 127.0.0.1 until t finishes, writing no
// file, and probes the TCP port by listening on 127.0.0.1 once. It fails t when
// binding the UDP port fails for a reason other than the port being in use.
func Port(t testing.TB) int {
	t.Helper()
	spans := currentPortSpans(t)
	start, err := randomPortStart(totalSpanPorts(spans))
	if err != nil {
		t.Fatalf("testkit: choosing a random port: %v", err)
		return 0
	}
	port := portFrom(t, spans, start)
	if os.Getenv(competingPortHookEnv) == "1" && competingPortHookUsed.CompareAndSwap(false, true) {
		return holdCompetingPort(t, spans, port)
	}
	return port
}

// holdCompetingPort binds the selected port when the regression hook asks Port
// to return a candidate that a competing listener already holds.
func holdCompetingPort(t testing.TB, spans []portSpan, port int) int {
	t.Helper()
	for attempt := 1; attempt <= competingPortHookSpares; attempt++ {
		address := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
		holder, err := net.Listen("tcp", address)
		if err == nil {
			t.Logf("competing port hook occupied %s", address)
			t.Cleanup(func() { _ = holder.Close() })
			return port
		}
		if !errors.Is(err, syscall.EADDRINUSE) {
			t.Fatalf("competing port hook on %s: %v", address, err)
			return 0
		}
		if attempt == competingPortHookSpares {
			t.Fatalf("competing port hook could not occupy a free port after %d attempts (last %s: %v)",
				competingPortHookSpares, address, err)
			return 0
		}
		t.Logf("competing port hook candidate %s is already in use (attempt %d/%d); trying another port",
			address, attempt, competingPortHookSpares)
		start, startErr := randomPortStart(totalSpanPorts(spans))
		if startErr != nil {
			t.Fatalf("testkit: choosing a random port: %v", startErr)
			return 0
		}
		port = portFrom(t, spans, start)
	}
	return 0
}

func currentPortSpans(t testing.TB) []portSpan {
	t.Helper()
	low, high, ok := readEphemeralPortRange()
	spans := buildPortSpans(low, high, ok)
	if len(spans) == 0 {
		if ok {
			t.Fatalf("testkit: no port outside ephemeral range %d..%d", low, high)
		}
		t.Fatalf("testkit: no port available")
	}
	return spans
}

func readEphemeralPortRange() (int, int, bool) {
	//nolint:gosec // G304: the path is the fixed kernel file reporting the local port range.
	data, err := os.ReadFile(ephemeralRangePath)
	if err != nil {
		return 0, 0, false
	}
	return parseEphemeralPortRange(string(data))
}

func parseEphemeralPortRange(text string) (int, int, bool) {
	fields := strings.Fields(text)
	if len(fields) != 2 {
		return 0, 0, false
	}
	low, lowErr := strconv.Atoi(fields[0])
	high, highErr := strconv.Atoi(fields[1])
	if lowErr != nil || highErr != nil || low < 1 || high > portMax || low > high {
		return 0, 0, false
	}
	return low, high, true
}

func buildPortSpans(low, high int, haveRange bool) []portSpan {
	if !haveRange {
		return excludeSpanPort([]portSpan{{min: fallbackPortMin, max: fallbackPortMax}}, defaultServicePort)
	}
	preferred := outsideEphemeralSpans(portMin, portPreferredMax, low, high)
	if len(preferred) == 1 && preferred[0].min == portMin && preferred[0].max == portPreferredMax {
		return excludeSpanPort(preferred, defaultServicePort)
	}
	spans := outsideEphemeralSpans(portMin, portMax, low, high)
	if totalSpanPorts(spans) < portPoolMin {
		spans = outsideEphemeralSpans(portAbsoluteMin, portMax, low, high)
	}
	return excludeSpanPort(spans, defaultServicePort)
}

func outsideEphemeralSpans(minPort, maxPort, low, high int) []portSpan {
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

func excludeSpanPort(spans []portSpan, port int) []portSpan {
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

func totalSpanPorts(spans []portSpan) int {
	total := 0
	for _, span := range spans {
		total += span.count()
	}
	return total
}

func portAt(spans []portSpan, index int) int {
	for _, span := range spans {
		if index < span.count() {
			return span.min + index
		}
		index -= span.count()
	}
	return 0
}

func formatPortSpans(spans []portSpan) string {
	parts := make([]string, len(spans))
	for i, span := range spans {
		parts[i] = fmt.Sprintf("%d..%d", span.min, span.max)
	}
	return strings.Join(parts, ", ")
}

func portFrom(t testing.TB, spans []portSpan, start int) int {
	t.Helper()
	total := totalSpanPorts(spans)
	for offset := range total {
		port := portAt(spans, (start+offset)%total)
		if reserved, ok := reservePort(t, port, defaultPortListener); ok {
			return reserved
		}
	}
	t.Fatalf("testkit: no free port in %s", formatPortSpans(spans))
	return 0
}

type portListener func(port int) (net.Listener, error)

func defaultPortListener(port int) (net.Listener, error) {
	return net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
}

func randomPortStart(total int) (int, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(int64(total)))
	if err != nil {
		return 0, err
	}
	return int(n.Int64()), nil
}

func reservePort(t testing.TB, port int, listen portListener) (int, bool) {
	t.Helper()
	// Hold the UDP port before probing TCP, so a port another process holds is
	// never probed.
	address := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}
	hold, err := net.ListenUDP("udp4", address)
	if err != nil {
		if !errors.Is(err, syscall.EADDRINUSE) {
			t.Fatalf("testkit: holding port %d by binding UDP %s: %v", port, address, err)
		}
		return 0, false
	}
	ln, err := listen(port)
	if err != nil {
		_ = hold.Close()
		return 0, false
	}
	if err := ln.Close(); err != nil {
		_ = hold.Close()
		return 0, false
	}
	t.Cleanup(func() {
		_ = hold.Close()
	})
	return port, true
}
