package evals

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func init() {
	RegisterFakeDemo("launch-capture", launchTestCaptureDemo)
	RegisterFakeDemo("launch-block", launchTestBlockDemo)
	RegisterFakeDemo("fake-tools", fakeClaudeTestToolsDemo)
	RegisterFakeDemo("fake-tool-wrap", fakeClaudeTestToolWrappingDemo)
	RegisterFakeDemo("fake-tool-failure", fakeClaudeTestToolFailureDemo)
	RegisterFakeDemo("fake-bash-cron", fakeClaudeTestBashCronDemo)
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
	if !strings.HasPrefix(prompt, "定时查询 devflow 通知。调用一次 `notify.list`") {
		t.Fatalf("ScheduledQueryPrompt = %q", prompt)
	}
	if strings.Contains(prompt, ">") || strings.Contains(prompt, "\n") {
		t.Fatalf("ScheduledQueryPrompt kept quote markup or wrapped: %q", prompt)
	}

	missing := t.TempDir()
	if err := os.WriteFile(filepath.Join(missing, "SKILL.md"), []byte("## 别的\n\n> 不是那段\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ScheduledQueryPrompt(missing); err == nil {
		t.Fatal("ScheduledQueryPrompt succeeded without a 查询通知 quote")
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
