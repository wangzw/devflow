package evals

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const (
	launchTestAPIKeySentinel = "sentinel-anthropic-api-key"
	launchTestOAuthSentinel  = "sentinel-claude-oauth-token"
	launchTestGHLeak         = "runner-gh-secret"
	launchTestGitAuthor      = "sentinel-git-author"
	launchTestGitAskpass     = "sentinel-git-askpass"
)

var launchTestSandboxGitEnv = map[string]string{
	"GIT_ALLOW_PROTOCOL":      "file",
	"GIT_CEILING_DIRECTORIES": "/sandbox/ceiling",
	"GIT_CONFIG_GLOBAL":       "/sandbox/gitconfig",
	"GIT_CONFIG_NOSYSTEM":     "1",
	"GIT_TEMPLATE_DIR":        "/sandbox/templates",
}

type launchTestCapture struct {
	Args      []string          `json:"args"`
	Env       map[string]string `json:"env"`
	EnvOutput string            `json:"env_output,omitempty"`
	Mode      string            `json:"mode"`
	Name      string            `json:"name"`
	Scenario  string            `json:"scenario"`
	SessionID string            `json:"session_id"`
	Suffix    string            `json:"suffix"`
	CloneDir  string            `json:"clone_dir"`
	Model     string            `json:"model"`
	Tools     []string          `json:"tools"`
	Inputs    []launchTestInput `json:"inputs"`
	Extra     map[string]any    `json:"extra,omitempty"`
}

type launchTestInput struct {
	From string `json:"from"`
	Text string `json:"text"`
}

func launchTestSetRunnerEnv(t *testing.T) {
	t.Helper()
	t.Setenv("ANTHROPIC_API_KEY", launchTestAPIKeySentinel)
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", launchTestOAuthSentinel)
	t.Setenv("GH_TOKEN", launchTestGHLeak)
	t.Setenv("SSH_AUTH_SOCK", "/runner/ssh.sock")
	t.Setenv("HOME", "/runner/real-home")
	t.Setenv("GIT_AUTHOR_NAME", launchTestGitAuthor)
	t.Setenv("GIT_ASKPASS", launchTestGitAskpass)
	t.Setenv("EVALS_PARENT_LEAK", "leak-value")
	for key, value := range launchTestSandboxGitEnv {
		t.Setenv(key, value)
	}
}

type launchTestFixture struct {
	opts       LaunchOptions
	tempDir    string
	cloneDir   string
	fakeGHDir  string
	developDir string
	skillDir   string
}

func launchTestCaptureDemo(d Demo) {
	info := currentFakeLaunch()
	capture := launchTestCaptureFromInfo(info)
	from, text := d.Recv()
	capture.Inputs = append(capture.Inputs, launchTestInput{From: from, Text: text})
	capture.EnvOutput = d.Bash("env")
	launchTestWriteJSON(launchTestCaptureFile(info.Scenario), capture)
	for {
		from, text = d.Recv()
		if from == "" && text == "" {
			return
		}
		capture.Inputs = append(capture.Inputs, launchTestInput{From: from, Text: text})
		launchTestWriteJSON(launchTestCaptureFile(info.Scenario), capture)
	}
}

func launchTestBlockDemo(Demo) {
	info := currentFakeLaunch()
	ready := filepath.Join(filepath.Dir(os.Getenv("HOME")), "ready-"+sessionEncodeKey(info.Name)+".json")
	launchTestWriteJSON(ready, info)
	select {}
}

func launchTestCaptureFromInfo(info fakeLaunchInfo) launchTestCapture {
	env := make(map[string]string, len(info.Env))
	for key, value := range info.Env {
		env[key] = value
	}
	return launchTestCapture{
		Args:      append([]string(nil), info.Args...),
		Env:       env,
		Mode:      info.Mode,
		Name:      info.Name,
		Scenario:  info.Scenario,
		SessionID: info.SessionID,
		Suffix:    info.Suffix,
		CloneDir:  info.CloneDir,
		Model:     info.Model,
		Tools:     append([]string(nil), info.Tools...),
	}
}

