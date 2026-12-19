package l3

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	cleanupProbeEnv              = "DEVFLOW_L3_CLEANUP_PROBE"
	cleanupProbeCase             = "DEVFLOW_L3_CLEANUP_PROBE_CASE"
	cleanupProbeErrorPrefix      = "cleanup probe: "
	cleanupListenerCloseTimeout  = 200 * time.Millisecond
	cleanupListenerRetryInterval = 10 * time.Millisecond
)

func cleanupProbeError(t testing.TB, format string, args ...any) {
	t.Helper()
	t.Errorf(cleanupProbeErrorPrefix+format, args...)
}

// TestCleanupFailurePaths checks that cleanup still releases in-process services and prints process stderr and log tail when a later cleanup fails.
func TestCleanupFailurePaths(t *testing.T) {
	t.Parallel()

	t.Run("process logs on later cleanup failure", func(t *testing.T) {
		out := runCleanupFailureProbe(t, "process")
		for _, want := range []string{
			"probe late cleanup failure",
			`config: sensitive item "db.sqlite.dsn" takes its value from the primary config source`,
			`"msg":"an HTTP listener is listening"`,
		} {
			if !strings.Contains(out, want) {
				t.Errorf("cleanup failure output does not contain %q:\n%s", want, out)
			}
		}
	})

	t.Run("upgrade instance stops on failure", func(t *testing.T) {
		out := runCleanupFailureProbe(t, "upgrade")
		for _, problem := range upgradeCleanupProbeOutputProblems(out) {
			t.Errorf("cleanup probe output rejected: %s:\n%s", problem, out)
		}
	})
}

// TestUpgradeInstanceCleanupProbeWithCompetingListener checks that the
// in-process upgrade instance starts when a competing listener holds the
// fixture address.
func TestUpgradeInstanceCleanupProbeWithCompetingListener(t *testing.T) {
	t.Parallel()

	out := runCleanupFailureProbeWithEnv(t, "upgrade", competingFixturePortEnv+"=1")
	text := out
	for _, want := range []string{"competing listener occupied"} {
		if !strings.Contains(text, want) {
			t.Fatalf("upgrade cleanup probe output does not contain %q:\n%s", want, text)
		}
	}
	for _, problem := range upgradeCleanupProbeOutputProblems(text) {
		t.Errorf("upgrade cleanup probe output rejected: %s:\n%s", problem, text)
	}
}

func upgradeCleanupProbeOutputProblems(out string) []string {
	var problems []string
	if !strings.Contains(out, "probe upgrade forced failure") {
		problems = append(problems, "missing forced failure message")
	}
	if strings.Contains(out, cleanupProbeErrorPrefix) {
		problems = append(problems, "reported a probe error")
	}
	for _, unwanted := range []string{
		"starting in-process probe instance",
		"probe recorded no listener address",
		"probe found no listening socket",
		"listener still open after instance cleanup",
		"in-process service log missing close record after cleanup",
	} {
		if strings.Contains(out, unwanted) {
			problems = append(problems, unwanted)
		}
	}
	return problems
}

func runCleanupFailureProbe(t *testing.T, probeCase string) string {
	t.Helper()
	return runCleanupFailureProbeWithEnv(t, probeCase)
}

func runCleanupFailureProbeWithEnv(t *testing.T, probeCase string, extraEnv ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	env := append([]string{
		cleanupProbeEnv + "=1",
		cleanupProbeCase + "=" + probeCase,
		reuseTestBinaryEnv + "=" + testDevflowBinary,
	}, extraEnv...)
	out, err := runL3ChildTestCommand(ctx, "^TestCleanupFailureProbe$", []string{"-test.count=1"}, env)
	if ctx.Err() != nil {
		t.Fatalf("cleanup probe %s timed out after %s:\n%s", probeCase, time.Minute, out)
	}
	if err == nil {
		t.Fatalf("cleanup probe %s passed, want forced failure:\n%s", probeCase, out)
	}
	return string(out)
}

func cleanupListenerInodes(address string) (map[string]struct{}, error) {
	host, portText, err := net.SplitHostPort(address)
	if err != nil {
		return nil, fmt.Errorf("listen address %q: %w", address, err)
	}
	ip := net.ParseIP(host).To4()
	if ip == nil {
		return nil, fmt.Errorf("listen address %q is not IPv4", address)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		return nil, fmt.Errorf("listen port in %q: %w", address, err)
	}
	var encoded [4]byte
	binary.NativeEndian.PutUint32(encoded[:], binary.BigEndian.Uint32(ip))
	local := fmt.Sprintf("%02X%02X%02X%02X:%04X", encoded[0], encoded[1], encoded[2], encoded[3], port)
	data, err := os.ReadFile("/proc/net/tcp")
	if err != nil {
		return nil, fmt.Errorf("read /proc/net/tcp: %w", err)
	}
	inodes := make(map[string]struct{})
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 10 || fields[1] != local || fields[3] != "0A" {
			continue
		}
		inodes[fields[9]] = struct{}{}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan /proc/net/tcp: %w", err)
	}
	return inodes, nil
}

