package l3

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/sandbox"
)

const (
	processReadyTimeout       = 10 * time.Second
	processExitTimeout        = 10 * time.Second
	processCleanupTimeout     = 5 * time.Second
	processChildStatusTimeout = 20 * time.Second
	processProbeTimeout       = time.Second
	processPollInterval       = 20 * time.Millisecond
	processWaitDelay          = time.Second
	processRaceExitCode       = 66
	processGoraceOption       = "exitcode=66"
	processLogTailBytes       = 16 * 1024
	processLogTailLines       = 40
	processStartAttempts      = 5
)

const (
	competingFixturePortEnv = "DEVFLOW_L3_COMPETING_FIXTURE_PORT"
	competingClientEnv      = "DEVFLOW_L3_COMPETING_CLIENT_ADDRESS"
	childLeakProbeEnv       = "DEVFLOW_L3_CHILD_LEAK_PROBE"
	childLeakStatusEnv      = "DEVFLOW_L3_CHILD_LEAK_STATUS"
	childLeakFixtureEnv     = "DEVFLOW_L3_CHILD_LEAK_FIXTURE"
	childLeakAbortEnv       = "DEVFLOW_L3_CHILD_LEAK_ABORT"
	childLeakGateEnv        = "DEVFLOW_L3_CHILD_LEAK_GATE"
)

type processStartRetryMode int

const (
	processStartNoRetry processStartRetryMode = iota
	processStartRetryNewPort
	processStartRetrySameAddress
)

type processConfig struct {
	DataDir           string
	GitHubAPI         string
	Rules             string
	PollInterval      time.Duration
	ReconcileInterval time.Duration
	ReconcileGrace    time.Duration
	Retention         time.Duration
	Address           string
	WriteTimeout      time.Duration
	DrainTimeout      time.Duration
	LogLevel          string
	TrainEnabled      *bool
	ObserveEnabled    *bool
	ObserveMetrics    *bool
}

type processFixture struct {
	t            testing.TB
	dir          string
	dataDir      string
	configPath   string
	address      string
	port         int
	logPath      string
	config       processConfig
	github       *fakegithub.Server
	portReserved bool
	bound        bool
}

type processFixtureOption func(*processFixture)

func withFakeGitHub() processFixtureOption {
	return func(f *processFixture) {
		if f.github == nil {
			f.github = fakegithub.New(f.t, nil)
		}
		f.config.GitHubAPI = f.github.URL()
	}
}

func withRulesFile(path string) processFixtureOption {
	return func(f *processFixture) {
		f.config.Rules = path
	}
}

func withProcessConfig(edit func(*processConfig)) processFixtureOption {
	return func(f *processFixture) {
		edit(&f.config)
	}
}

func withProcessAddress(address string) processFixtureOption {
	return func(f *processFixture) {
		f.config.Address = address
	}
}

func withProcessTrainEnabled(enabled bool) processFixtureOption {
	return withProcessConfig(func(c *processConfig) {
		c.TrainEnabled = &enabled
	})
}

func withProcessObserveEnabled(enabled bool) processFixtureOption {
	return withProcessConfig(func(c *processConfig) {
		c.ObserveEnabled = &enabled
	})
}

func withProcessObserveMetrics(enabled bool) processFixtureOption {
	return withProcessConfig(func(c *processConfig) {
		c.ObserveMetrics = &enabled
	})
}

func newProcessFixture(t testing.TB, opts ...processFixtureOption) *processFixture {
	t.Helper()
	dir := t.TempDir()
	f := &processFixture{
		t:          t,
		dir:        dir,
		dataDir:    filepath.Join(dir, "data"),
		configPath: filepath.Join(dir, "config.yaml"),
	}
	f.config = processConfig{
		DataDir:           f.dataDir,
		GitHubAPI:         unreachableGitHubURL(t),
		Rules:             repositoryRulesPath(t),
		PollInterval:      time.Minute,
		ReconcileInterval: time.Minute,
		ReconcileGrace:    20 * time.Minute,
		Retention:         720 * time.Hour,
		WriteTimeout:      5 * time.Minute,
		DrainTimeout:      10 * time.Second,
		LogLevel:          "info",
	}
	for _, opt := range opts {
		opt(f)
	}
	if f.config.Address == "" {
		f.port = testkit.Port(t)
		f.config.Address = net.JoinHostPort("127.0.0.1", strconv.Itoa(f.port))
		f.portReserved = true
	}
	f.address = f.config.Address
	if f.port == 0 {
		_, portText, err := net.SplitHostPort(f.address)
		if err != nil {
			t.Fatalf("listen address %q: %v", f.address, err)
		}
		port, err := strconv.Atoi(portText)
		if err != nil {
			t.Fatalf("listen port in %q: %v", f.address, err)
		}
		f.port = port
	}
	f.dataDir = f.config.DataDir
	f.logPath = filepath.Join(f.dataDir, "logs", "devflow.log")
	f.writeConfig(t)
	competeForFixturePort(t, f)
	competeForClientAddress(t, f)
	return f
}

// competeForFixturePort occupies the fixture address after setup when a
// regression test requests a competing listener. A reserved testkit port taken
// meanwhile is replaced with another candidate; an explicit fixture address
// already in use is expected when the test holds the port it configures.
func competeForFixturePort(t testing.TB, f *processFixture) {
	t.Helper()
	if os.Getenv(competingFixturePortEnv) != "1" {
		return
	}
	for attempt := 1; attempt <= processStartAttempts; attempt++ {
		holder, err := net.Listen("tcp", f.address)
		if err == nil {
			t.Logf("competing listener occupied %s", f.address)
			t.Cleanup(func() { _ = holder.Close() })
			return
		}
		if !errors.Is(err, syscall.EADDRINUSE) {
			t.Fatalf("competing listener on %s: %v", f.address, err)
			return
		}
		if !f.portReserved {
			t.Logf("competing fixture listener found %s already in use", f.address)
			return
		}
		if attempt == processStartAttempts {
			t.Fatalf("competing fixture listener could not occupy a free port after %d attempts (last %s: %v)",
				processStartAttempts, f.address, err)
			return
		}
		t.Logf("competing fixture listener candidate %s is already in use (attempt %d/%d); trying another port",
			f.address, attempt, processStartAttempts)
		f.setAddress(t, net.JoinHostPort("127.0.0.1", strconv.Itoa(testkit.Port(t))))
	}
}

func competeForClientAddress(t testing.TB, f *processFixture) {
	t.Helper()
	if os.Getenv(competingClientEnv) != "1" {
		return
	}
	for attempt := 1; attempt <= processStartAttempts; attempt++ {
		holder, err := net.Listen("tcp", f.address)
		if err == nil {
			t.Logf("competing client listener occupied %s", f.address)
			go func() {
				for {
					conn, acceptErr := holder.Accept()
					if acceptErr != nil {
						return
					}
					_ = conn.Close()
				}
			}()
			t.Cleanup(func() { _ = holder.Close() })
			return
		}
		if !errors.Is(err, syscall.EADDRINUSE) {
			t.Fatalf("competing client listener on %s: %v", f.address, err)
			return
		}
		if !f.portReserved {
			t.Logf("competing client listener found %s already in use", f.address)
			return
		}
		if attempt == processStartAttempts {
			t.Fatalf("competing client listener could not occupy a free port after %d attempts (last %s: %v)",
				processStartAttempts, f.address, err)
			return
		}
		t.Logf("competing client listener candidate %s is already in use (attempt %d/%d); trying another port",
			f.address, attempt, processStartAttempts)
		f.setAddress(t, net.JoinHostPort("127.0.0.1", strconv.Itoa(testkit.Port(t))))
	}
}

