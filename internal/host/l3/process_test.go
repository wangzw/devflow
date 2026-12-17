package l3

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

const (
	processReadyTimeout   = 10 * time.Second
	processExitTimeout    = 10 * time.Second
	processCleanupTimeout = 5 * time.Second
	processProbeTimeout   = time.Second
	processPollInterval   = 20 * time.Millisecond
	processWaitDelay      = time.Second
	processRaceExitCode   = 66
	processGoraceOption   = "exitcode=66"
	processLogTailBytes   = 16 * 1024
	processLogTailLines   = 40
)

const competingFixturePortEnv = "DEVFLOW_L3_COMPETING_FIXTURE_PORT"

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
}

type processFixture struct {
	t          testing.TB
	dir        string
	dataDir    string
	configPath string
	address    string
	port       int
	logPath    string
	config     processConfig
	github     *fakegithub.Server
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
	return f
}

// competeForFixturePort occupies the fixture address after setup when a
// regression test requests a competing listener. An address that is already in
// use is the expected outcome when the test holds the port it configures.
func competeForFixturePort(t testing.TB, f *processFixture) {
	t.Helper()
	if os.Getenv(competingFixturePortEnv) != "1" {
		return
	}
	holder, err := net.Listen("tcp", f.address)
	if err != nil {
		if errors.Is(err, syscall.EADDRINUSE) {
			t.Logf("competing fixture listener found %s already in use", f.address)
			return
		}
		t.Fatalf("competing listener on %s: %v", f.address, err)
	}
	t.Logf("competing listener occupied %s", f.address)
	t.Cleanup(func() { _ = holder.Close() })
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
	if err := os.WriteFile(f.configPath, []byte(content), 0o600); err != nil {
		t.Fatalf("write test config %s: %v", f.configPath, err)
	}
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
	return "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(testkit.Port(t)))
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
	cmd        *exec.Cmd
	stdout     lockedBuffer
	stderr     lockedBuffer
	done       chan struct{}
	doneCtx    context.Context
	cancelDone context.CancelFunc
	exitCode   int
	exitSignal syscall.Signal
	logPath    string
}

func (f *processFixture) start(t testing.TB, args ...string) *testProcess {
	t.Helper()
	return f.startWithEnv(t, nil, args...)
}

func (f *processFixture) startWithEnv(t testing.TB, extraEnv []string, args ...string) *testProcess {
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
	if err := cmd.Start(); err != nil {
		p.cancelDone()
		t.Fatalf("start devflow %v: %v", args, err)
	}
	go func() {
		_ = cmd.Wait()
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
	t.Cleanup(func() {
		p.cleanup(t)
	})
	return p
}

func (f *processFixture) startServe(t testing.TB) *testProcess {
	t.Helper()
	return f.start(t, "serve", "--config", f.configPath)
}

func (f *processFixture) startServeReady(t testing.TB) *testProcess {
	t.Helper()
	p := f.startServe(t)
	res := p.waitReady(t, f.readyURL())
	if !res.Ready {
		t.Fatalf("devflow serve exited before becoming ready: %s\nstderr:\n%s",
			exitDescription(res.ExitCode, res.ExitSignal), strings.TrimRight(res.Stderr, "\n"))
	}
	return p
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

func (p *testProcess) cleanup(t testing.TB) {
	pid := p.cmd.Process.Pid
	stopped := p.isDone()
	if !stopped {
		_ = p.cmd.Process.Kill()
		stopped = p.waitDone(processCleanupTimeout)
		if !stopped {
			t.Errorf("stopping devflow subprocess %d did not make it exit within %s", pid, processCleanupTimeout)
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
	if cfg.External.GitHubAPI != defaultFixture.config.GitHubAPI || !strings.HasPrefix(cfg.External.GitHubAPI, "http://127.0.0.1:") {
		t.Errorf("external.github-api = %q, want a local address with no listener", cfg.External.GitHubAPI)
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