type cleanupListenerProbe struct {
	address    string
	linux      bool
	inodes     map[string]struct{}
	captured   bool
	readInodes func(address string) (map[string]struct{}, error)
}

func (p *cleanupListenerProbe) readListenerInodes() (map[string]struct{}, error) {
	if p.readInodes != nil {
		return p.readInodes(p.address)
	}
	return cleanupListenerInodes(p.address)
}

func captureCleanupListener(t testing.TB, address string) *cleanupListenerProbe {
	t.Helper()
	return captureCleanupListenerForPlatform(t, address, runtime.GOOS == "linux")
}

func captureCleanupListenerForPlatform(t testing.TB, address string, linux bool) *cleanupListenerProbe {
	t.Helper()
	probe := &cleanupListenerProbe{address: address, linux: linux}
	if linux {
		inodes, err := cleanupListenerInodes(address)
		if err != nil {
			cleanupProbeError(t, "could not inspect listening sockets for %s: %v", address, err)
			return probe
		}
		probe.inodes = inodes
		probe.captured = true
		if len(inodes) == 0 {
			cleanupProbeError(t, "probe found no listening socket for %s", address)
		}
		return probe
	}
	conn, err := net.DialTimeout("tcp", address, time.Second)
	if err != nil {
		cleanupProbeError(t, "could not connect to listening service at %s: %v", address, err)
		return probe
	}
	_ = conn.Close()
	probe.captured = true
	return probe
}

func (p *cleanupListenerProbe) checkClosed(t testing.TB) {
	t.Helper()
	if p == nil || !p.captured {
		cleanupProbeError(t, "probe found no listening socket for the service address")
		return
	}
	if p.linux {
		if len(p.inodes) == 0 {
			cleanupProbeError(t, "probe found no listening socket for %s", p.address)
			return
		}
		deadline := time.Now().Add(cleanupListenerCloseTimeout)
		for {
			current, err := p.readListenerInodes()
			if err != nil {
				cleanupProbeError(t, "could not re-inspect listening sockets for %s: %v", p.address, err)
				return
			}
			stillOpen := false
			for inode := range p.inodes {
				if _, still := current[inode]; still {
					stillOpen = true
					break
				}
			}
			if !stillOpen {
				return
			}
			if !time.Now().Before(deadline) {
				cleanupProbeError(t, "listener still open after instance cleanup")
				return
			}
			time.Sleep(cleanupListenerRetryInterval)
		}
	}
	deadline := time.Now().Add(cleanupListenerCloseTimeout)
	for {
		ln, err := net.Listen("tcp", p.address)
		if err == nil {
			_ = ln.Close()
			return
		}
		if !errors.Is(err, syscall.EADDRINUSE) {
			cleanupProbeError(t, "checking listener %s after cleanup: %v", p.address, err)
			return
		}
		if !time.Now().Before(deadline) {
			cleanupProbeError(t, "listener still open after instance cleanup")
			return
		}
		time.Sleep(cleanupListenerRetryInterval)
	}
}

// TestCleanupProbeOutputRejectsProbeErrors checks that probe errors in the upgrade cleanup output are reported.
func TestCleanupProbeOutputRejectsProbeErrors(t *testing.T) {
	t.Parallel()

	baseline := "=== RUN TestCleanupFailureProbe\n    cleanup_test.go:1: probe upgrade forced failure\n--- FAIL: TestCleanupFailureProbe\n"
	if problems := upgradeCleanupProbeOutputProblems(baseline); len(problems) != 0 {
		t.Fatalf("baseline output reported problems: %v", problems)
	}
	for _, tc := range []struct {
		name string
		line string
	}{
		{name: "missing address", line: "probe recorded no listener address"},
		{name: "empty inode set", line: "probe found no listening socket for 127.0.0.1:12345"},
		{name: "listener still open", line: "listener still open after instance cleanup"},
		{name: "missing close record", line: "in-process service log missing close record after cleanup: <nil>"},
		{name: "start failure", line: "starting in-process probe instance: listen tcp: address already in use"},
		{name: "prefixed error", line: cleanupProbeErrorPrefix + "any probe failure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if problems := upgradeCleanupProbeOutputProblems(baseline + tc.line + "\n"); len(problems) == 0 {
				t.Fatalf("output containing %q was accepted", tc.line)
			}
		})
	}
}

// TestCleanupListenerProbeRejectsEmptyInodeSet checks that an empty inode set fails instead of skipping the closed check.
func TestCleanupListenerProbeRejectsEmptyInodeSet(t *testing.T) {
	t.Parallel()

	rec := newL3TB(t)
	probe := &cleanupListenerProbe{
		address:  "127.0.0.1:12345",
		linux:    true,
		captured: true,
		inodes:   map[string]struct{}{},
	}
	probe.checkClosed(rec)
	if !rec.didFail() {
		t.Fatalf("empty inode set probe passed without an error")
	}
}