func (f *processFixture) writeConfig(t testing.TB) {
	t.Helper()
	content := fmt.Sprintf(`host:
  data-dir: %s
external:
  poll-interval: %s
  github-api: %s
reconcile:
  rules: %s
  interval: %s
  grace: %s
notify:
  retention: %s
http:
  listeners:
    main:
      address: %s
      write-timeout: %s
      drain-timeout: %s
log:
  level: %s
`,
		strconv.Quote(f.config.DataDir),
		f.config.PollInterval.String(),
		strconv.Quote(f.config.GitHubAPI),
		strconv.Quote(f.config.Rules),
		f.config.ReconcileInterval.String(),
		f.config.ReconcileGrace.String(),
		f.config.Retention.String(),
		strconv.Quote(f.config.Address),
		f.config.WriteTimeout.String(),
		f.config.DrainTimeout.String(),
		strconv.Quote(f.config.LogLevel),
	)
	if f.config.TrainEnabled != nil {
		content += fmt.Sprintf("\ntrain:\n  enabled: %t\n", *f.config.TrainEnabled)
	}
	if f.config.ObserveEnabled != nil || f.config.ObserveMetrics != nil {
		content += "\nobserve:\n"
		if f.config.ObserveEnabled != nil {
			content += fmt.Sprintf("  enabled: %t\n", *f.config.ObserveEnabled)
		}
		if f.config.ObserveMetrics != nil {
			content += fmt.Sprintf("  metrics: %t\n", *f.config.ObserveMetrics)
		}
	}
	if err := os.WriteFile(f.configPath, []byte(content), 0o600); err != nil {
		t.Fatalf("write test config %s: %v", f.configPath, err)
	}
}

func (f *processFixture) initialStartRetryMode() processStartRetryMode {
	if !f.portReserved {
		return processStartNoRetry
	}
	if f.bound {
		return processStartRetrySameAddress
	}
	return processStartRetryNewPort
}

func (f *processFixture) setAddress(t testing.TB, address string) {
	t.Helper()
	_, portText, err := net.SplitHostPort(address)
	if err != nil {
		t.Fatalf("listen address %q: %v", address, err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatalf("listen port in %q: %v", address, err)
	}
	data, err := os.ReadFile(f.configPath)
	if err != nil {
		t.Fatalf("read test config %s: %v", f.configPath, err)
	}
	oldLine := "address: " + strconv.Quote(f.config.Address)
	newLine := "address: " + strconv.Quote(address)
	if count := strings.Count(string(data), oldLine); count != 1 {
		t.Fatalf("config %s contains %q %d times, want once", f.configPath, oldLine, count)
	}
	updated := strings.Replace(string(data), oldLine, newLine, 1)
	if err := os.WriteFile(f.configPath, []byte(updated), 0o600); err != nil {
		t.Fatalf("write test config %s: %v", f.configPath, err)
	}
	f.config.Address = address
	f.address = address
	f.port = port
}

func repositoryRulesPath(t testing.TB) string {
	t.Helper()
	root := repositoryRoot()
	if root == "" {
		t.Fatal("cannot locate the repository root")
	}
	path := filepath.Join(root, "skills", "devflow-workflow", "rules.yaml")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("find repository rules file %s: %v", path, err)
	}
	return path
}

func unreachableGitHubURL(t testing.TB) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("starting rejecting GitHub listener: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	return "http://" + ln.Addr().String()
}

func processEnvironment(home string, extra []string) []string {
	overrides := map[string]string{
		"HOME":   home,
		"GORACE": processGoraceOption,
	}
	for _, entry := range extra {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || key == "GORACE" {
			continue
		}
		overrides[key] = value
	}
	env := make([]string, 0, len(os.Environ())+len(overrides))
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if _, replaced := overrides[key]; replaced {
			continue
		}
		env = append(env, entry)
	}
	for key, value := range overrides {
		env = append(env, key+"="+value)
	}
	return env
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type testProcess struct {
	cmd            *exec.Cmd
	stdout         lockedBuffer
	stderr         lockedBuffer
	done           chan struct{}
	doneCtx        context.Context
	cancelDone     context.CancelFunc
	exitCode       int
	exitSignal     syscall.Signal
	logPath        string
	discarded      bool
	cleanupTimeout time.Duration
}

func (p *testProcess) waitTimeout() time.Duration {
	if p.cleanupTimeout > 0 {
		return p.cleanupTimeout
	}
	return processCleanupTimeout
}

func (f *processFixture) start(t testing.TB, args ...string) *testProcess {
	t.Helper()
	return f.startWithEnv(t, nil, args...)
}

func (f *processFixture) startWithEnv(t testing.TB, extraEnv []string, args ...string) *testProcess {
	t.Helper()
	p := f.startProcess(t, extraEnv, args...)
	t.Cleanup(func() {
		p.cleanup(t)
	})
	return p
}

func (f *processFixture) startProcess(t testing.TB, extraEnv []string, args ...string) *testProcess {
	t.Helper()
	cmd := exec.Command(testDevflowBinary, args...)
	cmd.Dir = f.dir
	cmd.Env = processEnvironment(f.dir, extraEnv)
	cmd.WaitDelay = processWaitDelay
	p := &testProcess{
		cmd:     cmd,
		done:    make(chan struct{}),
		logPath: f.logPath,
	}
	p.doneCtx, p.cancelDone = context.WithCancel(context.Background())
	cmd.Stdout = &p.stdout
	cmd.Stderr = &p.stderr
	wait, err := startCommandWithParentDeath(cmd)
	if err != nil {
		p.cancelDone()
		t.Fatalf("start devflow %v: %v", args, err)
	}
	go func() {
		_ = <-wait
		state := cmd.ProcessState
		var sig syscall.Signal
		if waitStatus, ok := state.Sys().(syscall.WaitStatus); ok && waitStatus.Signaled() {
			sig = waitStatus.Signal()
		}
		p.exitCode = state.ExitCode()
		p.exitSignal = sig
		close(p.done)
		p.cancelDone()
	}()
	return p
}

// startCommandWithParentDeath starts cmd on an OS thread locked for the child
// lifetime so a Linux parent-death signal is tied to a thread that outlives the
// child. The returned channel receives cmd.Wait's error once the child exits.
func startCommandWithParentDeath(cmd *exec.Cmd) (<-chan error, error) {
	configureParentDeath(cmd)
	started := make(chan error, 1)
	done := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if err := cmd.Start(); err != nil {
			started <- err
			return
		}
		started <- nil
		done <- cmd.Wait()
	}()
	if err := <-started; err != nil {
		return nil, err
	}
	return done, nil
}

// runCommandWithParentDeath runs cmd synchronously on an OS thread locked until
// the command exits, with the platform parent-death signal configured.
func runCommandWithParentDeath(cmd *exec.Cmd) ([]byte, error) {
	configureParentDeath(cmd)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	return cmd.CombinedOutput()
}

func (f *processFixture) startServe(t testing.TB) *testProcess {
	t.Helper()
	return f.start(t, "serve", "--config", f.configPath)
}

func (f *processFixture) startServeReady(t testing.TB) *testProcess {
	t.Helper()
	return f.startReadyProcess(t, nil, f.initialStartRetryMode(), "devflow serve exited before becoming ready")
}

