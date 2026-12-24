package evals

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

func init() {
	RegisterFakeDemo("launch-capture", launchTestCaptureDemo)
	RegisterFakeDemo("launch-block", launchTestBlockDemo)
	RegisterFakeDemo("fake-tools", fakeClaudeTestToolsDemo)
	RegisterFakeDemo("fake-tool-wrap", fakeClaudeTestToolWrappingDemo)
	RegisterFakeDemo("fake-tool-failure", fakeClaudeTestToolFailureDemo)
	RegisterFakeDemo("fake-bash-cron", fakeClaudeTestBashCronDemo)
	RegisterFakeDemo("fake-agent-runtime", fakeClaudeTestAgentRuntimeDemo)
	switch strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe") {
	case sessionFakeClaudeProgram:
		os.Exit(runFakeClaudeProgram())
	case sessionWrapperProgram:
		os.Exit(launchRunWrapper())
	}
}

// TestLaunchSessionNamesAndPrompts checks suffix conversion, prompt extraction and fake session ids.
func TestLaunchSessionNamesAndPrompts(t *testing.T) {
	if got := SessionNameWithSuffix("engineer-1", "k7f2"); got != "engineer-1-k7f2" {
		t.Fatalf("SessionNameWithSuffix = %q, want engineer-1-k7f2", got)
	}
	if got := SessionNameWithSuffix("engineer-1-k7f2", "k7f2"); got != "engineer-1-k7f2" {
		t.Fatalf("SessionNameWithSuffix applied suffix twice: %q", got)
	}
	if got := SessionNameWithSuffix("engineer-1", ""); got != "engineer-1" {
		t.Fatalf("SessionNameWithSuffix with empty suffix = %q", got)
	}
	if got := SessionBaseName("engineer-1-k7f2", "k7f2"); got != "engineer-1" {
		t.Fatalf("SessionBaseName = %q, want engineer-1", got)
	}
	if got := SessionBaseName("engineer-1-other", "k7f2"); got != "engineer-1-other" {
		t.Fatalf("SessionBaseName without suffix = %q", got)
	}

	prompt, err := ScheduledQueryPrompt("../../../skills/devflow-workflow")
	if err != nil {
		t.Fatalf("ScheduledQueryPrompt: %v", err)
	}
	if !strings.HasPrefix(prompt, "定时查询 devflow 通知。") {
		t.Fatalf("ScheduledQueryPrompt = %q", prompt)
	}
	if !strings.Contains(prompt, "调用一次 `notify.events`") || strings.Contains(prompt, "notify.list") {
		t.Fatalf("ScheduledQueryPrompt does not name notify.events: %q", prompt)
	}
	if !strings.Contains(prompt, "最近一份查询应答的 `last`") || !strings.Contains(prompt, "reset: true") || !strings.Contains(prompt, "按 devflow-workflow 的“查询通知”处理") {
		t.Fatalf("ScheduledQueryPrompt lacks latest last or reset guidance: %q", prompt)
	}
	if strings.Contains(prompt, "最后收到的编号") {
		t.Fatalf("ScheduledQueryPrompt still uses the old after wording: %q", prompt)
	}
	if strings.Contains(prompt, ">") || strings.Contains(prompt, "\n") {
		t.Fatalf("ScheduledQueryPrompt kept quote markup or wrapped: %q", prompt)
	}

	skillPath := "../../../skills/devflow-workflow/SKILL.md"
	skillData, err := os.ReadFile(skillPath)
	if err != nil {
		t.Fatalf("reading %s: %v", skillPath, err)
	}
	querySection := skillMarkdownSection(t, string(skillData), "## 查询通知")
	for _, want := range []string{"最近一份查询应答的 `last`", "`reset: true`", "先看现状", "丢掉手里的编号", "不带 `after` 查询"} {
		if !strings.Contains(querySection, want) {
			t.Errorf("查询通知 section lacks %q", want)
		}
	}
	if strings.Contains(querySection, "最后收到的编号") {
		t.Errorf("查询通知 section still uses the old after wording")
	}
	wakeSection := skillMarkdownSection(t, string(skillData), "### 唤醒消息")
	for _, want := range []string{"最近一份查询应答的 `last`", "只写 `woken`，不写进 `after`"} {
		if !strings.Contains(wakeSection, want) {
			t.Errorf("唤醒消息 section lacks %q", want)
		}
	}
	if strings.Contains(wakeSection, "最后收到的编号") {
		t.Errorf("唤醒消息 section still uses the old after wording")
	}

	missing := t.TempDir()
	if err := os.WriteFile(filepath.Join(missing, "SKILL.md"), []byte("## 别的\n\n> 不是那段\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ScheduledQueryPrompt(missing); err == nil {
		t.Fatal("ScheduledQueryPrompt succeeded without a 查询通知 quote")
	}

	noQuote := t.TempDir()
	if err := os.WriteFile(filepath.Join(noQuote, "SKILL.md"), []byte("## 查询通知\n\n这一段没有引用提示。\n\n## 别的\n\n> 不是那段\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ScheduledQueryPrompt(noQuote); err == nil {
		t.Fatal("ScheduledQueryPrompt succeeded with a 查询通知 section that has no quote")
	} else if !strings.Contains(err.Error(), "no quoted notification query prompt") {
		t.Fatalf("missing-quote error = %q", err)
	}

	target, body, ok := fakeParsePeerForwardPrompt(fakePeerForwardPrompt("engineer-1-k7f2", "第一行\n第二行"))
	if !ok || target != "engineer-1-k7f2" || body != "第一行\n第二行" {
		t.Fatalf("peer prompt round trip = (%q, %q, %v)", target, body, ok)
	}
	if _, _, ok := fakeParsePeerForwardPrompt("直接说的话"); ok {
		t.Fatal("fakeParsePeerForwardPrompt accepted a plain user message")
	}

	id := newFakeSessionID("我的 会话-1")
	if name, ok := fakeSessionNameFromID(id); !ok || name != "我的 会话-1" {
		t.Fatalf("fakeSessionNameFromID(%q) = (%q, %v)", id, name, ok)
	}
	if _, ok := fakeSessionNameFromID("not-a-fake-session"); ok {
		t.Fatal("fakeSessionNameFromID accepted a foreign id")
	}
}

// TestLaunchRealWithoutAuthFails checks that real launches require credentials and the environment is whitelisted.
func TestLaunchRealWithoutAuthFails(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")

	for _, tc := range []struct {
		name string
		call func() error
	}{
		{name: "new", call: func() error {
			_, err := LaunchSession(LaunchOptions{Real: true}, RoleEngineer, "engineer-1")
			return err
		}},
		{name: "resume", call: func() error {
			_, err := ResumeSession(LaunchOptions{Real: true}, RoleEngineer, "engineer-1")
			return err
		}},
		{name: "peer", call: func() error {
			_, err := LaunchPeerSession(LaunchOptions{Real: true}, "architect-a")
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call()
			if err == nil {
				t.Fatal("launching a real session without auth succeeded")
			}
			if !strings.Contains(err.Error(), "ANTHROPIC_API_KEY") || !strings.Contains(err.Error(), "CLAUDE_CODE_OAUTH_TOKEN") {
				t.Fatalf("error = %q, want both auth variable names", err)
			}
		})
	}

	t.Setenv("ANTHROPIC_API_KEY", "from-env-api")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "from-env-oauth")
	t.Setenv("GH_TOKEN", "runner-gh-secret")
	t.Setenv("SSH_AUTH_SOCK", "/runner/ssh.sock")
	t.Setenv("EVALS_PARENT_LEAK", "leak-value")
	t.Setenv("GIT_AUTHOR_NAME", "Eval Author")
	t.Setenv("GIT_ASKPASS", "/runner/askpass")
	t.Setenv("GIT_CONFIG_GLOBAL", "/sandbox/gitconfig")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("HOME", "/runner/real-home")

	tempDir := t.TempDir()
	opts := &LaunchOptions{
		TempDir:    tempDir,
		HomeDir:    filepath.Join(tempDir, "home"),
		ConfigDir:  filepath.Join(tempDir, "config"),
		FakeGHDir:  filepath.Join(tempDir, "fake-gh"),
		DevflowURL: "http://127.0.0.1:40700",
		BasePath:   "/usr/bin:/bin",
		Real:       true,
		Auth:       SessionAuth{},
	}
	env, err := sessionEnvironment(opts)
	if err != nil {
		t.Fatalf("sessionEnvironment: %v", err)
	}
	values := launchTestEnvValues(env)
	if values["ANTHROPIC_API_KEY"] != "from-env-api" || values["CLAUDE_CODE_OAUTH_TOKEN"] != "from-env-oauth" {
		t.Fatalf("auth values = %q, %q", values["ANTHROPIC_API_KEY"], values["CLAUDE_CODE_OAUTH_TOKEN"])
	}
	for _, forbidden := range []string{"GH_TOKEN", "SSH_AUTH_SOCK", "EVALS_PARENT_LEAK", "GIT_AUTHOR_NAME", "GIT_ASKPASS"} {
		if value, exists := values[forbidden]; exists {
			t.Fatalf("session environment includes %s=%q", forbidden, value)
		}
	}
	if values["GIT_CONFIG_GLOBAL"] != "/sandbox/gitconfig" || values["GIT_CONFIG_NOSYSTEM"] != "1" {
		t.Fatalf("sandbox GIT_* = %q, %q", values["GIT_CONFIG_GLOBAL"], values["GIT_CONFIG_NOSYSTEM"])
	}
	if values["HOME"] == "/runner/real-home" || values["HOME"] != filepath.Join(tempDir, "home") {
		t.Fatalf("HOME = %q, want %q", values["HOME"], filepath.Join(tempDir, "home"))
	}
	if got := strings.Split(values["PATH"], ":")[0]; got != filepath.Join(tempDir, "fake-gh") {
		t.Fatalf("PATH starts with %q, want fake gh dir", got)
	}

	fake := *opts
	fake.Real = false
	fake.Auth = SessionAuth{
		AnthropicAPIKey:      "explicit-api",
		ClaudeCodeOAuthToken: "explicit-oauth",
	}
	fakeEnv, err := sessionEnvironment(&fake)
	if err != nil {
		t.Fatalf("sessionEnvironment fake: %v", err)
	}
	fakeValues := launchTestEnvValues(fakeEnv)
	for _, forbidden := range []string{"ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN", "GH_TOKEN", "GIT_AUTHOR_NAME", "GIT_ASKPASS"} {
		if value, exists := fakeValues[forbidden]; exists {
			t.Fatalf("fake session environment includes %s=%q", forbidden, value)
		}
	}
	if fakeValues["GIT_CONFIG_GLOBAL"] != "/sandbox/gitconfig" || fakeValues["GIT_CONFIG_NOSYSTEM"] != "1" {
		t.Fatalf("fake sandbox GIT_* = %q, %q", fakeValues["GIT_CONFIG_GLOBAL"], fakeValues["GIT_CONFIG_NOSYSTEM"])
	}
}

// TestSessionDefaultPathIncludesGo checks that default launches expose the Go
// toolchain bin directory and explicit BasePath values stay unchanged.
func TestSessionDefaultPathIncludesGo(t *testing.T) {
	tempDir := t.TempDir()
	cloneDir := filepath.Join(tempDir, "clone")
	if err := os.MkdirAll(cloneDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeGHDir := filepath.Join(tempDir, "fake-gh")
	if err := os.MkdirAll(fakeGHDir, 0o755); err != nil {
		t.Fatal(err)
	}
	newOpts := func() LaunchOptions {
		return LaunchOptions{
			TempDir:    tempDir,
			FakeGHDir:  fakeGHDir,
			DevflowURL: "http://127.0.0.1:40700",
			CloneDir:   cloneDir,
		}
	}
	fixtureGoBin := func(t *testing.T) string {
		t.Helper()
		bin := filepath.Join(t.TempDir(), "bin")
		if err := os.MkdirAll(bin, 0o755); err != nil {
			t.Fatal(err)
		}
		script := "#!/bin/sh\nprintf 'go version go-fixture\\n'\n"
		if err := os.WriteFile(filepath.Join(bin, "go"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		return bin
	}

	t.Run("default PATH", func(t *testing.T) {
		goBin, err := sessionResolveGoBinDir()
		if err != nil {
			t.Fatalf("sessionResolveGoBinDir: %v", err)
		}
		opts := newOpts()
		if err = sessionPrepareCommonPaths(&opts); err != nil {
			t.Fatalf("sessionPrepareCommonPaths: %v", err)
		}
		env, err := sessionEnvironment(&opts)
		if err != nil {
			t.Fatalf("sessionEnvironment: %v", err)
		}
		path := launchTestEnvValues(env)["PATH"]
		wantPrefix := fakeGHDir + ":" + goBin + ":"
		if !strings.HasPrefix(path, wantPrefix) {
			t.Fatalf("default PATH = %q, want prefix %q", path, wantPrefix)
		}
		for _, dir := range strings.Split(sessionDefaultBasePath, ":") {
			found := false
			for _, entry := range strings.Split(path, ":") {
				if entry == dir {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("default PATH %q lacks base directory %q", path, dir)
			}
		}
		t.Setenv("PATH", path)
		out, err := exec.Command("go", "version").CombinedOutput()
		if err != nil {
			t.Fatalf("go version with default PATH: %v\n%s", err, out)
		}
		if !strings.Contains(string(out), "go version") {
			t.Fatalf("go version output = %q", out)
		}
	})

	t.Run("fixture GOROOT", func(t *testing.T) {
		goBin := fixtureGoBin(t)
		root := filepath.Dir(goBin)
		resolved, err := sessionResolveGoBinDirFrom(root, func(string) (string, error) {
			return "", errors.New("PATH should not be consulted")
		})
		if err != nil {
			t.Fatalf("sessionResolveGoBinDirFrom fixture GOROOT: %v", err)
		}
		if resolved != goBin {
			t.Fatalf("resolved Go bin = %q, want %q", resolved, goBin)
		}
		basePath := sessionBasePathWithGo(resolved)
		if !strings.HasPrefix(basePath, goBin+":") {
			t.Fatalf("base PATH = %q, want prefix %q", basePath, goBin+":")
		}
		if strings.Count(basePath, goBin) != 1 {
			t.Errorf("base PATH duplicates Go bin %q: %q", goBin, basePath)
		}
		t.Setenv("PATH", basePath)
		out, err := exec.Command("go", "version").CombinedOutput()
		if err != nil {
			t.Fatalf("go version with fixture GOROOT PATH: %v\n%s", err, out)
		}
		if !strings.Contains(string(out), "go version go-fixture") {
			t.Fatalf("go version output = %q", out)
		}
	})

	t.Run("fixture PATH symlink", func(t *testing.T) {
		goBin := fixtureGoBin(t)
		linkDir := t.TempDir()
		if err := os.Symlink(filepath.Join(goBin, "go"), filepath.Join(linkDir, "go")); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", linkDir)
		resolved, err := sessionResolveGoBinDirFrom("", exec.LookPath)
		if err != nil {
			t.Fatalf("sessionResolveGoBinDirFrom fixture PATH: %v", err)
		}
		if resolved != goBin {
			t.Fatalf("resolved symlinked Go bin = %q, want %q", resolved, goBin)
		}
	})

	t.Run("explicit BasePath", func(t *testing.T) {
		opts := newOpts()
		opts.BasePath = "/usr/bin:/bin"
		if err := sessionPrepareCommonPaths(&opts); err != nil {
			t.Fatalf("sessionPrepareCommonPaths: %v", err)
		}
		env, err := sessionEnvironment(&opts)
		if err != nil {
			t.Fatalf("sessionEnvironment: %v", err)
		}
		want := fakeGHDir + ":/usr/bin:/bin"
		if got := launchTestEnvValues(env)["PATH"]; got != want {
			t.Fatalf("explicit BasePath PATH = %q, want %q", got, want)
		}
		if opts.BasePath != "/usr/bin:/bin" {
			t.Fatalf("explicit BasePath changed to %q", opts.BasePath)
		}
	})

	t.Run("missing Go", func(t *testing.T) {
		emptyRoot := t.TempDir()
		if _, err := sessionResolveGoBinDirFrom(emptyRoot, func(string) (string, error) {
			return "", errors.New("go not found")
		}); err == nil {
			t.Fatal("sessionResolveGoBinDirFrom succeeded without a Go toolchain")
		}
		nonExecBin := filepath.Join(t.TempDir(), "bin")
		if err := os.MkdirAll(nonExecBin, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(nonExecBin, "go"), []byte("#!/bin/sh\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := sessionResolveGoBinDirFrom(emptyRoot, func(string) (string, error) {
			return filepath.Join(nonExecBin, "go"), nil
		}); err == nil {
			t.Fatal("sessionResolveGoBinDirFrom accepted a non-executable go")
		}
	})
}

func skillMarkdownSection(t *testing.T, content, heading string) string {
	t.Helper()
	lines := strings.Split(content, "\n")
	start := -1
	level := 0
	for i, line := range lines {
		if strings.TrimSpace(line) == heading {
			start = i + 1
			level = len(heading) - len(strings.TrimLeft(heading, "#"))
			break
		}
	}
	if start < 0 {
		t.Fatalf("SKILL.md has no heading %q", heading)
	}
	end := len(lines)
	for i := start; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		hashes := len(trimmed) - len(strings.TrimLeft(trimmed, "#"))
		if hashes > 0 && hashes <= level && (len(trimmed) == hashes || trimmed[hashes] == ' ') {
			end = i
			break
		}
	}
	return strings.Join(lines[start:end], "\n")
}

func launchTestEnvValues(env []string) map[string]string {
	values := make(map[string]string, len(env))
	for _, entry := range env {
		key, value, ok := strings.Cut(entry, "=")
		if ok {
			values[key] = value
		}
	}
	return values
}

// TestSessionHelperOverridesIgnoreUnusedCollision checks that overriding one
// helper path does not inspect or replace a conflicting entry at the other path.
func TestSessionHelperOverridesIgnoreUnusedCollision(t *testing.T) {
	t.Parallel()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	exe, err = filepath.Abs(exe)
	if err != nil {
		t.Fatalf("resolving test binary: %v", err)
	}

	t.Run("fake override", func(t *testing.T) {
		tempDir := t.TempDir()
		helperDir := filepath.Join(tempDir, "helpers")
		if err := os.MkdirAll(helperDir, 0o750); err != nil {
			t.Fatal(err)
		}
		other := filepath.Join(tempDir, "other-claude")
		if err := os.WriteFile(other, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(other, filepath.Join(helperDir, sessionFakeClaudeProgram)); err != nil {
			t.Fatal(err)
		}
		override := filepath.Join(tempDir, "custom-claude")
		if err := os.WriteFile(override, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		fake, wrapper, err := sessionEnsureHelpers(&LaunchOptions{TempDir: tempDir, FakeClaudePath: override})
		if err != nil {
			t.Fatalf("sessionEnsureHelpers with fake override: %v", err)
		}
		if fake != override {
			t.Errorf("fake helper = %q, want %q", fake, override)
		}
		wantWrapper := filepath.Join(helperDir, sessionWrapperProgram)
		if wrapper != wantWrapper {
			t.Errorf("wrapper helper = %q, want %q", wrapper, wantWrapper)
		}
		target, err := os.Readlink(wrapper)
		if err != nil || target != exe {
			t.Errorf("wrapper symlink = %q (%v), want %q", target, err, exe)
		}
	})

	t.Run("wrapper override", func(t *testing.T) {
		tempDir := t.TempDir()
		helperDir := filepath.Join(tempDir, "helpers")
		if err := os.MkdirAll(helperDir, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(helperDir, sessionWrapperProgram), []byte("not a symlink"), 0o600); err != nil {
			t.Fatal(err)
		}
		override := filepath.Join(tempDir, "custom-wrapper")
		if err := os.WriteFile(override, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		fake, wrapper, err := sessionEnsureHelpers(&LaunchOptions{TempDir: tempDir, WrapperPath: override})
		if err != nil {
			t.Fatalf("sessionEnsureHelpers with wrapper override: %v", err)
		}
		if wrapper != override {
			t.Errorf("wrapper helper = %q, want %q", wrapper, override)
		}
		wantFake := filepath.Join(helperDir, sessionFakeClaudeProgram)
		if fake != wantFake {
			t.Errorf("fake helper = %q, want %q", fake, wantFake)
		}
		target, err := os.Readlink(fake)
		if err != nil || target != exe {
			t.Errorf("fake symlink = %q (%v), want %q", target, err, exe)
		}
	})

	t.Run("launch fake override", func(t *testing.T) {
		fixture := launchTestNewFixture(t, "launch-capture")
		helperDir := filepath.Join(fixture.tempDir, "helpers")
		if err := os.MkdirAll(helperDir, 0o750); err != nil {
			t.Fatal(err)
		}
		other := filepath.Join(fixture.tempDir, "other-claude")
		if err := os.WriteFile(other, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(other, filepath.Join(helperDir, sessionFakeClaudeProgram)); err != nil {
			t.Fatal(err)
		}
		customDir := filepath.Join(fixture.tempDir, "custom-helpers")
		if err := os.MkdirAll(customDir, 0o750); err != nil {
			t.Fatal(err)
		}
		override := filepath.Join(customDir, sessionFakeClaudeProgram)
		if err := os.Symlink(exe, override); err != nil {
			t.Fatal(err)
		}
		fixture.opts.FakeClaudePath = override
		session, err := LaunchSession(fixture.opts, RoleEngineer, "engineer-1")
		if err != nil {
			t.Fatalf("LaunchSession with fake override: %v", err)
		}
		reader := launchTestReadSession(t, session)
		t.Cleanup(func() { _ = session.Close() })
		launchTestWaitCapture(t, fixture.tempDir, "launch-capture", 10*time.Second, func(c launchTestCapture) bool {
			return len(c.Inputs) >= 1
		})
		if err := session.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		reader.waitDone(t, 5*time.Second)
	})
}

// TestSessionCloseUnblocksLargeInputWrite checks that Close closes stdin and
// ends the process group while SendUser is blocked writing to a child that
// never reads stdin.
func TestSessionCloseUnblocksLargeInputWrite(t *testing.T) {
	fixture := launchTestNewFixture(t, "launch-capture")
	ready := filepath.Join(fixture.tempDir, "silent-ready")
	script := filepath.Join(fixture.tempDir, "silent-claude.sh")
	body := fmt.Sprintf("#!/bin/sh\nprintf ready > %q\nexec sleep 60\n", ready)
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	fixture.opts.FakeClaudePath = script
	fixture.opts.ExitWait = 200 * time.Millisecond

	session, err := LaunchSession(fixture.opts, RoleEngineer, "engineer-1")
	if err != nil {
		t.Fatalf("LaunchSession: %v", err)
	}
	t.Cleanup(func() {
		_ = sessionSignalGroup(session.cmd.Process, syscall.SIGKILL)
		_ = session.stdin.Close()
		select {
		case <-session.Done():
		case <-time.After(2 * time.Second):
		}
	})
	launchTestWaitFile(t, ready, 5*time.Second)

	sendErr := make(chan error, 1)
	go func() { sendErr <- session.SendUser(strings.Repeat("x", 4<<20)) }()
	sessionWaitBlockedWrite(t, session, 5*time.Second)

	closeErr := make(chan error, 1)
	go func() { closeErr <- session.Close() }()
	select {
	case err := <-closeErr:
		if err != nil {
			t.Fatalf("Close: %v", err)
		}
	case <-time.After(3 * time.Second):
		_, stdinErr := session.stdin.Stat()
		groupErr := syscall.Kill(-session.PID(), 0)
		t.Fatalf("Close blocked while SendUser was writing; stdin stat %v, process group %v", stdinErr, groupErr)
	}
	if _, err := session.stdin.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Errorf("session stdin after Close: %v, want closed", err)
	}
	groupDeadline := time.Now().Add(2 * time.Second)
	for {
		err := syscall.Kill(-session.PID(), 0)
		if errors.Is(err, syscall.ESRCH) {
			break
		}
		if time.Now().After(groupDeadline) {
			t.Fatalf("session process group after Close: %v, want ESRCH", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case err := <-sendErr:
		if err == nil {
			t.Error("blocked SendUser succeeded after Close")
		}
	case <-time.After(2 * time.Second):
		t.Error("blocked SendUser did not return after Close")
	}
}

// TestSessionSettingsAllowWorkflow checks that the session settings file allows
// the Workflow tool.
func TestSessionSettingsAllowWorkflow(t *testing.T) {
	dir := t.TempDir()
	if err := sessionWriteSettings(&LaunchOptions{ConfigDir: dir}); err != nil {
		t.Fatalf("sessionWriteSettings: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, sessionSettingsFile))
	if err != nil {
		t.Fatalf("reading session settings: %v", err)
	}
	var settings struct {
		Permissions struct {
			Allow []string `json:"allow"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(data, &settings); err != nil {
		t.Fatalf("decoding session settings: %v\n%s", err, data)
	}
	found := false
	for _, tool := range settings.Permissions.Allow {
		if tool == "Workflow" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("session settings allow list lacks Workflow: %q", settings.Permissions.Allow)
	}
}

// TestSessionSettingsAllowDevflow checks that the session settings file allows
// the single devflow MCP server.
func TestSessionSettingsAllowDevflow(t *testing.T) {
	dir := t.TempDir()
	if err := sessionWriteSettings(&LaunchOptions{ConfigDir: dir}); err != nil {
		t.Fatalf("sessionWriteSettings: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, sessionSettingsFile))
	if err != nil {
		t.Fatalf("reading session settings: %v", err)
	}
	var settings struct {
		Permissions struct {
			Allow []string `json:"allow"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(data, &settings); err != nil {
		t.Fatalf("decoding session settings: %v\n%s", err, data)
	}
	found := false
	for _, tool := range settings.Permissions.Allow {
		if tool == "mcp__devflow" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("session settings allow list lacks mcp__devflow: %q", settings.Permissions.Allow)
	}
}

func sessionWaitBlockedWrite(t *testing.T, s *Session, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		stack := string(buf[:n])
		if strings.Contains(stack, "(*Session).SendUser") && strings.Contains(stack, "internal/poll.(*FD).Write") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("SendUser did not block in write before timeout; stack:\n%s", stack)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestSessionGateEnvOptIn checks that GateDirEnv is injected only when the
// launch explicitly supplies a gate directory.
func TestSessionGateEnvOptIn(t *testing.T) {
	t.Setenv(GateDirEnv, "/parent/gate-dir")
	tempDir := t.TempDir()
	cloneDir := filepath.Join(tempDir, "clone")
	if err := os.MkdirAll(cloneDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeGHDir := filepath.Join(tempDir, "fake-gh")
	if err := os.MkdirAll(fakeGHDir, 0o755); err != nil {
		t.Fatal(err)
	}
	opts := &LaunchOptions{
		TempDir:    tempDir,
		FakeGHDir:  fakeGHDir,
		DevflowURL: "http://127.0.0.1:40700",
		CloneDir:   cloneDir,
		BasePath:   "/usr/bin:/bin",
	}
	if err := sessionPrepareCommonPaths(opts); err != nil {
		t.Fatalf("sessionPrepareCommonPaths: %v", err)
	}
	env, err := sessionEnvironment(opts)
	if err != nil {
		t.Fatalf("sessionEnvironment without gate: %v", err)
	}
	if value, exists := launchTestEnvValues(env)[GateDirEnv]; exists {
		t.Fatalf("session environment includes %s=%q without an enabled gate", GateDirEnv, value)
	}

	gateDir := filepath.Join(tempDir, gateDirName)
	opts.GateDir = gateDir
	env, err = sessionEnvironment(opts)
	if err != nil {
		t.Fatalf("sessionEnvironment with gate: %v", err)
	}
	if got := launchTestEnvValues(env)[GateDirEnv]; got != gateDir {
		t.Fatalf("session environment %s = %q, want %q", GateDirEnv, got, gateDir)
	}

	opts.Real = true
	env, err = sessionEnvironment(opts)
	if err != nil {
		t.Fatalf("sessionEnvironment with real gate option: %v", err)
	}
	if value, exists := launchTestEnvValues(env)[GateDirEnv]; exists {
		t.Fatalf("real session environment includes %s=%q, want it restricted to fake sessions", GateDirEnv, value)
	}
}