// TestCleanupListenerProbeLinuxRetriesUntilClosed checks that the Linux probe retries a listener inode that disappears after the first read.
func TestCleanupListenerProbeLinuxRetriesUntilClosed(t *testing.T) {
	t.Parallel()

	rec := newL3TB(t)
	reads := 0
	probe := &cleanupListenerProbe{
		address:  "127.0.0.1:12345",
		linux:    true,
		captured: true,
		inodes:   map[string]struct{}{"111": {}},
		readInodes: func(string) (map[string]struct{}, error) {
			reads++
			if reads == 1 {
				return map[string]struct{}{"111": {}}, nil
			}
			return map[string]struct{}{}, nil
		},
	}
	probe.checkClosed(rec)
	if rec.didFail() {
		t.Fatalf("Linux probe rejected a listener that disappeared on retry: %v", rec.failureMessages())
	}
	if reads < 2 {
		t.Fatalf("Linux probe read inodes %d times, want at least 2", reads)
	}
}

// TestCleanupListenerProbeLinuxRejectsInodeReadError checks that the Linux probe fails the closed check when re-inspecting listening sockets errors.
func TestCleanupListenerProbeLinuxRejectsInodeReadError(t *testing.T) {
	t.Parallel()

	rec := newL3TB(t)
	reads := 0
	probe := &cleanupListenerProbe{
		address:  "127.0.0.1:12345",
		linux:    true,
		captured: true,
		inodes:   map[string]struct{}{"111": {}},
		readInodes: func(string) (map[string]struct{}, error) {
			reads++
			return nil, errors.New("proc read failed")
		},
	}
	probe.checkClosed(rec)
	if !rec.didFail() {
		t.Fatalf("Linux probe passed although re-inspecting listening sockets failed")
	}
	if reads != 1 {
		t.Fatalf("Linux probe read inodes %d times after a read error, want 1", reads)
	}
}

// TestCleanupListenerProbeLinuxCheckDetectsOpenListener checks the Linux inode probe finds a real listener and detects it staying open.
func TestCleanupListenerProbeLinuxCheckDetectsOpenListener(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("Linux inode probe runs only on Linux")
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	address := ln.Addr().String()
	probe := captureCleanupListenerForPlatform(t, address, true)
	if probe == nil || !probe.captured || len(probe.inodes) == 0 {
		t.Fatalf("Linux probe found no inode for the open listener at %s", address)
	}
	open := newL3TB(t)
	probe.checkClosed(open)
	if !open.didFail() {
		t.Fatalf("Linux probe did not detect the open listener at %s", address)
	}
	if err := ln.Close(); err != nil {
		t.Fatalf("close listener: %v", err)
	}
	closed := newL3TB(t)
	probe.checkClosed(closed)
	if closed.didFail() {
		t.Fatalf("Linux probe rejected the closed listener at %s: %v", address, closed.failureMessages())
	}
}

// TestCleanupListenerProbePortableCheck checks the non-Linux listener closed check against an open and closed listener.
func TestCleanupListenerProbePortableCheck(t *testing.T) {
	t.Parallel()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	address := ln.Addr().String()
	probe := captureCleanupListenerForPlatform(t, address, false)
	if probe == nil || !probe.captured {
		t.Fatalf("portable probe did not capture the open listener at %s", address)
	}
	closed := newL3TB(t)
	probe.checkClosed(closed)
	if !closed.didFail() {
		t.Fatalf("portable probe accepted an open listener at %s", address)
	}
	if err := ln.Close(); err != nil {
		t.Fatalf("close listener: %v", err)
	}
	reopened := newL3TB(t)
	probe.checkClosed(reopened)
	if reopened.didFail() {
		t.Fatalf("portable probe rejected the closed listener at %s: %v", address, reopened.failureMessages())
	}
}

// TestCleanupFailureProbe runs the forced-failure cleanup scenario selected by the environment.
func TestCleanupFailureProbe(t *testing.T) {
	if os.Getenv(cleanupProbeEnv) != "1" {
		t.Skip("helper test runs only from TestCleanupFailurePaths")
	}
	switch os.Getenv(cleanupProbeCase) {
	case "process":
		f := newProcessFixture(t)
		t.Cleanup(func() {
			t.Error("probe late cleanup failure")
		})
		_ = f.startServeReady(t)
	case "upgrade":
		f := newProcessFixture(t)
		var address string
		var probe *cleanupListenerProbe
		t.Cleanup(func() {
			if address == "" || probe == nil {
				cleanupProbeError(t, "probe recorded no listener address")
				return
			}
			probe.checkClosed(t)
			logData, readErr := os.ReadFile(f.logPath)
			if readErr != nil || !strings.Contains(string(logData), `"msg":"close"`) {
				cleanupProbeError(t, "in-process service log missing close record after cleanup: %v", readErr)
			}
		})
		files := map[string]string{"0001_first.sql": "CREATE TABLE cleanup_probe (id INTEGER PRIMARY KEY);"}
		inst, err := startUpgradeInstance(t, f, files)
		if err != nil {
			t.Fatalf("starting in-process probe instance: %v", err)
		}
		address = inst.Addr()
		probe = captureCleanupListener(t, address)
		t.Fatal("probe upgrade forced failure")
	default:
		t.Fatalf("unknown cleanup probe case %q", os.Getenv(cleanupProbeCase))
	}
}
