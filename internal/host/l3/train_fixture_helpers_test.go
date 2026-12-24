// Package l3 holds sandbox end-to-end tests driven against the real devflow
// binary. The shared train process fixture runs one devflow serve process with
// train enabled against a test-process writable FakeGitHub and SandboxRepo
// remote bridge, fake gh credentials, MCP sessions and restart/crash hooks.
package l3

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/sandbox"
	"github.com/wangzw/devflow/internal/train"
)

const (
	trainFixtureDefaultTarget         = "main"
	trainFixtureDefaultPollInterval   = time.Hour
	trainFixtureDefaultFailureTimeout = time.Hour
	trainFixtureExternalPollInterval  = time.Hour
	trainFixtureReconcileInterval     = time.Hour
	trainFixtureWaitTimeout           = 15 * time.Second
	trainFixturePollInterval          = 20 * time.Millisecond
	trainFixtureHTTPTimeout           = 30 * time.Second
	trainFixtureRegisterProjectPath   = "/api/v1/projects"
	trainFixtureSessionKeyBytes       = 16
)

// trainFixtureResponse is one HTTP response from the devflow process or its
// FakeGitHub server.
type trainFixtureResponse struct {
	Status int
	Header http.Header
	Body   []byte
}

// DecodeJSON decodes the response body into v and fails t on malformed JSON.
func (r trainFixtureResponse) DecodeJSON(t testing.TB, v any) {
	t.Helper()
	if err := json.Unmarshal(r.Body, v); err != nil {
		t.Fatalf("decoding response body %s: %v", r.Body, err)
	}
}

type trainFixtureProjectConfig struct {
	name    string
	updates []func(*train.Config)
}

type trainFixtureSettings struct {
	trainUpdates   []func(*train.Config)
	projectUpdates map[string]*trainFixtureProjectConfig
	rawTrainConfig *string
	writable       map[string]struct{}
	processEdits   []func(*processConfig)
	waitTimeout    time.Duration
}

// trainFixtureOption configures newTrainFixture.
type trainFixtureOption func(*trainFixtureSettings)

// withTrainConfig adjusts the global effective train configuration written to
// the fixture's config file.
func withTrainConfig(update func(*train.Config)) trainFixtureOption {
	return func(o *trainFixtureSettings) {
		if update != nil {
			o.trainUpdates = append(o.trainUpdates, update)
		}
	}
}

// withTrainProjectConfig adjusts the effective train configuration for one
// project as a train.projects.<owner/repo> override.
func withTrainProjectConfig(project string, update func(*train.Config)) trainFixtureOption {
	return func(o *trainFixtureSettings) {
		if update == nil {
			return
		}
		key := strings.ToLower(project)
		entry := o.projectUpdates[key]
		if entry == nil {
			entry = &trainFixtureProjectConfig{name: project}
			o.projectUpdates[key] = entry
		}
		entry.updates = append(entry.updates, update)
	}
}

// withTrainWritable enables FakeGitHub writes, the SandboxRepo remote bridge
// and writable clone checks for the named projects. Other projects stay
// read-only.
func withTrainWritable(projects ...string) trainFixtureOption {
	return func(o *trainFixtureSettings) {
		for _, project := range projects {
			key := strings.TrimSpace(project)
			if key != "" {
				o.writable[key] = struct{}{}
			}
		}
	}
}

// withTrainRawConfig writes block verbatim as the configuration's train
// section instead of deriving one from train settings; an empty block omits
// the section entirely.
func withTrainRawConfig(block string) trainFixtureOption {
	return func(o *trainFixtureSettings) {
		copied := block
		o.rawTrainConfig = &copied
	}
}

// withTrainProcessConfig adjusts the generated devflow host configuration
// before the fixture writes its config file.
func withTrainProcessConfig(update func(*processConfig)) trainFixtureOption {
	return func(o *trainFixtureSettings) {
		if update != nil {
			o.processEdits = append(o.processEdits, update)
		}
	}
}

// withTrainFixtureTimeout sets the real-time limit for WaitFor, WaitTrainIdle,
// WaitNotification and WaitSegment. A non-positive duration keeps the default.
func withTrainFixtureTimeout(timeout time.Duration) trainFixtureOption {
	return func(o *trainFixtureSettings) {
		if timeout > 0 {
			o.waitTimeout = timeout
		}
	}
}

// trainFixture drives one real devflow process with the train module enabled.
// It embeds the existing processFixture for binary, port, config and process
// management, and adds writable FakeGitHub and SandboxRepo wiring, project
// registration, MCP sessions, HTTP/sync/event helpers and SIGKILL/restart.
type trainFixture struct {
	*processFixture
	t          *testing.T
	env        *sandbox.Env
	client     *http.Client
	wait       time.Duration
	projects   map[string]*sandbox.Repo
	writable   map[string]struct{}
	registered map[string]string

	mu        sync.Mutex
	process   *testProcess
	processes []*testProcess
	started   bool
	db        *sql.DB

	notifyMu       sync.Mutex
	notifySessions map[string]*testkit.FakeSession
}