func (f *processFixture) startReadyProcess(
	t testing.TB,
	extraEnv []string,
	mode processStartRetryMode,
	failureMessage string,
) *testProcess {
	t.Helper()
	for attempt := 1; attempt <= processStartAttempts; attempt++ {
		p := f.startProcess(t, extraEnv, "serve", "--config", f.configPath)
		t.Cleanup(func() {
			p.cleanup(t)
		})
		res := p.waitReady(t, f.readyURL())
		if res.Ready {
			f.bound = true
			return p
		}
		if mode == processStartNoRetry || attempt == processStartAttempts || !portInUseFailure(res) {
			t.Fatalf("%s: %s\nstderr:\n%s", failureMessage,
				exitDescription(res.ExitCode, res.ExitSignal), strings.TrimRight(res.Stderr, "\n"))
		}
		p.discard(t)
		switch mode {
		case processStartRetryNewPort:
			t.Logf("devflow serve could not bind %s (attempt %d/%d); retrying on another port",
				f.address, attempt, processStartAttempts)
			nextPort := testkit.Port(t)
			f.setAddress(t, net.JoinHostPort("127.0.0.1", strconv.Itoa(nextPort)))
		case processStartRetrySameAddress:
			t.Logf("devflow serve could not bind %s (attempt %d/%d); retrying on the same address",
				f.address, attempt, processStartAttempts)
		}
	}
	return nil
}

func portInUseFailure(res readyResult) bool {
	if !res.Exited || res.ExitCode != 1 || res.ExitSignal != 0 {
		return false
	}
	stderr := res.Stderr
	return strings.Contains(stderr, "listen address ") &&
		strings.Contains(stderr, "is already in use:") &&
		strings.Contains(stderr, "address already in use")
}

func (f *processFixture) run(t testing.TB, args ...string) exitResult {
	t.Helper()
	return f.runWithEnv(t, nil, args...)
}

func (f *processFixture) runWithEnv(t testing.TB, extraEnv []string, args ...string) exitResult {
	t.Helper()
	p := f.startWithEnv(t, extraEnv, args...)
	return p.waitExit(t, processExitTimeout)
}

func (f *processFixture) readyURL() string {
	return "http://" + f.address + "/ready"
}

type exitResult struct {
	Code   int
	Signal syscall.Signal
	Stdout string
	Stderr string
}

type readyResult struct {
	Ready      bool
	Exited     bool
	ExitCode   int
	ExitSignal syscall.Signal
	Stderr     string
}

func (p *testProcess) isDone() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

func (p *testProcess) waitDone(timeout time.Duration) bool {
	if p.isDone() {
		return true
	}
	if timeout <= 0 {
		return false
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-p.done:
		return true
	case <-timer.C:
		return false
	}
}

func (p *testProcess) exitResult() exitResult {
	return exitResult{
		Code:   p.exitCode,
		Signal: p.exitSignal,
		Stdout: p.stdout.String(),
		Stderr: p.stderr.String(),
	}
}

func (p *testProcess) raceExitMessage(stderr string) string {
	return fmt.Sprintf("devflow subprocess %d exited with code %d: the Go race detector reported a data race\nstderr:\n%s",
		p.cmd.Process.Pid, processRaceExitCode, strings.TrimRight(stderr, "\n"))
}

func exitDescription(code int, sig syscall.Signal) string {
	if sig != 0 {
		return fmt.Sprintf("exit code %d (signal %s)", code, sig)
	}
	return fmt.Sprintf("exit code %d", code)
}

func lastAttempt(last string) string {
	if last == "" {
		return "none"
	}
	return last
}

func (p *testProcess) waitExit(t testing.TB, timeout time.Duration) exitResult {
	t.Helper()
	if !p.waitDone(timeout) {
		t.Fatalf("waiting for devflow %v to exit exceeded %s", p.cmd.Args, timeout)
	}
	res := p.exitResult()
	if res.Code == processRaceExitCode {
		t.Fatalf("%s", p.raceExitMessage(res.Stderr))
	}
	return res
}

func (p *testProcess) readyExit(t testing.TB) readyResult {
	t.Helper()
	if !p.isDone() {
		t.Fatal("devflow subprocess has not exited")
	}
	stderr := p.stderr.String()
	if p.exitCode == processRaceExitCode {
		t.Fatalf("%s", p.raceExitMessage(stderr))
	}
	return readyResult{
		Exited:     true,
		ExitCode:   p.exitCode,
		ExitSignal: p.exitSignal,
		Stderr:     stderr,
	}
}