func launchTestCaptureFile(scenario string) string {
	home := os.Getenv("HOME")
	return filepath.Join(filepath.Dir(home), "capture-"+scenario+".json")
}

func launchTestWriteJSON(path string, value any) {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		panic(fmt.Sprintf("encoding test capture: %v", err))
	}
	tmp := fmt.Sprintf("%s.tmp-%d-%d", path, os.Getpid(), time.Now().UnixNano())
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		panic(fmt.Sprintf("writing test capture: %v", err))
	}
	if err := os.Rename(tmp, path); err != nil {
		panic(fmt.Sprintf("replacing test capture: %v", err))
	}
}

func launchTestNewFixture(t *testing.T, scenario string) *launchTestFixture {
	t.Helper()
	skillDir, err := filepath.Abs("../../../skills/devflow-workflow")
	if err != nil {
		t.Fatalf("resolving skill dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(skillDir, "scripts", "cr.sh")); err != nil {
		t.Fatalf("skill dir %s lacks cr.sh: %v", skillDir, err)
	}
	tempDir := t.TempDir()
	cloneDir := filepath.Join(tempDir, "clone")
	if err := os.MkdirAll(cloneDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeGHDir := filepath.Join(tempDir, "fake-gh")
	if err := os.MkdirAll(fakeGHDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ghPath := filepath.Join(fakeGHDir, "gh")
	if err := os.WriteFile(ghPath, []byte("#!/bin/sh\nprintf 'fake gh\\n'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	developDir := filepath.Join(tempDir, "develop-convention")
	if err := os.MkdirAll(developDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(developDir, "SKILL.md"), []byte("# develop-convention\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.WriteHeader(http.StatusOK)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(server.Close)
	opts := LaunchOptions{
		SkillDir:             skillDir,
		CloneDir:             cloneDir,
		DevflowURL:           server.URL,
		TrainURL:             server.URL + "/mcp",
		TempDir:              tempDir,
		FakeGHDir:            fakeGHDir,
		DevelopConventionDir: developDir,
		Suffix:               "k7f2",
		Scenario:             scenario,
		Model:                "test-model",
		MaxBudgetUSD:         2.5,
	}
	return &launchTestFixture{
		opts:       opts,
		tempDir:    tempDir,
		cloneDir:   cloneDir,
		fakeGHDir:  fakeGHDir,
		developDir: developDir,
		skillDir:   skillDir,
	}
}

func launchTestWaitCapture(t *testing.T, tempDir, scenario string, timeout time.Duration, ready func(launchTestCapture) bool) launchTestCapture {
	t.Helper()
	path := filepath.Join(tempDir, "capture-"+scenario+".json")
	deadline := time.Now().Add(timeout)
	var lastErr error
	for {
		data, err := os.ReadFile(path)
		if err == nil {
			var capture launchTestCapture
			if err = json.Unmarshal(data, &capture); err == nil && ready(capture) {
				return capture
			}
			lastErr = err
		} else {
			lastErr = err
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for capture %s: %v", path, lastErr)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func launchTestWaitFile(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", path)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func launchTestFlagValues(args []string, flag string) ([]string, bool) {
	for i := 0; i < len(args); i++ {
		if args[i] == flag {
			var values []string
			for j := i + 1; j < len(args) && !strings.HasPrefix(args[j], "-"); j++ {
				values = append(values, args[j])
			}
			return values, true
		}
		if strings.HasPrefix(args[i], flag+"=") {
			return []string{strings.TrimPrefix(args[i], flag+"=")}, true
		}
	}
	return nil, false
}

func launchTestOneFlagValue(t *testing.T, args []string, flag string) string {
	t.Helper()
	values, ok := launchTestFlagValues(args, flag)
	if !ok || len(values) != 1 {
		t.Fatalf("%s values = %q (present %v), want one value in args %q", flag, values, ok, args)
	}
	return values[0]
}

func launchTestLinesText(lines []Line) string {
	var builder strings.Builder
	for _, line := range lines {
		builder.Write(line.Text)
		builder.WriteByte('\n')
	}
	return builder.String()
}

func launchTestHasToken(args []string, token string) bool {
	for _, arg := range args {
		if arg == token {
			return true
		}
	}
	return false
}

func launchTestAssertArgs(t *testing.T, args []string, f *launchTestFixture, nameFlag, nameValue string) {
	t.Helper()
	if !launchTestHasToken(args, "--print") || !launchTestHasToken(args, "--verbose") {
		t.Fatalf("args lack --print or --verbose: %q", args)
	}
	if got := launchTestOneFlagValue(t, args, "--input-format"); got != "stream-json" {
		t.Errorf("--input-format = %q", got)
	}
	if got := launchTestOneFlagValue(t, args, "--output-format"); got != "stream-json" {
		t.Errorf("--output-format = %q", got)
	}
	if got := launchTestOneFlagValue(t, args, "--model"); got != "test-model" {
		t.Errorf("--model = %q", got)
	}
	if got := launchTestOneFlagValue(t, args, "--max-budget-usd"); got != "2.5" {
		t.Errorf("--max-budget-usd = %q", got)
	}
	if got := launchTestOneFlagValue(t, args, "--permission-mode"); got != "dontAsk" {
		t.Errorf("--permission-mode = %q", got)
	}
	if got := launchTestOneFlagValue(t, args, "--permission-prompts"); got != "none" {
		t.Errorf("--permission-prompts = %q", got)
	}
	if got := launchTestOneFlagValue(t, args, nameFlag); got != nameValue {
		t.Errorf("%s = %q, want %q", nameFlag, got, nameValue)
	}
	mcpValues, ok := launchTestFlagValues(args, "--mcp-config")
	if !ok || len(mcpValues) != 2 {
		t.Fatalf("--mcp-config values = %q (present %v), want two values", mcpValues, ok)
	}
	if want := filepath.Join(f.skillDir, "assets", "mcp.json"); mcpValues[0] != want {
		t.Errorf("first --mcp-config = %q, want %q", mcpValues[0], want)
	}
	if want := filepath.Join(f.tempDir, "claude-config", sessionMergeTrainMCPFile); mcpValues[1] != want {
		t.Errorf("second --mcp-config = %q, want %q", mcpValues[1], want)
	}
	if launchTestHasToken(args, "--") {
		t.Errorf("args still contain --: %q", args)
	}
	for _, arg := range args {
		if strings.Contains(arg, "This is a new session") || strings.Contains(arg, "This is a resumed session") {
			t.Errorf("opening prompt was left in args: %q", arg)
		}
	}
}

func launchTestAssertEnvironment(t *testing.T, capture launchTestCapture, f *launchTestFixture) {
	t.Helper()
	env := capture.Env
	path := env["PATH"]
	if path == "" || strings.Split(path, ":")[0] != f.fakeGHDir {
		t.Errorf("PATH = %q, want fake gh dir %q first", path, f.fakeGHDir)
	}
	if want := filepath.Join(f.tempDir, "home"); env["HOME"] != want {
		t.Errorf("HOME = %q, want %q", env["HOME"], want)
	}
	if env["HOME"] == "/runner/real-home" {
		t.Errorf("real HOME leaked into session environment")
	}
	if want := filepath.Join(f.tempDir, "claude-config"); env["CLAUDE_CONFIG_DIR"] != want {
		t.Errorf("CLAUDE_CONFIG_DIR = %q, want %q", env["CLAUDE_CONFIG_DIR"], want)
	}
	if env["DEVFLOW_URL"] != f.opts.DevflowURL {
		t.Errorf("DEVFLOW_URL = %q, want %q", env["DEVFLOW_URL"], f.opts.DevflowURL)
	}
	for key, want := range launchTestSandboxGitEnv {
		if got := env[key]; got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	for _, key := range []string{"GIT_AUTHOR_DATE", "GIT_COMMITTER_DATE"} {
		if got := env[key]; got != sessionFixedGitDate {
			t.Errorf("%s = %q, want fixed date %q", key, got, sessionFixedGitDate)
		}
	}
	for key := range env {
		if strings.HasPrefix(key, "GIT_") && !sessionSandboxGitEnv(key) &&
			key != "GIT_AUTHOR_DATE" && key != "GIT_COMMITTER_DATE" {
			t.Errorf("session environment contains non-sandbox %s=%q", key, env[key])
		}
	}
	for _, forbidden := range []string{"ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN", "GH_TOKEN", "GITHUB_TOKEN", "SSH_AUTH_SOCK", "EVALS_PARENT_LEAK"} {
		if value, exists := env[forbidden]; exists {
			t.Errorf("session environment contains %s=%q", forbidden, value)
		}
	}
	for _, sentinel := range []string{launchTestAPIKeySentinel, launchTestOAuthSentinel, launchTestGHLeak, launchTestGitAuthor, launchTestGitAskpass} {
		if strings.Contains(capture.EnvOutput, sentinel) {
			t.Errorf("env output contains sentinel %q:\n%s", sentinel, capture.EnvOutput)
		}
		for key, value := range env {
			if strings.Contains(value, sentinel) {
				t.Errorf("session environment %s=%q contains sentinel %q", key, value, sentinel)
			}
		}
	}
	sessionKey := env["DEVFLOW_SESSION"]
	if len(sessionKey) != 32 {
		t.Errorf("DEVFLOW_SESSION = %q, want 32 hex characters", sessionKey)
	}
	for _, ch := range sessionKey {
		if !strings.ContainsRune("0123456789abcdef", ch) {
			t.Errorf("DEVFLOW_SESSION = %q is not lowercase hex", sessionKey)
			break
		}
	}
}

func launchTestAssertConfigDir(t *testing.T, f *launchTestFixture, secrets ...string) {
	t.Helper()
	configDir := filepath.Join(f.tempDir, "claude-config")
	data, err := os.ReadFile(filepath.Join(configDir, sessionSettingsFile))
	if err != nil {
		t.Fatalf("reading settings: %v", err)
	}
	var settings struct {
		Permissions struct {
			Allow []string `json:"allow"`
		} `json:"permissions"`
		CrossSessionInbound string `json:"crossSessionInbound"`
	}
	if unmarshalErr := json.Unmarshal(data, &settings); unmarshalErr != nil {
		t.Fatalf("decoding settings: %v\n%s", unmarshalErr, data)
	}
	if settings.CrossSessionInbound != "accept" {
		t.Errorf("crossSessionInbound = %q, want accept", settings.CrossSessionInbound)
	}
	wantAllow := []string{
		"Bash", "Read", "Write", "Edit", "Agent", "Skill", "SendMessage",
		"ListAgents", "CronCreate", "CronList", "CronDelete", "mcp__merge-train",
	}
	allowed := map[string]bool{}
	for _, item := range settings.Permissions.Allow {
		allowed[item] = true
	}
	for _, want := range wantAllow {
		if !allowed[want] {
			t.Errorf("settings allow list lacks %q: %q", want, settings.Permissions.Allow)
		}
	}
	link := filepath.Join(configDir, sessionSkillsDir, sessionDevelopLink)
	target, err := os.Readlink(link)
	if err != nil {
		t.Fatalf("reading develop-convention link: %v", err)
	}
	if target != f.developDir {
		t.Errorf("develop-convention link = %q, want %q", target, f.developDir)
	}
	extraData, err := os.ReadFile(filepath.Join(configDir, sessionMergeTrainMCPFile))
	if err != nil {
		t.Fatalf("reading merge-train MCP config: %v", err)
	}
	var extra struct {
		MCPServers map[string]struct {
			URL string `json:"url"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(extraData, &extra); err != nil {
		t.Fatalf("decoding merge-train MCP config: %v\n%s", err, extraData)
	}
	if extra.MCPServers["merge-train"].URL != f.opts.TrainURL {
		t.Errorf("merge-train MCP URL = %q, want %q", extra.MCPServers["merge-train"].URL, f.opts.TrainURL)
	}
	if len(secrets) > 0 {
		err := filepath.WalkDir(configDir, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
				return nil
			}
			content, readErr := os.ReadFile(path)
			if readErr != nil {
				return readErr
			}
			for _, secret := range secrets {
				if secret != "" && bytes.Contains(content, []byte(secret)) {
					t.Errorf("config file %s contains the auth secret", path)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walking config dir: %v", err)
		}
	}
}

type launchTestSyncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *launchTestSyncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *launchTestSyncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type launchTestReader struct {
	mu     sync.Mutex
	lines  []Line
	stderr launchTestSyncBuffer
	update chan struct{}
	done   chan struct{}
}

func launchTestReadSession(t *testing.T, s *Session) *launchTestReader {
	t.Helper()
	reader := &launchTestReader{
		update: make(chan struct{}, 1),
		done:   make(chan struct{}),
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		scanner := bufio.NewScanner(s.Stdout())
		scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
		for scanner.Scan() {
			line := append([]byte(nil), scanner.Bytes()...)
			reader.mu.Lock()
			reader.lines = append(reader.lines, Line{Text: line, At: time.Now()})
			reader.mu.Unlock()
			select {
			case reader.update <- struct{}{}:
			default:
			}
		}
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(&reader.stderr, s.Stderr())
	}()
	go func() {
		wg.Wait()
		close(reader.done)
	}()
	return reader
}

func (r *launchTestReader) snapshot() []Line {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Line(nil), r.lines...)
}

func (r *launchTestReader) waitForLine(t *testing.T, timeout time.Duration, ready func([]Line) bool) []Line {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		lines := r.snapshot()
		if ready(lines) {
			return lines
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for output; got %d lines, stderr %q", len(lines), r.stderr.String())
		}
		select {
		case <-r.update:
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func (r *launchTestReader) waitDone(t *testing.T, timeout time.Duration) {
	t.Helper()
	select {
	case <-r.done:
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for session output to close")
	}
}

// TestLaunchNewSession checks a new cr.sh launch, its fake claude arguments, environment and first input.
func TestLaunchNewSession(t *testing.T) {
	launchTestSetRunnerEnv(t)
	fixture := launchTestNewFixture(t, "launch-capture")
	fixture.opts.Auth = SessionAuth{
		AnthropicAPIKey:      launchTestAPIKeySentinel,
		ClaudeCodeOAuthToken: launchTestOAuthSentinel,
	}

	session, err := LaunchSession(fixture.opts, RoleEngineer, "engineer-1")
	if err != nil {
		t.Fatalf("LaunchSession: %v", err)
	}
	reader := launchTestReadSession(t, session)
	t.Cleanup(func() { _ = session.Close() })

	capture := launchTestWaitCapture(t, fixture.tempDir, "launch-capture", 10*time.Second, func(c launchTestCapture) bool {
		return len(c.Inputs) >= 1
	})
	if capture.Mode != sessionRoleTested {
		t.Errorf("mode = %q, want tested", capture.Mode)
	}
	if capture.Name != "engineer-1-k7f2" || capture.Suffix != "k7f2" {
		t.Errorf("name/suffix = %q/%q", capture.Name, capture.Suffix)
	}
	if capture.SessionID == "" || capture.CloneDir != fixture.cloneDir || capture.Model != "test-model" {
		t.Errorf("capture = %+v", capture)
	}
	if first := capture.Inputs[0]; first.From != "user" || !strings.Contains(first.Text, "This is a new session") || !strings.Contains(first.Text, "start and resume steps") {
		t.Errorf("first input = %+v", first)
	}
	launchTestAssertArgs(t, capture.Args, fixture, "--name", "engineer-1-k7f2")
	launchTestAssertEnvironment(t, capture, fixture)
	launchTestAssertConfigDir(t, fixture, launchTestAPIKeySentinel, launchTestOAuthSentinel)

	for _, tc := range []struct {
		send  string
		index int
	}{
		{send: "/compact", index: 1},
		{send: "/clear", index: 2},
		{send: "第二条用户消息", index: 3},
	} {
		if err := session.SendUser(tc.send); err != nil {
			t.Fatalf("SendUser(%q): %v", tc.send, err)
		}
		capture = launchTestWaitCapture(t, fixture.tempDir, "launch-capture", 10*time.Second, func(c launchTestCapture) bool {
			return len(c.Inputs) > tc.index
		})
		if got := capture.Inputs[tc.index]; got.From != "user" || got.Text != tc.send {
			t.Errorf("input %d = %+v, want text %q", tc.index, got, tc.send)
		}
		if capture.Inputs[0].Text == capture.Inputs[1].Text {
			t.Errorf("first input changed after forwarding")
		}
	}
	closeStart := time.Now()
	if err := session.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if elapsed := time.Since(closeStart); elapsed >= 9*time.Second {
		t.Errorf("Close took %s; stdin close did not end the session before the exit wait", elapsed)
	}
	if err := session.Wait(); err != nil {
		t.Errorf("graceful session exit returned %v", err)
	}
	reader.waitDone(t, 5*time.Second)
}

// TestLaunchResumeSession checks priming, cr.sh --resume and the resumed session first input.
func TestLaunchResumeSession(t *testing.T) {
	launchTestSetRunnerEnv(t)
	fixture := launchTestNewFixture(t, "launch-capture")

	session, err := ResumeSession(fixture.opts, RoleEngineer, "engineer-1")
	if err != nil {
		t.Fatalf("ResumeSession: %v", err)
	}
	reader := launchTestReadSession(t, session)
	t.Cleanup(func() { _ = session.Close() })

	capture := launchTestWaitCapture(t, fixture.tempDir, "launch-capture", 10*time.Second, func(c launchTestCapture) bool {
		return len(c.Inputs) >= 1
	})
	if capture.Name != "engineer-1-k7f2" || capture.Mode != sessionRoleTested {
		t.Errorf("capture name/mode = %q/%q", capture.Name, capture.Mode)
	}
	if name, ok := fakeSessionNameFromID(capture.SessionID); !ok || name != "engineer-1-k7f2" {
		t.Errorf("resumed session id %q does not carry the name: %q, %v", capture.SessionID, name, ok)
	}
	if got := launchTestOneFlagValue(t, capture.Args, "--resume"); got != capture.SessionID {
		t.Errorf("--resume = %q, want %q", got, capture.SessionID)
	}
	if _, ok := launchTestFlagValues(capture.Args, "--name"); ok {
		t.Errorf("resume args unexpectedly include --name: %q", capture.Args)
	}
	rolePrompt := launchTestOneFlagValue(t, capture.Args, "--append-system-prompt")
	if !strings.Contains(rolePrompt, "set takeover to true") {
		t.Errorf("resume role prompt lacks takeover instruction: %q", rolePrompt)
	}
	if first := capture.Inputs[0]; first.From != "user" || !strings.Contains(first.Text, "This is a resumed session") || strings.Contains(first.Text, "This is a new session") {
		t.Errorf("first resume input = %+v", first)
	}
	launchTestAssertEnvironment(t, capture, fixture)
	launchTestAssertConfigDir(t, fixture, launchTestAPIKeySentinel, launchTestOAuthSentinel)
	if err := session.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	reader.waitDone(t, 5*time.Second)
}

// TestLaunchPrimingOutput checks that priming output uses the transcript
// stream format and that error results fail instead of becoming a reply.
func TestLaunchPrimingOutput(t *testing.T) {
	success := strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"s1","model":"sonnet"}`,
		`{"type":"assistant","parent_tool_use_id":null,"session_id":"s1","message":{"id":"msg_1","role":"assistant","content":[{"type":"text","text":"好的。"}]}}`,
		`{"type":"result","subtype":"success","is_error":false,"session_id":"s1","result":"好的。"}`,
	}, "\n") + "\n"
	id, reply, err := launchParsePrimingOutput([]byte(success))
	if err != nil || id != "s1" || reply != "好的。" {
		t.Fatalf("success output = (%q, %q, %v), want (s1, 好的。, nil)", id, reply, err)
	}

	resultOnly := `{"type":"result","subtype":"success","is_error":false,"session_id":"s2","result":"完成"}`
	id, reply, err = launchParsePrimingOutput([]byte(resultOnly))
	if err != nil || id != "s2" || reply != "完成" {
		t.Fatalf("result-only output = (%q, %q, %v), want (s2, 完成, nil)", id, reply, err)
	}

	blockOnly := `{"type":"system","subtype":"init","session_id":"s3"}` + "\n" +
		`{"type":"assistant","session_id":"s3","message":{"role":"assistant","content":[{"type":"text","text":"成"}]}}`
	id, reply, err = launchParsePrimingOutput([]byte(blockOnly))
	if err != nil || id != "s3" || reply != "成" {
		t.Fatalf("block output = (%q, %q, %v), want (s3, 成, nil)", id, reply, err)
	}

	for _, tc := range []struct {
		name string
		line string
	}{
		{name: "error result", line: `{"type":"result","subtype":"error_during_execution","is_error":true,"session_id":"s1","result":"API Error"}`},
		{name: "is_error success", line: `{"type":"result","subtype":"success","is_error":true,"session_id":"s1","result":"API Error"}`},
		{name: "non-success subtype", line: `{"type":"result","subtype":"error_max_budget_usd","is_error":false,"session_id":"s1","result":"budget"}`},
		{name: "error event", line: `{"type":"error","subtype":"error","session_id":"s1","error":"API Error"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, reply, err := launchParsePrimingOutput([]byte(tc.line + "\n"))
			if err == nil {
				t.Fatalf("output %s succeeded with session %q reply %q", tc.line, id, reply)
			}
			if id != "" || reply != "" {
				t.Errorf("error output returned session %q or reply %q", id, reply)
			}
		})
	}
}

// TestLaunchWrapperRequiresTarget checks that the wrapper fails without a target file and never runs PATH's claude.
func TestLaunchWrapperRequiresTarget(t *testing.T) {
	t.Parallel()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	helperDir := t.TempDir()
	_, wrapper, err := InstallHelperPrograms(exe, helperDir)
	if err != nil {
		t.Fatalf("InstallHelperPrograms: %v", err)
	}
	cases := []struct {
		name    string
		prepare func(t *testing.T, configDir string)
	}{
		{name: "missing", prepare: func(t *testing.T, configDir string) {}},
		{name: "unreadable", prepare: func(t *testing.T, configDir string) {
			if err := os.Mkdir(filepath.Join(configDir, sessionClaudeTargetFile), 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "empty", prepare: func(t *testing.T, configDir string) {
			if err := os.WriteFile(filepath.Join(configDir, sessionClaudeTargetFile), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			configDir := filepath.Join(root, "claude-config")
			if err := os.MkdirAll(configDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(configDir, sessionMergeTrainMCPFile), []byte("{}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			tc.prepare(t, configDir)
			pathDir := filepath.Join(root, "bin")
			if err := os.MkdirAll(pathDir, 0o700); err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(root, "real-claude-ran")
			script := fmt.Sprintf("#!/bin/sh\nprintf ran > %q\n", marker)
			if err := os.WriteFile(filepath.Join(pathDir, "claude"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			sharedConfig := filepath.Join(root, "mcp.json")
			if err := os.WriteFile(sharedConfig, []byte("{}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(wrapper, "--print", "--mcp-config", sharedConfig, "--", "开场")
			cmd.Env = []string{
				"PATH=" + pathDir + ":/usr/bin:/bin",
				"CLAUDE_CONFIG_DIR=" + configDir,
			}
			cmd.Stdin = strings.NewReader("")
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			runErr := cmd.Run()
			if runErr == nil {
				t.Fatalf("wrapper succeeded without a target file: stdout %q stderr %q", stdout.String(), stderr.String())
			}
			var exitErr *exec.ExitError
			if !errors.As(runErr, &exitErr) || exitErr.ExitCode() == 0 {
				t.Fatalf("wrapper error = %v, want nonzero exit", runErr)
			}
			if _, statErr := os.Stat(marker); statErr == nil {
				t.Errorf("wrapper ran PATH claude; stderr %q", stderr.String())
			} else if !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("stat marker: %v", statErr)
			}
			if !strings.Contains(stderr.String(), "claude target") {
				t.Errorf("stderr = %q, want claude target error", stderr.String())
			}
		})
	}
}

// TestLaunchCloseWaitsThenSignalsOnlyOwnProcess checks Close waits before signalling and leaves other processes alone.
func TestLaunchCloseWaitsThenSignalsOnlyOwnProcess(t *testing.T) {
	t.Parallel()
	fixture := launchTestNewFixture(t, "launch-block")
	fixture.opts.ExitWait = 200 * time.Millisecond
	if sessionExitWait != 10*time.Second {
		t.Fatalf("default exit wait = %s, want 10s", sessionExitWait)
	}
	defaultCheck := fixture.opts
	defaultCheck.ExitWait = 0
	if err := sessionPrepareCommonPaths(&defaultCheck); err != nil {
		t.Fatalf("sessionPrepareCommonPaths: %v", err)
	}
	if defaultCheck.ExitWait != 10*time.Second {
		t.Fatalf("prepared default exit wait = %s, want 10s", defaultCheck.ExitWait)
	}

	first, err := LaunchSession(fixture.opts, RoleEngineer, "engineer-1")
	if err != nil {
		t.Fatalf("LaunchSession first: %v", err)
	}
	second, err := LaunchSession(fixture.opts, RoleEngineer, "engineer-2")
	if err != nil {
		_ = first.Close()
		t.Fatalf("LaunchSession second: %v", err)
	}
	t.Cleanup(func() {
		_ = first.Close()
		_ = second.Close()
	})
	launchTestWaitFile(t, filepath.Join(fixture.tempDir, "ready-"+sessionEncodeKey("engineer-1-k7f2")+".json"), 10*time.Second)
	launchTestWaitFile(t, filepath.Join(fixture.tempDir, "ready-"+sessionEncodeKey("engineer-2-k7f2")+".json"), 10*time.Second)

	sibling := exec.Command("sleep", "30")
	if err := sibling.Start(); err != nil {
		t.Fatalf("starting sibling process: %v", err)
	}
	t.Cleanup(func() {
		_ = sibling.Process.Kill()
		_ = sibling.Wait()
	})

	start := time.Now()
	if err := first.Close(); err != nil {
		t.Fatalf("closing first session: %v", err)
	}
	elapsed := time.Since(start)
	if elapsed < fixture.opts.ExitWait-40*time.Millisecond {
		t.Fatalf("Close signalled after %s, before the %s wait", elapsed, fixture.opts.ExitWait)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("Close took %s", elapsed)
	}
	if err := first.Wait(); err == nil {
		t.Fatal("forced Close did not terminate the first session by signal")
	}

	select {
	case <-second.Done():
		t.Fatal("closing the first session ended the second session")
	default:
	}
	if err := syscall.Kill(second.PID(), 0); err != nil {
		t.Fatalf("second session is not running after first Close: %v", err)
	}
	if err := sibling.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("unrelated sibling process ended after first Close: %v", err)
	}

	if err := second.Close(); err != nil {
		t.Fatalf("closing second session: %v", err)
	}
	select {
	case <-second.Done():
	default:
		t.Fatal("second session did not exit after Close")
	}
}