// newTrainFixture builds the sandbox environment, FakeGitHub server, devflow
// config and process fixture without starting the service. It must be used
// from a sequential test because sandbox.Setup sets process environment
// variables and checks clone read-only invariants at cleanup.
func newTrainFixture(t *testing.T, opts ...trainFixtureOption) *trainFixture {
	t.Helper()
	settings := trainFixtureSettings{
		projectUpdates: map[string]*trainFixtureProjectConfig{},
		writable:       map[string]struct{}{},
		waitTimeout:    trainFixtureWaitTimeout,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&settings)
		}
	}
	base := train.DefaultConfig()
	base.PollInterval = trainFixtureDefaultPollInterval
	base.FailureTimeout = trainFixtureDefaultFailureTimeout
	for _, update := range settings.trainUpdates {
		update(&base)
	}
	resolved := make(map[string]train.Config, len(settings.projectUpdates))
	for _, entry := range settings.projectUpdates {
		cfg := base
		cfg.AllowedTargets = append([]string(nil), base.AllowedTargets...)
		cfg.SelfHostedLabels = append([]string(nil), base.SelfHostedLabels...)
		cfg.MaxConcurrentJobs = cloneTrainFixtureInt(base.MaxConcurrentJobs)
		for _, update := range entry.updates {
			update(&cfg)
		}
		resolved[entry.name] = cfg
	}

	env := sandbox.Setup(t)
	github := fakegithub.New(t, func() time.Time { return time.Now().UTC() })
	proc := newProcessFixture(t, withProcessConfig(func(c *processConfig) {
		c.GitHubAPI = github.URL()
		c.PollInterval = trainFixtureExternalPollInterval
		c.ReconcileInterval = trainFixtureReconcileInterval
		for _, edit := range settings.processEdits {
			edit(c)
		}
	}))
	proc.github = github
	data, err := os.ReadFile(proc.configPath)
	if err != nil {
		t.Fatalf("reading generated config %s: %v", proc.configPath, err)
	}
	updated := append([]byte(nil), data...)
	if settings.rawTrainConfig != nil {
		if block := *settings.rawTrainConfig; block != "" {
			if !strings.HasSuffix(block, "\n") {
				block += "\n"
			}
			updated = append(append(updated, '\n'), []byte(block)...)
		}
	} else {
		trainBlock := trainFixtureYAML(base, resolved)
		updated = append(append(updated, '\n'), []byte(trainBlock)...)
	}
	if err := os.WriteFile(proc.configPath, updated, 0o600); err != nil {
		t.Fatalf("writing train config %s: %v", proc.configPath, err)
	}

	f := &trainFixture{
		processFixture: proc,
		t:              t,
		env:            env,
		client:         &http.Client{Timeout: trainFixtureHTTPTimeout, Transport: &http.Transport{Proxy: nil}},
		wait:           settings.waitTimeout,
		projects:       map[string]*sandbox.Repo{},
		writable:       settings.writable,
		registered:     map[string]string{},
		notifySessions: map[string]*testkit.FakeSession{},
	}
	t.Cleanup(f.closeDB)
	writable := make([]string, 0, len(settings.writable))
	for project := range settings.writable {
		if strings.TrimSpace(project) == "" {
			t.Fatalf("withTrainWritable requires a non-empty project")
		}
		writable = append(writable, project)
	}
	sort.Strings(writable)
	for _, project := range writable {
		f.Repo(project)
	}
	return f
}

func cloneTrainFixtureInt(value *int) *int {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}