func (p *testProcess) waitReady(t testing.TB, readyURL string) readyResult {
	t.Helper()
	deadline := time.Now().Add(processReadyTimeout)
	waitCtx, cancelWait := context.WithDeadline(p.doneCtx, deadline)
	defer cancelWait()
	client := &http.Client{
		Transport: &http.Transport{DisableKeepAlives: true},
	}
	defer client.CloseIdleConnections()

	var last string
	for {
		if p.isDone() {
			return p.readyExit(t)
		}
		if waitCtx.Err() != nil {
			if p.isDone() {
				return p.readyExit(t)
			}
			t.Fatalf("waiting for %s to become ready exceeded %s (last attempt: %s)", readyURL, processReadyTimeout, lastAttempt(last))
		}

		attemptCtx, cancelAttempt := context.WithTimeout(waitCtx, processProbeTimeout)
		req, reqErr := http.NewRequestWithContext(attemptCtx, http.MethodGet, readyURL, nil)
		if reqErr != nil {
			cancelAttempt()
			t.Fatalf("build /ready request: %v", reqErr)
		}
		resp, err := client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			cancelAttempt()
			if resp.StatusCode == http.StatusOK {
				return readyResult{Ready: true}
			}
			last = fmt.Sprintf("HTTP %d", resp.StatusCode)
		} else {
			cancelAttempt()
			last = err.Error()
		}

		if p.isDone() {
			return p.readyExit(t)
		}
		if waitCtx.Err() != nil {
			if p.isDone() {
				return p.readyExit(t)
			}
			t.Fatalf("waiting for %s to become ready exceeded %s (last attempt: %s)", readyURL, processReadyTimeout, lastAttempt(last))
		}

		timer := time.NewTimer(processPollInterval)
		select {
		case <-p.done:
			timer.Stop()
		case <-waitCtx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
}

func (p *testProcess) signal(t testing.TB, sig os.Signal) {
	t.Helper()
	if err := p.cmd.Process.Signal(sig); err != nil {
		if errors.Is(err, os.ErrProcessDone) || p.isDone() {
			t.Fatalf("devflow subprocess already exited; cannot send signal %s", sig)
		}
		t.Fatalf("send signal %s to devflow subprocess: %v", sig, err)
	}
}

func (p *testProcess) stop(t testing.TB, sig os.Signal) exitResult {
	t.Helper()
	if !p.isDone() {
		p.signal(t, sig)
	}
	return p.waitExit(t, processExitTimeout)
}

func (p *testProcess) discard(t testing.TB) {
	t.Helper()
	if !p.isDone() {
		_ = p.cmd.Process.Kill()
		if !p.waitDone(p.waitTimeout()) {
			t.Errorf("stopping discarded devflow subprocess %d did not make it exit within %s",
				p.cmd.Process.Pid, p.waitTimeout())
			return
		}
	}
	p.discarded = true
}

func (p *testProcess) cleanup(t testing.TB) {
	if p.discarded {
		return
	}
	pid := p.cmd.Process.Pid
	stopped := p.isDone()
	if !stopped {
		_ = p.cmd.Process.Kill()
		stopped = p.waitDone(p.waitTimeout())
		if !stopped {
			t.Errorf("stopping devflow subprocess %d did not make it exit within %s", pid, p.waitTimeout())
		}
	}
	stderr := p.stderr.String()
	if stopped && p.exitCode == processRaceExitCode {
		t.Error(p.raceExitMessage(stderr))
	}
	if stderr == "" {
		t.Logf("devflow subprocess %d stderr is empty", pid)
	} else {
		t.Logf("devflow subprocess %d stderr:\n%s", pid, strings.TrimRight(stderr, "\n"))
	}
	tail, err := readLogTail(p.logPath, processLogTailBytes, processLogTailLines)
	switch {
	case err != nil:
		t.Logf("read devflow log %s: %v", p.logPath, err)
	case tail == "":
		t.Logf("devflow log tail (%s): none", p.logPath)
	default:
		t.Logf("devflow log tail (%s):\n%s", p.logPath, tail)
	}
}

var serveAllowedStderrLines = map[string]bool{
	`config: sensitive item "db.sqlite.dsn" takes its value from the primary config source`:                true,
	`config: sensitive item "db.sqlite.encryption-key" takes its value from its declared default`:          true,
	`config: sensitive item "db.sqlite.encryption-retired-keys" takes its value from its declared default`: true,
}

func assertServeStderrAllowed(t *testing.T, stderr string) {
	t.Helper()
	for _, line := range strings.Split(strings.TrimRight(stderr, "\n"), "\n") {
		if line == "" {
			continue
		}
		if !serveAllowedStderrLines[line] {
			t.Errorf("devflow serve stderr contains unexpected diagnostic %q", line)
		}
	}
}

func assertServeOutputClean(t *testing.T, res exitResult) {
	t.Helper()
	if res.Stdout != "" {
		t.Errorf("devflow serve stdout = %q, want empty", res.Stdout)
	}
	assertServeStderrAllowed(t, res.Stderr)
}

func readLogTail(path string, maxBytes, maxLines int) (string, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if len(data) > maxBytes {
		data = data[len(data)-maxBytes:]
	}
	text := strings.TrimRight(string(data), "\n")
	if text == "" {
		return "", nil
	}
	lines := strings.Split(text, "\n")
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return strings.Join(lines, "\n"), nil
}

// TestProcessConfig checks that fixtures write isolated configs with a testkit port, the repository rules file, and the chosen GitHub endpoint.
func TestProcessConfig(t *testing.T) {
	t.Parallel()

	defaultFixture := newProcessFixture(t)
	if defaultFixture.github != nil {
		t.Fatal("the default fixture must not start FakeGitHub")
	}
	cfg, err := host.LoadConfig(defaultFixture.configPath)
	if err != nil {
		t.Fatalf("load default config %s: %v", defaultFixture.configPath, err)
	}
	if cfg.DataDir != defaultFixture.dataDir {
		t.Errorf("host.data-dir = %q, want %q", cfg.DataDir, defaultFixture.dataDir)
	}
	if cfg.Address != defaultFixture.address {
		t.Errorf("listen address = %q, want %q", cfg.Address, defaultFixture.address)
	}
	hostPart, portText, err := net.SplitHostPort(cfg.Address)
	if err != nil {
		t.Fatalf("split listen address %q: %v", cfg.Address, err)
	}
	if hostPart != "127.0.0.1" || portText != strconv.Itoa(defaultFixture.port) || portText == "40700" {
		t.Errorf("listen address = %q, want 127.0.0.1 with port %d assigned by testkit.Port", cfg.Address, defaultFixture.port)
	}
	if cfg.Reconcile.Rules != repositoryRulesPath(t) {
		t.Errorf("reconcile.rules = %q, want the repository rules.yaml", cfg.Reconcile.Rules)
	}
	if !cfg.TrainEnabled || !cfg.Observe.Enabled || cfg.Observe.Metrics {
		t.Errorf("default config train=%v observe=%v metrics=%v, want true/true/false",
			cfg.TrainEnabled, cfg.Observe.Enabled, cfg.Observe.Metrics)
	}
	if cfg.External.GitHubAPI != defaultFixture.config.GitHubAPI || !strings.HasPrefix(cfg.External.GitHubAPI, "http://127.0.0.1:") {
		t.Errorf("external.github-api = %q, want a local test-held address", cfg.External.GitHubAPI)
	} else {
		ghAddr := strings.TrimPrefix(cfg.External.GitHubAPI, "http://")
		if holder, listenErr := net.Listen("tcp", ghAddr); listenErr == nil {
			_ = holder.Close()
			t.Errorf("default GitHub address %s is not held by a rejecting listener", ghAddr)
		} else if !errors.Is(listenErr, syscall.EADDRINUSE) {
			t.Errorf("checking default GitHub address %s: %v", ghAddr, listenErr)
		}
	}

	otherRules := filepath.Join(t.TempDir(), "other-rules.yaml")
	if writeErr := os.WriteFile(otherRules, []byte("version: 1\n"), 0o600); writeErr != nil {
		t.Fatalf("write another rules file: %v", writeErr)
	}
	custom := newProcessFixture(t,
		withFakeGitHub(),
		withRulesFile(otherRules),
		withProcessConfig(func(c *processConfig) {
			c.PollInterval = 200 * time.Millisecond
			c.ReconcileInterval = 250 * time.Millisecond
			c.ReconcileGrace = time.Second
			c.DrainTimeout = 3 * time.Second
		}),
	)
	if custom.github == nil {
		t.Fatal("withFakeGitHub did not start FakeGitHub")
	}
	if custom.dataDir == defaultFixture.dataDir || custom.configPath == defaultFixture.configPath || custom.port == defaultFixture.port {
		t.Errorf("two fixtures share a directory or port: %+v and %+v", defaultFixture, custom)
	}
	customCfg, err := host.LoadConfig(custom.configPath)
	if err != nil {
		t.Fatalf("load custom config %s: %v", custom.configPath, err)
	}
	if customCfg.External.GitHubAPI != custom.github.URL() {
		t.Errorf("external.github-api = %q, want FakeGitHub %q", customCfg.External.GitHubAPI, custom.github.URL())
	}
	if customCfg.Reconcile.Rules != otherRules {
		t.Errorf("reconcile.rules = %q, want %q", customCfg.Reconcile.Rules, otherRules)
	}
	if customCfg.External.PollInterval != 200*time.Millisecond {
		t.Errorf("external.poll-interval = %s, want 200ms", customCfg.External.PollInterval)
	}
	if customCfg.Reconcile.Interval != 250*time.Millisecond {
		t.Errorf("reconcile.interval = %s, want 250ms", customCfg.Reconcile.Interval)
	}
	if customCfg.Reconcile.Grace != time.Second {
		t.Errorf("reconcile.grace = %s, want 1s", customCfg.Reconcile.Grace)
	}
	if customCfg.Drain != 3*time.Second {
		t.Errorf("http.listeners.main.drain-timeout = %s, want 3s", customCfg.Drain)
	}
	if customCfg.DataDir != custom.dataDir {
		t.Errorf("host.data-dir = %q, want %q", customCfg.DataDir, custom.dataDir)
	}
}

// TestProcessConfigTrainObserveDefaultsMatrix checks the loaded train, observe
// and metrics defaults and dependency errors through the real process config
// fixture.
func TestProcessConfigTrainObserveDefaultsMatrix(t *testing.T) {
	t.Run("omitted sections load production defaults", func(t *testing.T) {
		f := newProcessFixture(t)
		cfg, err := host.LoadConfig(f.configPath)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		if !cfg.TrainEnabled || !cfg.Observe.Enabled || cfg.Observe.Metrics {
			t.Errorf("omitted sections loaded train=%v observe=%v metrics=%v, want true/true/false",
				cfg.TrainEnabled, cfg.Observe.Enabled, cfg.Observe.Metrics)
		}
	})

	t.Run("observe metrics true valid with default observe", func(t *testing.T) {
		f := newProcessFixture(t, withProcessObserveMetrics(true))
		cfg, err := host.LoadConfig(f.configPath)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		if !cfg.TrainEnabled || !cfg.Observe.Enabled || !cfg.Observe.Metrics {
			t.Errorf("metrics true with default observe loaded train=%v observe=%v metrics=%v, want all true",
				cfg.TrainEnabled, cfg.Observe.Enabled, cfg.Observe.Metrics)
		}
	})

	t.Run("explicit observe disabled keeps default train", func(t *testing.T) {
		f := newProcessFixture(t, withProcessObserveEnabled(false))
		cfg, err := host.LoadConfig(f.configPath)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		if !cfg.TrainEnabled || cfg.Observe.Enabled || cfg.Observe.Metrics {
			t.Errorf("explicit observe disabled loaded train=%v observe=%v metrics=%v, want true/false/false",
				cfg.TrainEnabled, cfg.Observe.Enabled, cfg.Observe.Metrics)
		}
	})

	t.Run("explicit train and observe disabled", func(t *testing.T) {
		f := newProcessFixture(t, withProcessTrainEnabled(false), withProcessObserveEnabled(false))
		cfg, err := host.LoadConfig(f.configPath)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		if cfg.TrainEnabled || cfg.Observe.Enabled || cfg.Observe.Metrics {
			t.Errorf("explicit disabled loaded train=%v observe=%v metrics=%v, want false/false/false",
				cfg.TrainEnabled, cfg.Observe.Enabled, cfg.Observe.Metrics)
		}
	})

	t.Run("observe metrics true with explicit observe disabled rejected", func(t *testing.T) {
		f := newProcessFixture(t, withProcessObserveEnabled(false), withProcessObserveMetrics(true))
		_, err := host.LoadConfig(f.configPath)
		if err == nil {
			t.Fatal("LoadConfig accepted observe.metrics=true with observe.enabled=false")
		}
		for _, want := range []string{"observe.metrics", "requires observe.enabled=true"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("LoadConfig error %q does not contain %q", err, want)
			}
		}
	})

	t.Run("train disabled with default observe rejected", func(t *testing.T) {
		f := newProcessFixture(t, withProcessTrainEnabled(false))
		_, err := host.LoadConfig(f.configPath)
		if err == nil {
			t.Fatal("LoadConfig accepted train.enabled=false with default observe enabled")
		}
		for _, want := range []string{"observe.enabled", "requires train.enabled=true", "set observe.enabled: false when disabling train"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("LoadConfig error %q does not contain %q", err, want)
			}
		}
	})
}

// TestProcessDefaultTrainObserveStartup checks that a real devflow serve
// process with omitted train and observe sections assembles both modules,
// applies the train schema, serves observe routes and the dashboard data path,
// and that explicit disables keep observe routes and train tables absent.
func TestProcessDefaultTrainObserveStartup(t *testing.T) {
	t.Run("omitted sections assemble train and observe", func(t *testing.T) {
		env := sandbox.Setup(t)
		f := newProcessFixture(t, withFakeGitHub())
		repo := env.Repo("example/app")
		f.github.SetRepo("example/app", fakegithub.Repo{Heads: repo.RemoteHeads})

		cfg, err := host.LoadConfig(f.configPath)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		if !cfg.TrainEnabled || !cfg.Observe.Enabled || cfg.Observe.Metrics {
			t.Fatalf("default config train=%v observe=%v metrics=%v, want true/true/false",
				cfg.TrainEnabled, cfg.Observe.Enabled, cfg.Observe.Metrics)
		}

		p := f.startServeReady(t)
		startupRegisterProject(t, f, repo.Path())

		for _, route := range []struct {
			path       string
			wantStatus int
			wantSchema string
		}{
			{path: "/api/v1/observe/trains?project=example/app", wantStatus: http.StatusOK, wantSchema: "devflow.observe.fleet/v1"},
			{path: "/api/v1/observe/report?project=example/app", wantStatus: http.StatusOK, wantSchema: "devflow.observe.report/v1"},
			{path: "/api/v1/observe/metrics?project=example/app", wantStatus: http.StatusNotFound},
			{path: "/api/v1/trains/targets/main/status?project=example/app", wantStatus: http.StatusOK},
			{path: "/api/v1/dashboard", wantStatus: http.StatusOK},
			{path: "/", wantStatus: http.StatusOK},
		} {
			status, header, body := startupHTTPGet(t, "http://"+f.address+route.path, "")
			if status != route.wantStatus {
				t.Errorf("GET %s status = %d, want %d; body %s", route.path, status, route.wantStatus, body)
				continue
			}
			if route.wantSchema != "" {
				var decoded map[string]any
				if err := json.Unmarshal([]byte(body), &decoded); err != nil {
					t.Errorf("decode GET %s body %q: %v", route.path, body, err)
					continue
				}
				if decoded["schema"] != route.wantSchema {
					t.Errorf("GET %s schema = %v, want %q; body %s", route.path, decoded["schema"], route.wantSchema, body)
				}
				if media := header.Get("Content-Type"); !strings.HasPrefix(media, "application/json") {
					t.Errorf("GET %s Content-Type = %q, want application/json", route.path, media)
				}
			}
			if route.path == "/api/v1/dashboard" {
				if media := header.Get("Content-Type"); !strings.HasPrefix(media, "application/json") {
					t.Errorf("GET %s Content-Type = %q, want application/json", route.path, media)
				}
			}
		}

		if got := queryInt(t, f.dataDir, "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'train_targets'"); got != 1 {
			t.Errorf("train_targets table count = %d, want 1 for default train schema", got)
		}
		if got := queryInt(t, f.dataDir, "SELECT count(*) FROM db_migrations WHERE module = ? AND file = ?", "train", "0001_train_schema.sql"); got != 1 {
			t.Errorf("train migration row count = %d, want 1", got)
		}

		stopResult := p.stop(t, syscall.SIGTERM)
		if stopResult.Code != 0 || stopResult.Signal != 0 {
			t.Fatalf("devflow serve exited %s on SIGTERM, want exit code 0; stderr:\n%s",
				exitDescription(stopResult.Code, stopResult.Signal), strings.TrimRight(stopResult.Stderr, "\n"))
		}
		assertServeOutputClean(t, stopResult)
	})

	t.Run("explicit disables keep baseline", func(t *testing.T) {
		f := newProcessFixture(t,
			withFakeGitHub(),
			withProcessTrainEnabled(false),
			withProcessObserveEnabled(false),
		)
		cfg, err := host.LoadConfig(f.configPath)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		if cfg.TrainEnabled || cfg.Observe.Enabled {
			t.Fatalf("explicit disabled config train=%v observe=%v, want false/false", cfg.TrainEnabled, cfg.Observe.Enabled)
		}

		p := f.startServeReady(t)
		for _, path := range []string{
			"/api/v1/observe/trains",
			"/api/v1/observe/report",
			"/api/v1/observe/metrics",
		} {
			status, _, body := startupHTTPGet(t, "http://"+f.address+path, "")
			if status != http.StatusNotFound {
				t.Errorf("GET %s status = %d, want 404 while observe disabled; body %s", path, status, body)
			}
		}
		if got := queryInt(t, f.dataDir, "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'train_targets'"); got != 0 {
			t.Errorf("train_targets table count = %d, want 0 while train disabled", got)
		}

		stopResult := p.stop(t, syscall.SIGTERM)
		if stopResult.Code != 0 || stopResult.Signal != 0 {
			t.Fatalf("devflow serve exited %s on SIGTERM, want exit code 0; stderr:\n%s",
				exitDescription(stopResult.Code, stopResult.Signal), strings.TrimRight(stopResult.Stderr, "\n"))
		}
		assertServeOutputClean(t, stopResult)
	})
}