func trainFixtureStringList(values []string) string {
	quoted := make([]string, len(values))
	for i, value := range values {
		quoted[i] = strconv.Quote(value)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

func trainFixtureWriteConfigFields(b *strings.Builder, indent string, cfg train.Config) {
	if len(cfg.AllowedTargets) > 0 {
		fmt.Fprintf(b, "%sallowed-targets: %s\n", indent, trainFixtureStringList(cfg.AllowedTargets))
	}
	fmt.Fprintf(b, "%smax-targets: %d\n", indent, cfg.MaxTargets)
	fmt.Fprintf(b, "%strain-capacity: %d\n", indent, cfg.TrainCapacity)
	fmt.Fprintf(b, "%spoll-interval: %s\n", indent, cfg.PollInterval)
	fmt.Fprintf(b, "%sfailure-timeout: %s\n", indent, cfg.FailureTimeout)
	if cfg.MaxConcurrentJobs != nil {
		fmt.Fprintf(b, "%smax-concurrent-jobs: %d\n", indent, *cfg.MaxConcurrentJobs)
	}
	if len(cfg.SelfHostedLabels) > 0 {
		fmt.Fprintf(b, "%sself-hosted-labels: %s\n", indent, trainFixtureStringList(cfg.SelfHostedLabels))
	}
	fmt.Fprintf(b, "%shistory-retention: %s\n", indent, cfg.HistoryRetention)
	fmt.Fprintf(b, "%sevent-retention: %s\n", indent, cfg.EventRetention)
	fmt.Fprintf(b, "%scleanup-interval: %s\n", indent, cfg.CleanupInterval)
}

func trainFixtureYAML(global train.Config, projects map[string]train.Config) string {
	var b strings.Builder
	b.WriteString("train:\n  enabled: true\n")
	trainFixtureWriteConfigFields(&b, "  ", global)
	if len(projects) == 0 {
		return b.String()
	}
	names := make([]string, 0, len(projects))
	for name := range projects {
		names = append(names, name)
	}
	sort.Strings(names)
	b.WriteString("  projects:\n")
	for _, name := range names {
		fmt.Fprintf(&b, "    %s:\n", strconv.Quote(name))
		trainFixtureWriteConfigFields(&b, "      ", projects[name])
	}
	return b.String()
}

func (f *trainFixture) closeDB() {
	f.mu.Lock()
	db := f.db
	f.db = nil
	f.mu.Unlock()
	if db != nil {
		if err := db.Close(); err != nil {
			f.t.Errorf("closing train fixture database: %v", err)
		}
	}
}

// URL returns the base HTTP URL of the devflow process.
func (f *trainFixture) URL() string { return "http://" + f.address }

// GitHub returns the test-process FakeGitHub server.
func (f *trainFixture) GitHub() *fakegithub.Server { return f.github }

// Repo returns the SandboxRepo for project, creating it and registering it
// with FakeGitHub on first use. Projects marked writable link the repository
// as FakeGitHub's remote bridge and allow expected remote-tracking updates;
// other projects stay read-only.
func (f *trainFixture) Repo(project string) *sandbox.Repo {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if repo, ok := f.projects[project]; ok {
		return repo
	}
	repo := f.env.Repo(project)
	_, writable := f.writable[project]
	if writable {
		repo.SetWritable(true)
	}
	f.github.SetRepo(project, f.fakeRepo(project, repo, writable))
	f.projects[project] = repo
	return repo
}

func (f *trainFixture) fakeRepo(project string, repo *sandbox.Repo, writable bool) fakegithub.Repo {
	spec := fakegithub.Repo{Heads: repo.RemoteHeads}
	if details, ok := f.github.RepoDetails(project); ok {
		spec.ID = details.ID
		spec.DefaultBranch = details.DefaultBranch
		spec.Private = details.Private
	}
	if writable {
		spec.WriteEnabled = true
		spec.Remote = repo
	}
	return spec
}

// EnableWrites marks project writable, enables FakeGitHub writes and links its
// SandboxRepo as the remote bridge. It is idempotent and may be called before
// or after Repo.
func (f *trainFixture) EnableWrites(project string) {
	f.t.Helper()
	if strings.TrimSpace(project) == "" {
		f.t.Fatalf("trainFixture.EnableWrites requires a non-empty project")
		return
	}
	f.mu.Lock()
	f.writable[project] = struct{}{}
	repo, exists := f.projects[project]
	f.mu.Unlock()
	if !exists {
		f.Repo(project)
		return
	}
	repo.SetWritable(true)
	f.github.SetRepo(project, f.fakeRepo(project, repo, true))
}

// Writable reports whether project is configured as writable.
func (f *trainFixture) Writable(project string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.writable[project]
	return ok
}

// Start creates the writable SandboxRepo fixtures and starts devflow serve on
// the fixture port and data directory. It may be called once; use Restart to
// start again.
func (f *trainFixture) Start() {
	f.t.Helper()
	f.mu.Lock()
	if f.started {
		f.mu.Unlock()
		f.t.Fatal("trainFixture.Start called more than once")
		return
	}
	f.mu.Unlock()
	p := f.startReadyProcess(f.t, nil, f.initialStartRetryMode(), "devflow serve did not become ready before exiting")
	f.mu.Lock()
	f.started = true
	f.process = p
	f.processes = append(f.processes, p)
	f.mu.Unlock()
}

// Process returns the most recently started devflow process, or nil before
// Start.
func (f *trainFixture) Process() *testProcess {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.process
}

func (f *trainFixture) requireRunning(method string) *testProcess {
	f.t.Helper()
	f.mu.Lock()
	p := f.process
	started := f.started
	f.mu.Unlock()
	if !started || p == nil {
		f.t.Fatalf("trainFixture.%s called before Start", method)
		return nil
	}
	if p.isDone() {
		f.t.Fatalf("trainFixture.%s called after devflow serve exited", method)
		return nil
	}
	return p
}

// Stop sends SIGTERM to the running devflow process and requires a clean exit
// with no unexpected output. Calling it on an already exited process returns
// the zero exitResult.
func (f *trainFixture) Stop() exitResult {
	f.t.Helper()
	p := f.Process()
	if p == nil || p.isDone() {
		return exitResult{}
	}
	res := p.stop(f.t, syscall.SIGTERM)
	if res.Code != 0 || res.Signal != 0 {
		f.t.Fatalf("devflow serve exited with %s, want exit code 0; stderr:\n%s",
			exitDescription(res.Code, res.Signal), strings.TrimRight(res.Stderr, "\n"))
	}
	assertServeOutputClean(f.t, res)
	return res
}

// Kill sends SIGKILL to the running devflow process and waits for it to exit.
// It may be called from a FakeGitHub hook goroutine and reports failures with
// t.Errorf rather than stopping the goroutine.
func (f *trainFixture) Kill() {
	f.t.Helper()
	if err := f.killProcess(); err != nil {
		f.t.Errorf("trainFixture.Kill: %v", err)
	}
}

func (f *trainFixture) killProcess() error {
	p := f.Process()
	if p == nil || p.isDone() {
		return nil
	}
	if err := p.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		if p.isDone() {
			return nil
		}
		return fmt.Errorf("sending SIGKILL to devflow serve pid %d: %w", p.cmd.Process.Pid, err)
	}
	if !p.waitDone(processExitTimeout) {
		return fmt.Errorf("devflow serve pid %d did not exit within %s after SIGKILL", p.cmd.Process.Pid, processExitTimeout)
	}
	return nil
}

// Restart gracefully stops a running process and starts a new devflow serve on
// the same address and data directory. A process already killed or stopped is
// left alone before the new process starts.
func (f *trainFixture) Restart() {
	f.t.Helper()
	f.mu.Lock()
	started := f.started
	f.mu.Unlock()
	if !started {
		f.t.Fatal("trainFixture.Restart called before Start")
		return
	}
	p := f.Process()
	if p != nil && !p.isDone() {
		res := p.stop(f.t, syscall.SIGTERM)
		if res.Code != 0 || res.Signal != 0 {
			f.t.Fatalf("devflow serve exited with %s before restart, want exit code 0; stderr:\n%s",
				exitDescription(res.Code, res.Signal), strings.TrimRight(res.Stderr, "\n"))
		}
		assertServeOutputClean(f.t, res)
	}
	next := f.startReadyProcess(f.t, nil, processStartRetrySameAddress, "devflow serve did not become ready after restart")
	f.mu.Lock()
	f.process = next
	f.processes = append(f.processes, next)
	f.mu.Unlock()
}

// HookKill registers a one-shot FakeGitHub hook that SIGKILLs the devflow
// process when a matching modelled request reaches point. It returns a channel
// closed after the hook has run.
func (f *trainFixture) HookKill(endpoint string, point fakegithub.HookPoint) <-chan struct{} {
	f.t.Helper()
	fired := make(chan struct{})
	var once sync.Once
	f.GitHub().KillAt(endpoint, point, func() {
		once.Do(func() {
			if err := f.killProcess(); err != nil {
				f.t.Errorf("trainFixture.HookKill: %v", err)
			}
			close(fired)
		})
	})
	return fired
}

// HookKillOn registers a one-shot HookBefore hook for endpoint.
func (f *trainFixture) HookKillOn(endpoint string) <-chan struct{} {
	f.t.Helper()
	return f.HookKill(endpoint, fakegithub.HookBefore)
}

// LogText returns the devflow service log text, or an empty string before the
// log exists.
func (f *trainFixture) LogText() string {
	f.t.Helper()
	data, err := os.ReadFile(f.logPath)
	if errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	if err != nil {
		f.t.Fatalf("reading devflow log %s: %v", f.logPath, err)
	}
	return string(data)
}

// AssertNoCredentialLeak fails the test when any response body, service log or
// process stderr contains the sandbox fake gh token.
func (f *trainFixture) AssertNoCredentialLeak(bodies ...[]byte) {
	f.t.Helper()
	texts := map[string]string{"log": f.LogText()}
	for index, body := range bodies {
		texts[fmt.Sprintf("response[%d]", index)] = string(body)
	}
	f.mu.Lock()
	processes := append([]*testProcess(nil), f.processes...)
	f.mu.Unlock()
	for index, p := range processes {
		texts[fmt.Sprintf("stderr[%d]", index)] = p.stderr.String()
	}
	for label, text := range texts {
		if strings.Contains(text, sandbox.Token) {
			f.t.Errorf("trainFixture: %s leaks the sandbox GitHub credential", label)
		}
	}
}

// DB returns a cached read-only connection to the service database. It fails
// the test when the database cannot be opened.
func (f *trainFixture) DB() *sql.DB {
	f.t.Helper()
	f.mu.Lock()
	if f.db != nil {
		db := f.db
		f.mu.Unlock()
		return db
	}
	f.mu.Unlock()
	path := filepath.Join(f.dataDir, "state.db")
	db, err := sql.Open("sqlite", readOnlyDSN(path))
	if err != nil {
		f.t.Fatalf("opening train fixture database %s read-only: %v", path, err)
		return nil
	}
	db.SetMaxOpenConns(1)
	f.mu.Lock()
	if f.db != nil {
		existing := f.db
		f.mu.Unlock()
		_ = db.Close()
		return existing
	}
	f.db = db
	f.mu.Unlock()
	return db
}

func trainFixtureTargetPath(target string) string {
	return url.PathEscape(strings.ReplaceAll(target, "/", "~"))
}

func trainFixtureProjectPath(path, project string) string {
	query := url.Values{}
	query.Set("project", project)
	separator := "?"
	if strings.Contains(path, "?") {
		separator = "&"
	}
	return path + separator + query.Encode()
}

func (f *trainFixture) resolveTarget(project, target string) string {
	if target != "" {
		return target
	}
	f.mu.Lock()
	registered := f.registered[strings.ToLower(project)]
	f.mu.Unlock()
	if registered != "" {
		return registered
	}
	return trainFixtureDefaultTarget
}

// Request performs an HTTP request against the devflow process and fails the
// test on transport or body read errors. headers are applied to the request;
// a non-nil body is JSON-encoded unless it is []byte or string, and
// Content-Type application/json is added when absent.
func (f *trainFixture) Request(method, path string, headers map[string]string, body any) trainFixtureResponse {
	f.t.Helper()
	res, err := f.DoRequest(method, path, headers, body)
	if err != nil {
		f.t.Fatalf("%s %s: %v", method, path, err)
	}
	return res
}

// DoRequest is Request without failing the test on transport or body read
// errors. JSON encoding failures are returned as errors too.
func (f *trainFixture) DoRequest(method, path string, headers map[string]string, body any) (trainFixtureResponse, error) {
	var reader io.Reader
	switch value := body.(type) {
	case nil:
	case []byte:
		reader = bytes.NewReader(value)
	case string:
		reader = strings.NewReader(value)
	default:
		raw, err := json.Marshal(value)
		if err != nil {
			return trainFixtureResponse{}, fmt.Errorf("encoding %s %s body: %w", method, path, err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, f.URL()+path, reader)
	if err != nil {
		return trainFixtureResponse{}, fmt.Errorf("building %s %s: %w", method, path, err)
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	if body != nil && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := f.client.Do(req)
	if err != nil {
		return trainFixtureResponse{}, err
	}
	raw, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil {
		return trainFixtureResponse{Status: resp.StatusCode}, fmt.Errorf("reading %s %s response: %w", method, path, readErr)
	}
	if closeErr != nil {
		return trainFixtureResponse{Status: resp.StatusCode}, fmt.Errorf("closing %s %s response: %w", method, path, closeErr)
	}
	return trainFixtureResponse{
		Status: resp.StatusCode,
		Header: resp.Header.Clone(),
		Body:   raw,
	}, nil
}

// MCPRequest posts a raw JSON-RPC request to the devflow /mcp endpoint.
func (f *trainFixture) MCPRequest(body map[string]any, sessionKey string, headers map[string]string) trainFixtureResponse {
	f.t.Helper()
	merged := map[string]string{}
	add := func(name, value string) {
		merged[http.CanonicalHeaderKey(name)] = value
	}
	add("Content-Type", "application/json")
	add("Accept", "application/json, text/event-stream")
	add("MCP-Protocol-Version", "2025-11-25")
	if sessionKey != "" {
		add("Devflow-Session", sessionKey)
	}
	for name, value := range headers {
		add(name, value)
	}
	return f.Request(http.MethodPost, "/mcp", merged, body)
}

// MCPCall sends one raw JSON-RPC call and returns the result payload, failing
// the test on a non-200 answer or JSON-RPC error.
func (f *trainFixture) MCPCall(method string, params any, sessionKey string) json.RawMessage {
	f.t.Helper()
	body := map[string]any{"jsonrpc": "2.0", "id": 1, "method": method}
	if params != nil {
		body["params"] = params
	}
	res := f.MCPRequest(body, sessionKey, nil)
	if res.Status != http.StatusOK {
		f.t.Fatalf("POST /mcp %s answered %d, want 200; body %s", method, res.Status, res.Body)
	}
	var envelope struct {
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(res.Body, &envelope); err != nil {
		f.t.Fatalf("decoding JSON-RPC envelope %s: %v", res.Body, err)
	}
	if len(envelope.Error) > 0 && string(envelope.Error) != "null" {
		f.t.Fatalf("JSON-RPC error for %s: %s", method, envelope.Error)
	}
	return envelope.Result
}

func newTrainFixtureSessionKey(t *testing.T) string {
	t.Helper()
	buf := make([]byte, trainFixtureSessionKeyBytes)
	if _, err := rand.Read(buf); err != nil {
		t.Fatalf("generating session key: %v", err)
	}
	return hex.EncodeToString(buf)
}

// Connect returns a FakeSession with key connected to the devflow process and
// registers its exit as test cleanup.
func (f *trainFixture) Connect(key string) *testkit.FakeSession {
	f.t.Helper()
	session := testkit.Connect(f.t, f.URL(), key)
	f.t.Cleanup(session.Exit)
	return session
}

// Session generates a session key, connects a FakeSession and registers name
// with the running service. A non-empty project binds the session's default
// project and directory to that project's SandboxRepo.
func (f *trainFixture) Session(project, name string) *testkit.FakeSession {
	f.t.Helper()
	session := f.Connect(newTrainFixtureSessionKey(f.t))
	args := map[string]any{"name": name, "takeover": true}
	if project != "" {
		args["project"] = project
		args["directory"] = f.Repo(project).Path()
	}
	session.Do(f.t, "session.register", args, nil)
	return session
}

// Register registers project's SandboxRepo clone with the running service via
// POST /api/v1/projects, optionally naming its target branch, and records the
// returned target for helpers that omit a target.
func (f *trainFixture) Register(project string, target ...string) {
	f.t.Helper()
	if len(target) > 1 {
		f.t.Fatalf("trainFixture.Register accepts at most one target branch, got %d", len(target))
		return
	}
	f.requireRunning("Register")
	repo := f.Repo(project)
	body := map[string]any{"path": repo.Path()}
	if len(target) == 1 {
		body["target"] = target[0]
	}
	res := f.Request(http.MethodPost, trainFixtureRegisterProjectPath, nil, body)
	if res.Status != http.StatusOK {
		f.t.Fatalf("registering project %q answered %d: %s", project, res.Status, res.Body)
		return
	}
	var reply struct {
		Name   string `json:"name"`
		Target string `json:"target"`
	}
	res.DecodeJSON(f.t, &reply)
	if reply.Name == "" || !strings.EqualFold(reply.Name, project) {
		f.t.Fatalf("registering project %q returned name %q", project, reply.Name)
	}
	if reply.Target == "" {
		f.t.Fatalf("registering project %q returned an empty target", project)
	}
	if len(target) == 1 && reply.Target != target[0] {
		f.t.Fatalf("registering project %q returned target %q, want %q", project, reply.Target, target[0])
	}
	f.mu.Lock()
	f.registered[strings.ToLower(project)] = reply.Target
	f.mu.Unlock()
}

// Target returns the target recorded for project by Register, or main.
func (f *trainFixture) Target(project string) string {
	return f.resolveTarget(project, "")
}

// Status fetches train.status for project and target through the HTTP API. An
// empty target uses the registered target or main.
func (f *trainFixture) Status(project, target string) train.StatusResponse {
	f.t.Helper()
	target = f.resolveTarget(project, target)
	path := trainFixtureProjectPath("/api/v1/trains/targets/"+trainFixtureTargetPath(target)+"/status", project)
	res := f.Request(http.MethodGet, path, nil, nil)
	if res.Status != http.StatusOK {
		f.t.Fatalf("train.status %s/%s answered %d: %s", project, target, res.Status, res.Body)
	}
	var out train.StatusResponse
	res.DecodeJSON(f.t, &out)
	return out
}

// Config fetches train.config for project through the HTTP API.
func (f *trainFixture) Config(project string) train.ConfigResponse {
	f.t.Helper()
	res := f.Request(http.MethodGet, trainFixtureProjectPath("/api/v1/trains/config", project), nil, nil)
	if res.Status != http.StatusOK {
		f.t.Fatalf("train.config %s answered %d: %s", project, res.Status, res.Body)
	}
	var out train.ConfigResponse
	res.DecodeJSON(f.t, &out)
	return out
}

// trainFixtureChangePage mirrors the subset of observe.changes used by the
// train fixture event helpers.
type trainFixtureChangePage struct {
	Schema     string               `json:"schema"`
	Cursor     int64                `json:"cursor"`
	NextCursor int64                `json:"next_cursor"`
	HasMore    bool                 `json:"has_more"`
	Events     []trainFixtureChange `json:"events"`
}

// trainFixtureChange is one observe.changes event.
type trainFixtureChange struct {
	Cursor    int64          `json:"cursor"`
	Type      string         `json:"type"`
	At        time.Time      `json:"at"`
	Target    string         `json:"target"`
	SegmentID *int64         `json:"segment_id"`
	Known     bool           `json:"known"`
	Payload   map[string]any `json:"payload"`
}

// event reconstructs the train.Event shape from the observe change envelope
// and payload.
func (c trainFixtureChange) event(t *testing.T) train.Event {
	t.Helper()
	fields := make(map[string]any, len(c.Payload)+5)
	for key, value := range c.Payload {
		fields[key] = value
	}
	fields["id"] = c.Cursor
	fields["type"] = c.Type
	fields["at"] = c.At
	fields["target"] = c.Target
	if c.SegmentID != nil {
		fields["segment_id"] = *c.SegmentID
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encoding observe change %d: %v", c.Cursor, err)
	}
	var event train.Event
	if err := json.Unmarshal(raw, &event); err != nil {
		t.Fatalf("decoding observe change %d as train event: %v", c.Cursor, err)
	}
	return event
}

// observeChanges fetches one observe.changes page for project and target.
func (f *trainFixture) observeChanges(project, target string, cursor *int64, wait time.Duration) trainFixtureChangePage {
	f.t.Helper()
	query := url.Values{}
	query.Set("project", project)
	if cursor != nil {
		query.Set("cursor", strconv.FormatInt(*cursor, 10))
	}
	if wait > 0 {
		query.Set("wait", strconv.Itoa(int(wait/time.Second)))
	}
	path := "/api/v1/observe/trains/" + trainFixtureTargetPath(target) + "/changes?" + query.Encode()
	res := f.Request(http.MethodGet, path, nil, nil)
	if res.Status != http.StatusOK {
		f.t.Fatalf("observe.changes %s/%s answered %d: %s", project, target, res.Status, res.Body)
	}
	var out trainFixtureChangePage
	res.DecodeJSON(f.t, &out)
	if out.Schema != "devflow.observe.changes/v1" {
		f.t.Fatalf("observe.changes %s/%s schema = %q", project, target, out.Schema)
	}
	return out
}

// EventCursor fetches the target's current cursor through observe.train.
func (f *trainFixture) EventCursor(project, target string) int64 {
	f.t.Helper()
	target = f.resolveTarget(project, target)
	path := trainFixtureProjectPath("/api/v1/observe/trains/"+trainFixtureTargetPath(target), project)
	res := f.Request(http.MethodGet, path, nil, nil)
	if res.Status != http.StatusOK {
		f.t.Fatalf("observe.train %s/%s answered %d: %s", project, target, res.Status, res.Body)
	}
	var view struct {
		Schema string `json:"schema"`
		Target string `json:"target"`
		Cursor int64  `json:"cursor"`
	}
	res.DecodeJSON(f.t, &view)
	if view.Schema != "devflow.observe.train/v1" || view.Target != target {
		f.t.Fatalf("observe.train %s/%s returned schema %q target %q", project, target, view.Schema, view.Target)
	}
	return view.Cursor
}

// Segment fetches train.segment for project and segment id through the HTTP API.
func (f *trainFixture) Segment(project string, id int64) train.SegmentResponse {
	f.t.Helper()
	path := trainFixtureProjectPath("/api/v1/trains/segments/"+strconv.FormatInt(id, 10), project)
	res := f.Request(http.MethodGet, path, nil, nil)
	if res.Status != http.StatusOK {
		f.t.Fatalf("train.segment %s/%d answered %d: %s", project, id, res.Status, res.Body)
	}
	var out train.SegmentResponse
	res.DecodeJSON(f.t, &out)
	return out
}

// Events fetches retained events for project and target through
// observe.changes, paging as needed. A non-positive limit uses 1000.
func (f *trainFixture) Events(project, target string, since int64, limit int) train.EventsPage {
	f.t.Helper()
	target = f.resolveTarget(project, target)
	if limit <= 0 {
		limit = 1000
	}
	out := train.EventsPage{Events: []train.Event{}, NextCursor: since}
	cursor := since
	for {
		page := f.observeChanges(project, target, &cursor, 0)
		for _, change := range page.Events {
			if len(out.Events) >= limit {
				out.HasMore = true
				return out
			}
			out.Events = append(out.Events, change.event(f.t))
			out.NextCursor = change.Cursor
		}
		if page.HasMore {
			if len(out.Events) >= limit {
				out.HasMore = true
				return out
			}
			if page.NextCursor <= cursor && len(page.Events) == 0 {
				f.t.Fatalf("observe.changes cursor did not advance: cursor=%d next=%d", cursor, page.NextCursor)
			}
			cursor = page.NextCursor
			continue
		}
		out.NextCursor = page.NextCursor
		return out
	}
}

// NotifySession returns a FakeSession registered with project that owns a
// ledger task, so target-level notifications reach it through ledger Owners.
// Segment-level notifications go only to the matching segment's unit owner or
// assignee, or to its submitter session (ev.SegmentSessionID). It must be
// called before the action whose notification is awaited.
func (f *trainFixture) NotifySession(project string) *testkit.FakeSession {
	f.t.Helper()
	f.notifyMu.Lock()
	defer f.notifyMu.Unlock()
	if session := f.notifySessions[project]; session != nil {
		return session
	}
	name := "notify-watcher-" + strings.NewReplacer("/", "-", "~", "-").Replace(strings.ToLower(project))
	session := f.Session(project, name)
	var created struct {
		Items []struct {
			ID int64 `json:"id"`
		} `json:"items"`
	}
	session.Do(f.t, "ledger.create", map[string]any{
		"project": project,
		"items":   []map[string]any{{"kind": "task", "title": "Notification observer"}},
	}, &created)
	if len(created.Items) != 1 || created.Items[0].ID == 0 {
		f.t.Fatalf("ledger.create for notification session %q returned %+v, want one task with an id", name, created)
	}
	f.notifySessions[project] = session
	return session
}

// WaitNotification polls session's notify.events after *after until a
// notification matches pred and returns it. It advances *after to the last
// consumed notification number so later waits resume after the match.
func (f *trainFixture) WaitNotification(session *testkit.FakeSession, after *int64, what string, pred func(testkit.Notification) bool) testkit.Notification {
	f.t.Helper()
	if session == nil {
		f.t.Fatalf("trainFixture.WaitNotification requires a session")
		return testkit.Notification{}
	}
	if after == nil {
		f.t.Fatalf("trainFixture.WaitNotification requires an after cursor")
		return testkit.Notification{}
	}
	if pred == nil {
		f.t.Fatalf("trainFixture.WaitNotification requires a predicate")
		return testkit.Notification{}
	}
	deadline := time.Now().Add(f.wait)
	for {
		list := session.Notifications(*after)
		if len(list.Notifications) > 0 {
			for _, notification := range list.Notifications {
				if pred(notification) {
					*after = notification.Number
					return notification
				}
			}
			if list.Last > *after {
				*after = list.Last
			}
			if list.More {
				if !time.Now().Before(deadline) {
					f.t.Fatalf("timed out after %s waiting for %s notification; last=%d", f.wait, what, *after)
					return testkit.Notification{}
				}
				continue
			}
		}
		if !time.Now().Before(deadline) {
			f.t.Fatalf("timed out after %s waiting for %s notification; last=%d", f.wait, what, *after)
			return testkit.Notification{}
		}
		time.Sleep(trainFixturePollInterval)
	}
}

// trainNotificationForTarget reports whether n is a train notification of
// event for project and target.
func trainNotificationForTarget(n testkit.Notification, project, target, event string) bool {
	return n.Project == project && n.Event == event && n.Train != nil && n.Train.Target == target
}

// SegmentForNotification fetches train.segment for the segment id carried by
// the notification's train metadata.
func (f *trainFixture) SegmentForNotification(project string, notification testkit.Notification) train.SegmentResponse {
	f.t.Helper()
	if notification.Train == nil || notification.Train.SegmentID == nil {
		f.t.Fatalf("notification %d (%s) has no train segment id", notification.Number, notification.Event)
		return train.SegmentResponse{}
	}
	return f.Segment(project, *notification.Train.SegmentID)
}

// EventForNotification fetches the observe.changes event named by the
// notification's train event id.
func (f *trainFixture) EventForNotification(project string, notification testkit.Notification) train.Event {
	f.t.Helper()
	if notification.Train == nil || notification.Train.EventID <= 0 {
		f.t.Fatalf("notification %d (%s) has no train event id", notification.Number, notification.Event)
		return train.Event{}
	}
	event := f.Event(project, notification.Train.Target, notification.Train.EventID)
	if event.ID != notification.Train.EventID {
		f.t.Fatalf("event %d for notification %d (%s) has id %d", notification.Train.EventID, notification.Number, notification.Event, event.ID)
	}
	return event
}

// Event fetches one event for project and target through observe.changes.
func (f *trainFixture) Event(project, target string, id int64) train.Event {
	f.t.Helper()
	var since int64
	for {
		page := f.Events(project, target, since, 1000)
		for _, event := range page.Events {
			if event.ID == id {
				return event
			}
		}
		if !page.HasMore {
			break
		}
		if page.NextCursor <= since {
			f.t.Fatalf("observe.changes cursor did not advance: since=%d next=%d", since, page.NextCursor)
			return train.Event{}
		}
		since = page.NextCursor
	}
	f.t.Fatalf("train event %d for %s/%s not found in observe.changes", id, project, target)
	return train.Event{}
}

// WaitSegment polls train.segment until pred accepts the segment or the
// fixture timeout expires.
func (f *trainFixture) WaitSegment(project string, id int64, what string, pred func(train.SegmentResponse) bool) train.SegmentResponse {
	f.t.Helper()
	if pred == nil {
		f.t.Fatalf("trainFixture.WaitSegment requires a predicate")
		return train.SegmentResponse{}
	}
	var got train.SegmentResponse
	f.WaitFor(fmt.Sprintf("segment %d %s", id, what), func() bool {
		got = f.Segment(project, id)
		return pred(got)
	})
	return got
}

// WaitFor waits until cond returns true or the fixture timeout expires.
func (f *trainFixture) WaitFor(what string, cond func() bool) {
	f.t.Helper()
	if cond == nil {
		f.t.Fatalf("trainFixture.WaitFor requires a condition")
		return
	}
	deadline := time.Now().Add(f.wait)
	for {
		if cond() {
			return
		}
		if !time.Now().Before(deadline) {
			f.t.Fatalf("timed out after %s waiting for %s", f.wait, what)
			return
		}
		time.Sleep(trainFixturePollInterval)
	}
}

// WaitTrainIdle waits until the service has no pending train actions. Call it
// after a sync or other operation that enqueues train work.
func (f *trainFixture) WaitTrainIdle() {
	f.t.Helper()
	deadline := time.Now().Add(f.wait)
	db := f.DB()
	var last int
	var lastErr error
	for {
		if p := f.Process(); p != nil && p.isDone() {
			f.t.Fatalf("devflow serve exited before train idle; stderr:\n%s", strings.TrimRight(p.stderr.String(), "\n"))
			return
		}
		var pending int
		err := db.QueryRow(`SELECT COUNT(*) FROM train_actions WHERE status = 'pending'`).Scan(&pending)
		if err != nil {
			lastErr = err
		} else {
			lastErr = nil
			last = pending
			if pending == 0 {
				return
			}
		}
		if !time.Now().Before(deadline) {
			f.t.Fatalf("timed out after %s waiting for train idle: %d pending actions (last error: %v)", f.wait, last, lastErr)
			return
		}
		time.Sleep(trainFixturePollInterval)
	}
}

// SyncTrain posts train.sync for project and target and waits for train idle.
// An empty target uses the registered target or main.
func (f *trainFixture) SyncTrain(project, target string) train.SyncResponse {
	f.t.Helper()
	f.requireRunning("SyncTrain")
	target = f.resolveTarget(project, target)
	path := trainFixtureProjectPath("/api/v1/trains/targets/"+trainFixtureTargetPath(target)+"/sync", project)
	res := f.Request(http.MethodPost, path, nil, nil)
	if res.Status != http.StatusOK {
		f.t.Fatalf("train.sync %s/%s answered %d: %s", project, target, res.Status, res.Body)
	}
	var out train.SyncResponse
	res.DecodeJSON(f.t, &out)
	f.WaitTrainIdle()
	return out
}

// AssertCloneClean verifies that project's SandboxRepo clone has no changes
// outside the sandbox allowances. Call it after WaitTrainIdle or Stop; the
// sandbox cleanup also checks every clone when the test ends.
func (f *trainFixture) AssertCloneClean(project string) {
	f.t.Helper()
	repo := f.Repo(project)
	repo.Edit(repo.Path(), func() {})
}