// TestProcessVersion checks that devflow version exits zero and prints one version line.
func TestProcessVersion(t *testing.T) {
	t.Parallel()

	f := newProcessFixture(t)
	res := f.run(t, "version")
	if res.Code != 0 {
		t.Fatalf("devflow version exit = %s, want exit code 0; stderr:\n%s",
			exitDescription(res.Code, res.Signal), strings.TrimRight(res.Stderr, "\n"))
	}
	if res.Signal != 0 {
		t.Errorf("devflow version exit code = 0, signal = %s, want normal exit", res.Signal)
	}
	if res.Stderr != "" {
		t.Errorf("devflow version stderr = %q, want empty", res.Stderr)
	}
	lines := strings.Split(strings.TrimSuffix(res.Stdout, "\n"), "\n")
	if len(lines) != 1 || strings.TrimSpace(lines[0]) == "" {
		t.Errorf("devflow version stdout = %q, want exactly one version line", res.Stdout)
	}
}

func configureL3ChildProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err == nil {
			return nil
		}
		return cmd.Process.Kill()
	}
}

func newL3ChildTestCommand(ctx context.Context, testPattern string, testArgs, extraEnv []string) *exec.Cmd {
	args := append([]string{"-test.run=" + testPattern}, testArgs...)
	cmd := exec.CommandContext(ctx, os.Args[0], args...)
	cmd.Env = append(os.Environ(), extraEnv...)
	configureL3ChildProcessGroup(cmd)
	return cmd
}

func runL3ChildTestCommand(ctx context.Context, testPattern string, testArgs, extraEnv []string) ([]byte, error) {
	return runCommandWithParentDeath(newL3ChildTestCommand(ctx, testPattern, testArgs, extraEnv))
}

func runL3ChildTest(t testing.TB, testName string, extraEnv ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	env := append([]string{reuseTestBinaryEnv + "=" + testDevflowBinary}, extraEnv...)
	out, err := runL3ChildTestCommand(ctx, "^"+testName+"$", []string{"-test.count=1", "-test.v"}, env)
	if ctx.Err() != nil {
		t.Fatalf("child test %s timed out after %s:\n%s", testName, time.Minute, out)
	}
	if err != nil {
		t.Fatalf("child test %s failed: %v\n%s", testName, err, out)
	}
	return string(out)
}

type l3TB struct {
	testing.TB
	mu       sync.Mutex
	failed   bool
	messages []string
	cleanups []func()
}

func newL3TB(tb testing.TB) *l3TB {
	return &l3TB{TB: tb}
}

func (r *l3TB) record(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failed = true
	r.messages = append(r.messages, fmt.Sprintf(format, args...))
}

func (r *l3TB) Error(args ...any) { r.record("%s", fmt.Sprint(args...)) }

func (r *l3TB) Errorf(format string, args ...any) { r.record(format, args...) }

func (r *l3TB) Fatal(args ...any) {
	r.record("%s", fmt.Sprint(args...))
	runtime.Goexit()
}

func (r *l3TB) Fatalf(format string, args ...any) {
	r.record(format, args...)
	runtime.Goexit()
}

func (r *l3TB) Fail() { r.record("Fail called") }

func (r *l3TB) FailNow() {
	r.record("FailNow called")
	runtime.Goexit()
}

func (r *l3TB) Cleanup(fn func()) {
	r.mu.Lock()
	r.cleanups = append(r.cleanups, fn)
	r.mu.Unlock()
}

func (r *l3TB) Helper() {}

func (r *l3TB) didFail() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.failed
}

func (r *l3TB) failureMessages() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.messages...)
}

func (r *l3TB) runCleanups() {
	for {
		r.mu.Lock()
		if len(r.cleanups) == 0 {
			r.mu.Unlock()
			return
		}
		fn := r.cleanups[len(r.cleanups)-1]
		r.cleanups = r.cleanups[:len(r.cleanups)-1]
		r.mu.Unlock()
		fn()
	}
}

func runInL3Goroutine(fn func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	<-done
}

// TestProcessStartReadyStopWithCompetingListener checks that a fixture whose
// initial port is held by a competing listener still starts devflow serve.
func TestProcessStartReadyStopWithCompetingListener(t *testing.T) {
	t.Parallel()

	out := runL3ChildTest(t, "TestProcessStartReadyStop", competingFixturePortEnv+"=1")
	for _, want := range []string{"--- PASS: TestProcessStartReadyStop", "competing listener occupied"} {
		if !strings.Contains(out, want) {
			t.Fatalf("child test output does not contain %q:\n%s", want, out)
		}
	}
}

// TestStartupEnvironmentIgnoredWithCompetingListener checks that a fixture
// started with extra environment and an occupied initial port still starts.
func TestStartupEnvironmentIgnoredWithCompetingListener(t *testing.T) {
	t.Parallel()

	out := runL3ChildTest(t, "TestStartupEnvironmentIgnored", competingFixturePortEnv+"=1")
	for _, want := range []string{"--- PASS: TestStartupEnvironmentIgnored", "competing listener occupied"} {
		if !strings.Contains(out, want) {
			t.Fatalf("child test output does not contain %q:\n%s", want, out)
		}
	}
}

// TestProcessStartReadyStop checks that devflow serve reaches /ready and exits zero on SIGTERM.
func TestProcessStartReadyStop(t *testing.T) {
	t.Parallel()

	f := newProcessFixture(t)
	p := f.startServeReady(t)
	res := p.stop(t, syscall.SIGTERM)
	if res.Code != 0 || res.Signal != 0 {
		t.Fatalf("devflow serve exit after stop = %s, want exit code 0; stderr:\n%s",
			exitDescription(res.Code, res.Signal), strings.TrimRight(res.Stderr, "\n"))
	}
	assertServeOutputClean(t, res)
}

// TestProcessInterrupt checks that SIGINT stops devflow serve cleanly with exit code 0.
func TestProcessInterrupt(t *testing.T) {
	t.Parallel()

	f := newProcessFixture(t)
	p := f.startServeReady(t)
	res := p.stop(t, syscall.SIGINT)
	if res.Code != 0 || res.Signal != 0 {
		t.Fatalf("devflow serve exited with %s on SIGINT, want exit code 0; stderr:\n%s",
			exitDescription(res.Code, res.Signal), strings.TrimRight(res.Stderr, "\n"))
	}
	assertServeOutputClean(t, res)
}

func l3ProcessRunning(pid int) bool {
	if runtime.GOOS == "linux" {
		data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if err != nil {
			return false
		}
		text := string(data)
		end := strings.LastIndexByte(text, ')')
		if end >= 0 && end+2 < len(text) {
			state := text[end+2]
			if state == 'Z' || state == 'X' {
				return false
			}
		}
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func waitForProcessCondition(timeout time.Duration, condition func() bool) bool {
	deadline := time.Now().Add(timeout)
	for {
		if condition() {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		waitProcessPollInterval()
	}
}

func waitProcessPollInterval() {
	timer := time.NewTimer(processPollInterval)
	<-timer.C
}

func tailProcessOutput(text string) string {
	if len(text) <= processLogTailBytes {
		return text
	}
	return fmt.Sprintf("... (%d bytes omitted)\n%s", len(text)-processLogTailBytes, text[len(text)-processLogTailBytes:])
}

func parseChildLeakStatus(data []byte) (int, string, bool) {
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "pid=") || !strings.HasPrefix(lines[1], "address=") {
		return 0, "", false
	}
	pid, err := strconv.Atoi(strings.TrimPrefix(lines[0], "pid="))
	if err != nil {
		return 0, "", false
	}
	return pid, strings.TrimPrefix(lines[1], "address="), true
}

// TestL3ChildLeakProbe starts a devflow serve for a parent test to terminate
// abnormally, either by blocking, exiting, or panicking from a separate goroutine.
func TestL3ChildLeakProbe(t *testing.T) {
	if os.Getenv(childLeakProbeEnv) != "1" {
		t.Skip("helper test runs only from child leak tests")
	}
	var p *testProcess
	var address string
	if os.Getenv(childLeakFixtureEnv) == "train" {
		f := newTrainFixture(t)
		f.Start()
		p = f.Process()
		address = f.address
	} else {
		f := newProcessFixture(t)
		p = f.startServeReady(t)
		address = f.address
	}
	status := fmt.Sprintf("pid=%d\naddress=%s\n", p.cmd.Process.Pid, address)
	if err := os.WriteFile(os.Getenv(childLeakStatusEnv), []byte(status), 0o600); err != nil {
		t.Fatalf("writing child leak status: %v", err)
	}
	if gatePath := os.Getenv(childLeakGateEnv); gatePath != "" {
		gateDeadline := time.Now().Add(processChildStatusTimeout)
		for {
			if _, err := os.Stat(gatePath); err == nil {
				break
			}
			if !time.Now().Before(gateDeadline) {
				t.Fatalf("waiting for parent release gate %s exceeded %s", gatePath, processChildStatusTimeout)
			}
			time.Sleep(processPollInterval)
		}
	}
	switch os.Getenv(childLeakAbortEnv) {
	case "os-exit":
		os.Exit(1)
	case "timeout":
		go func() {
			panic("simulated test timeout")
		}()
	case "":
	default:
		t.Fatalf("unknown child leak abort mode %q", os.Getenv(childLeakAbortEnv))
	}
	time.Sleep(time.Hour)
}

// TestChildTestTimeoutKillsDevflowProcessGroup checks that cancelling a child test kills the devflow serve it started.
func TestChildTestTimeoutKillsDevflowProcessGroup(t *testing.T) {
	t.Parallel()

	statusPath := filepath.Join(t.TempDir(), "status.txt")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env := []string{
		childLeakProbeEnv + "=1",
		childLeakStatusEnv + "=" + statusPath,
		reuseTestBinaryEnv + "=" + testDevflowBinary,
	}
	cmd := newL3ChildTestCommand(ctx, "^TestL3ChildLeakProbe$", []string{"-test.count=1", "-test.v"}, env)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	done, err := startCommandWithParentDeath(cmd)
	if err != nil {
		t.Fatalf("starting child leak probe: %v", err)
	}

	var pid int
	var address string
	statusDeadline := time.Now().Add(20 * time.Second)
	for {
		data, err := os.ReadFile(statusPath)
		if err == nil {
			lines := strings.Split(strings.TrimSpace(string(data)), "\n")
			if len(lines) == 2 && strings.HasPrefix(lines[0], "pid=") && strings.HasPrefix(lines[1], "address=") {
				parsed, convErr := strconv.Atoi(strings.TrimPrefix(lines[0], "pid="))
				if convErr == nil {
					pid = parsed
					address = strings.TrimPrefix(lines[1], "address=")
					break
				}
			}
		}
		if !time.Now().Before(statusDeadline) {
			cancel()
			<-done
			t.Fatalf("child leak probe did not report a running devflow process:\n%s", out.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Cleanup(func() {
		if pid > 0 && l3ProcessRunning(pid) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	conn, err := net.DialTimeout("tcp", address, time.Second)
	if err != nil {
		cancel()
		<-done
		t.Fatalf("devflow listener at %s was not reachable before cancellation: %v\n%s", address, err, out.String())
	}
	_ = conn.Close()

	cancel()
	<-done
	releaseDeadline := time.Now().Add(10 * time.Second)
	for {
		ln, listenErr := net.Listen("tcp", address)
		released := listenErr == nil
		if released {
			_ = ln.Close()
		}
		if released && !l3ProcessRunning(pid) {
			return
		}
		if !time.Now().Before(releaseDeadline) {
			alive := l3ProcessRunning(pid)
			t.Fatalf("devflow process %d (running=%v) or listener %s survived child test cancellation:\n%s",
				pid, alive, address, out.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestDevflowServeStopsWhenParentTestProcessDies checks that devflow serve
// started by a child test process exits and releases its listener when the
// child test process terminates abnormally without running its test cleanups.
func TestDevflowServeStopsWhenParentTestProcessDies(t *testing.T) {
	t.Parallel()

	noOp := func(t *testing.T, _ *exec.Cmd, _ context.CancelFunc) {
		t.Helper()
	}
	signalChild := func(sig syscall.Signal) func(*testing.T, *exec.Cmd, context.CancelFunc) {
		return func(t *testing.T, cmd *exec.Cmd, _ context.CancelFunc) {
			t.Helper()
			if err := cmd.Process.Signal(sig); err != nil {
				t.Fatalf("sending %s to child test process %d: %v", sig, cmd.Process.Pid, err)
			}
		}
	}
	killChild := func(t *testing.T, cmd *exec.Cmd, _ context.CancelFunc) {
		t.Helper()
		if err := cmd.Process.Kill(); err != nil {
			t.Fatalf("killing child test process %d: %v", cmd.Process.Pid, err)
		}
	}
	cancelChild := func(t *testing.T, _ *exec.Cmd, cancel context.CancelFunc) {
		t.Helper()
		cancel()
	}

	cases := []struct {
		name            string
		fixture         string
		abort           string
		cancelKillsOnly bool
		terminate       func(*testing.T, *exec.Cmd, context.CancelFunc)
		wantExitCode    int
		wantExitSignal  syscall.Signal
	}{
		{
			name:         "os.Exit skips cleanup",
			abort:        "os-exit",
			terminate:    noOp,
			wantExitCode: 1,
		},
		{
			name:           "SIGTERM timeout signal",
			terminate:      signalChild(syscall.SIGTERM),
			wantExitCode:   -1,
			wantExitSignal: syscall.SIGTERM,
		},
		{
			name:           "SIGKILL force termination",
			terminate:      killChild,
			wantExitCode:   -1,
			wantExitSignal: syscall.SIGKILL,
		},
		{
			name:            "context cancellation kills only child test process",
			cancelKillsOnly: true,
			terminate:       cancelChild,
			wantExitCode:    -1,
			wantExitSignal:  syscall.SIGKILL,
		},
		{
			name:         "simulated Go test timeout",
			abort:        "timeout",
			terminate:    noOp,
			wantExitCode: 2,
		},
		{
			name:           "train fixture SIGKILL",
			fixture:        "train",
			terminate:      killChild,
			wantExitCode:   -1,
			wantExitSignal: syscall.SIGKILL,
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			statusPath := filepath.Join(t.TempDir(), "status.txt")
			childTemp := t.TempDir()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			env := []string{
				childLeakProbeEnv + "=1",
				childLeakStatusEnv + "=" + statusPath,
				reuseTestBinaryEnv + "=" + testDevflowBinary,
				"TMPDIR=" + childTemp,
			}
			gatePath := ""
			if tc.fixture != "" {
				env = append(env, childLeakFixtureEnv+"="+tc.fixture)
			}
			if tc.abort != "" {
				env = append(env, childLeakAbortEnv+"="+tc.abort)
				gatePath = filepath.Join(filepath.Dir(statusPath), "release")
				env = append(env, childLeakGateEnv+"="+gatePath)
			}
			cmd := newL3ChildTestCommand(ctx, "^TestL3ChildLeakProbe$", []string{"-test.count=1", "-test.v"}, env)
			if tc.cancelKillsOnly {
				cmd.Cancel = func() error {
					if cmd.Process == nil {
						return nil
					}
					err := cmd.Process.Kill()
					if errors.Is(err, os.ErrProcessDone) {
						return nil
					}
					return err
				}
			}
			var out bytes.Buffer
			cmd.Stdout = &out
			cmd.Stderr = &out
			done, err := startCommandWithParentDeath(cmd)
			if err != nil {
				t.Fatalf("starting child leak probe: %v", err)
			}
			childExited := false
			waitChild := func(timeout time.Duration) bool {
				if childExited {
					return true
				}
				timer := time.NewTimer(timeout)
				defer timer.Stop()
				select {
				case <-done:
					childExited = true
					return true
				case <-timer.C:
					return false
				}
			}
			var devflowPID int
			t.Cleanup(func() {
				if !childExited && cmd.Process != nil {
					if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
						t.Logf("killing child leak probe process group %d: %v", cmd.Process.Pid, err)
					}
					waitChild(processExitTimeout)
				}
				if devflowPID > 0 && l3ProcessRunning(devflowPID) {
					if err := syscall.Kill(devflowPID, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
						t.Errorf("cleaning up devflow serve process %d: %v", devflowPID, err)
					}
					if !waitForProcessCondition(processCleanupTimeout, func() bool {
						return !l3ProcessRunning(devflowPID)
					}) {
						t.Errorf("devflow serve process %d survived test cleanup", devflowPID)
					}
				}
				if devflowPID == 0 && cmd.Process != nil {
					if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
						t.Errorf("cleaning up child leak probe process group %d: %v", cmd.Process.Pid, err)
					}
				}
			})

			statusDeadline := time.Now().Add(processChildStatusTimeout)
			var address string
			for {
				if data, err := os.ReadFile(statusPath); err == nil {
					if pid, addr, ok := parseChildLeakStatus(data); ok {
						devflowPID = pid
						address = addr
						break
					}
				}
				if !time.Now().Before(statusDeadline) {
					t.Fatalf("child leak probe did not report a running devflow process:\n%s", tailProcessOutput(out.String()))
				}
				waitProcessPollInterval()
			}
			conn, err := net.DialTimeout("tcp", address, time.Second)
			if err != nil {
				t.Fatalf("devflow listener at %s was not reachable before child termination: %v\n%s",
					address, err, tailProcessOutput(out.String()))
			}
			_ = conn.Close()
			if gatePath != "" {
				if err := os.WriteFile(gatePath, []byte("release\n"), 0o600); err != nil {
					t.Fatalf("releasing child leak probe: %v", err)
				}
			}

			tc.terminate(t, cmd, cancel)
			if !waitChild(processExitTimeout) {
				t.Fatalf("child test process did not exit within %s after termination:\n%s",
					processExitTimeout, tailProcessOutput(out.String()))
			}
			if cmd.ProcessState == nil {
				t.Fatalf("child test process exited without a process state:\n%s", tailProcessOutput(out.String()))
			}
			var gotSignal syscall.Signal
			if waitStatus, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && waitStatus.Signaled() {
				gotSignal = waitStatus.Signal()
			}
			if gotCode := cmd.ProcessState.ExitCode(); gotCode != tc.wantExitCode || gotSignal != tc.wantExitSignal {
				t.Fatalf("child test process exited with %s, want %s:\n%s",
					exitDescription(gotCode, gotSignal), exitDescription(tc.wantExitCode, tc.wantExitSignal),
					tailProcessOutput(out.String()))
			}

			releaseDeadline := time.Now().Add(processExitTimeout)
			for {
				alive := l3ProcessRunning(devflowPID)
				ln, listenErr := net.Listen("tcp", address)
				released := listenErr == nil
				if released {
					_ = ln.Close()
				}
				if !alive && released {
					return
				}
				if !time.Now().Before(releaseDeadline) {
					t.Fatalf("devflow serve process %d (running=%v) or listener %s survived child test process termination (%s):\n%s",
						devflowPID, alive, address, tc.name, tailProcessOutput(out.String()))
				}
				waitProcessPollInterval()
			}
		})
	}
}

// TestProcessDiscardKeepsCleanupPathOnKillTimeout checks that a discarded process is not marked discarded when its wait times out.
func TestProcessDiscardKeepsCleanupPathOnKillTimeout(t *testing.T) {
	t.Parallel()

	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting sleep process: %v", err)
	}
	reaped := false
	t.Cleanup(func() {
		if !reaped {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
	})
	p := &testProcess{cmd: cmd, done: make(chan struct{}), cleanupTimeout: 50 * time.Millisecond}
	rec := newL3TB(t)
	p.discard(rec)
	if !rec.didFail() {
		t.Fatalf("discard with an unclosed wait did not report a timeout error")
	}
	if p.discarded {
		t.Fatalf("discard marked the process discarded despite the wait timeout")
	}
	before := len(rec.failureMessages())
	p.cleanup(rec)
	if len(rec.failureMessages()) <= before {
		t.Fatalf("cleanup did not retry after discard timed out")
	}
	_ = cmd.Wait()
	reaped = true
}

// TestProcessEarlyExit checks that a process exiting before readiness reports its exit code and stderr without waiting for the ready timeout.
func TestProcessEarlyExit(t *testing.T) {
	t.Parallel()

	f := newProcessFixture(t)
	missingConfig := filepath.Join(f.dir, "missing.yaml")
	started := time.Now()
	p := f.start(t, "serve", "--config", missingConfig)
	res := p.waitReady(t, f.readyURL())
	elapsed := time.Since(started)
	if !res.Exited {
		t.Fatalf("devflow serve did not exit early: %+v", res)
	}
	if res.ExitCode != 2 || res.ExitSignal != 0 {
		t.Errorf("exit = %s, want exit code 2", exitDescription(res.ExitCode, res.ExitSignal))
	}
	if res.Stderr == "" {
		t.Error("stderr is empty, want a configuration file error message")
	}
	if !strings.Contains(res.Stderr, missingConfig) || !strings.Contains(res.Stderr, "does not exist") {
		t.Errorf("stderr %q does not say configuration file %s does not exist", res.Stderr, missingConfig)
	}
	if elapsed >= processReadyTimeout/2 {
		t.Errorf("early exit took %s to return instead of reporting the exit code and stderr immediately (ready timeout %s)", elapsed, processReadyTimeout)
	}
}
