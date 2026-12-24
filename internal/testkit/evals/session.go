package evals

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	sessionExitWait        = 10 * time.Second
	sessionKillGrace       = 2 * time.Second
	sessionDefaultBasePath = "/usr/local/bin:/usr/bin:/bin"
	sessionDefaultModel    = "sonnet"
	sessionDefaultPeer     = "haiku"
	sessionDefaultBudget   = 1.0

	sessionSettingsFile       = "settings.json"
	sessionClaudeTargetFile   = "evals-claude-target"
	sessionFakeConfigFile     = "evals-fake.json"
	sessionPeerSettingsPrefix = "evals-peer-settings-"
	sessionMailboxDir         = "evals-mailbox"
	sessionSkillsDir          = "skills"
	sessionDevelopLink        = "develop-convention"

	sessionFakeClaudeProgram = "claude"
	sessionWrapperProgram    = "evals-claude-wrapper"

	sessionRoleTested = "tested"
	sessionRolePeer   = "peer"

	// sessionFixedGitDate fixes the commit timestamps of git commands that a
	// session runs so commit hashes and git output do not change between runs.
	sessionFixedGitDate = "2020-01-01T00:00:00Z"
)

var sessionSettingsAllow = []string{
	"Bash",
	"Read",
	"Write",
	"Edit",
	"MultiEdit",
	"NotebookEdit",
	"Glob",
	"Grep",
	"Agent",
	"Workflow",
	"Skill",
	"SendMessage",
	"ListAgents",
	"CronCreate",
	"CronList",
	"CronDelete",
	"mcp__devflow",
}

// SessionAuth holds the Anthropic credentials supplied to a session. The
// fields correspond to ANTHROPIC_API_KEY and CLAUDE_CODE_OAUTH_TOKEN.
type SessionAuth struct {
	// AnthropicAPIKey is passed as ANTHROPIC_API_KEY when non-empty.
	AnthropicAPIKey string
	// ClaudeCodeOAuthToken is passed as CLAUDE_CODE_OAUTH_TOKEN when non-empty.
	ClaudeCodeOAuthToken string
}

// SessionAuthFromEnv returns the two supported credentials from the current
// process environment and ignores every other variable.
func SessionAuthFromEnv() SessionAuth {
	return SessionAuth{
		AnthropicAPIKey:      os.Getenv("ANTHROPIC_API_KEY"),
		ClaudeCodeOAuthToken: os.Getenv("CLAUDE_CODE_OAUTH_TOKEN"),
	}
}

// LaunchOptions configures the sessions of one evaluation run. Paths and
// URLs are required as noted on each field; zero timeouts select the defaults.
type LaunchOptions struct {
	// SkillDir is the devflow-workflow skill directory containing scripts/cr.sh.
	SkillDir string
	// CloneDir is the session's repository clone and working directory.
	CloneDir string
	// DevflowURL is the devflow service base URL used for /health and MCP.
	DevflowURL string
	// TempDir is the run's temporary directory; derived directories live here.
	TempDir string
	// FakeGHDir is prepended to PATH and holds the fake gh program.
	FakeGHDir string
	// DevelopConventionDir is symlinked into CLAUDE_CONFIG_DIR when non-empty.
	DevelopConventionDir string
	// Suffix is appended to every session name in the run, such as k7f2.
	Suffix string
	// Scenario is the fake claude scenario name; required when Real is false.
	Scenario string
	// Model is the tested session's model; empty selects the default.
	Model string
	// MaxBudgetUSD is the per-session spending limit; zero selects the default.
	MaxBudgetUSD float64
	// PeerModel is the peer session's model; empty selects the cheap default.
	PeerModel string
	// Real runs the installed claude instead of the fake claude program.
	Real bool
	// Auth supplies credentials explicitly; empty fields fall back to the
	// process environment through SessionAuthFromEnv.
	Auth SessionAuth
	// ClaudePath is the real claude executable; empty resolves claude from PATH.
	ClaudePath string
	// HelperBinary is the test binary that plays the helper programs; empty
	// uses the current executable.
	HelperBinary string
	// BasePath is the system portion of PATH after FakeGHDir; empty selects a
	// standard system path that includes the Go toolchain bin directory.
	BasePath string
	// HomeDir overrides the per-run HOME directory.
	HomeDir string
	// ConfigDir overrides the per-run CLAUDE_CONFIG_DIR.
	ConfigDir string
	// FakeClaudePath overrides the installed fake claude helper path.
	FakeClaudePath string
	// WrapperPath overrides the installed cr.sh wrapper helper path.
	WrapperPath string
	// ExitWait is how long Close waits after closing stdin before signalling;
	// zero selects ten seconds.
	ExitWait time.Duration
	// ReplayUserMessages asks Claude Code to echo user input events in its
	// stream-json output so they appear in the recorded actions.
	ReplayUserMessages bool
	// GHControlURL is the evaluation control endpoint passed to the fake gh.
	GHControlURL string
	// GHToken is the credential the fake gh prints for gh auth token.
	GHToken string
	// GateDir is the opt-in evaluation gate directory passed to the fake
	// claude runtime through GateDirEnv; empty disables gate waits.
	GateDir string
}

// Session is a running session process launched for evaluation.
type Session struct {
	name     string
	role     string
	cmd      *exec.Cmd
	stdin    *os.File
	stdout   *os.File
	stderr   *os.File
	exitWait time.Duration
	done     chan struct{}
	waitErr  error
	closeErr error
	writeMu  sync.Mutex
	closeMux sync.Mutex
	closed   atomic.Bool
}

// PeerSession is a headless peer session that forwards scripted messages to
// the tested session.
type PeerSession struct {
	*Session
	suffix string
}

// SessionNameWithSuffix returns name with -suffix appended once. Empty names
// and empty suffixes are returned unchanged.
func SessionNameWithSuffix(name, suffix string) string {
	if name == "" || suffix == "" || strings.HasSuffix(name, "-"+suffix) {
		return name
	}
	return name + "-" + suffix
}

// SessionBaseName removes exactly one -suffix from name when present.
func SessionBaseName(name, suffix string) string {
	if name == "" || suffix == "" {
		return name
	}
	return strings.TrimSuffix(name, "-"+suffix)
}

// ScheduledQueryPrompt returns the notification-query prompt quoted under
// 查询通知 in skillDir/SKILL.md. It returns an error when that section or its
// quoted prompt is absent.
func ScheduledQueryPrompt(skillDir string) (string, error) {
	path := filepath.Join(skillDir, "SKILL.md")
	data, err := sessionReadFileInDir(skillDir, "SKILL.md")
	if err != nil {
		return "", fmt.Errorf("evals: reading skill file %s: %w", path, err)
	}
	lines := strings.Split(string(data), "\n")
	inSection := false
	var quoted []string
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "## ") {
			if inSection {
				break
			}
			if strings.TrimSpace(strings.TrimPrefix(trimmed, "## ")) == "查询通知" {
				inSection = true
			}
			continue
		}
		if !inSection {
			continue
		}
		if strings.HasPrefix(trimmed, ">") {
			text := strings.TrimSpace(strings.TrimPrefix(trimmed, ">"))
			if text == "" {
				if len(quoted) > 0 {
					break
				}
				continue
			}
			quoted = append(quoted, text)
			continue
		}
		if len(quoted) > 0 && trimmed != "" {
			break
		}
	}
	if len(quoted) == 0 {
		return "", fmt.Errorf("evals: %s has no quoted notification query prompt under 查询通知", path)
	}
	return strings.Join(quoted, "\n"), nil
}

// InstallHelperPrograms creates symlinks for the fake claude and cr.sh wrapper
// programs in dir, pointing at binary. It returns both paths. It fails when an
// existing entry at either path is not a symlink to binary.
func InstallHelperPrograms(binary, dir string) (fakeClaudePath, wrapperPath string, err error) {
	binary, dir, err = sessionHelperPaths(binary, dir)
	if err != nil {
		return "", "", err
	}
	fakeClaudePath = filepath.Join(dir, sessionFakeClaudeProgram)
	wrapperPath = filepath.Join(dir, sessionWrapperProgram)
	if err := sessionEnsureHelperSymlink(binary, fakeClaudePath); err != nil {
		return "", "", err
	}
	if err := sessionEnsureHelperSymlink(binary, wrapperPath); err != nil {
		return "", "", err
	}
	return fakeClaudePath, wrapperPath, nil
}

func sessionHelperPaths(binary, dir string) (string, string, error) {
	var err error
	if binary == "" {
		binary, err = os.Executable()
		if err != nil {
			return "", "", fmt.Errorf("evals: resolving test binary: %w", err)
		}
	}
	binary, err = filepath.Abs(binary)
	if err != nil {
		return "", "", fmt.Errorf("evals: resolving helper binary: %w", err)
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return "", "", fmt.Errorf("evals: resolving helper directory: %w", err)
	}
	if err := os.MkdirAll(filepath.Clean(dir), 0o750); err != nil {
		return "", "", fmt.Errorf("evals: creating helper directory: %w", err)
	}
	return binary, dir, nil
}

func sessionEnsureHelperSymlink(binary, link string) error {
	if target, err := os.Readlink(link); err == nil {
		if target == binary {
			return nil
		}
		return fmt.Errorf("evals: helper path %s already links to %s, not %s", link, target, binary)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("evals: inspecting helper path %s: %w", link, err)
	}
	if err := os.Symlink(binary, link); err != nil {
		return fmt.Errorf("evals: creating helper symlink %s: %w", link, err)
	}
	return nil
}

// LaunchSession starts a new session through cr.sh.
func LaunchSession(opts LaunchOptions, role, name string) (*Session, error) {
	if err := sessionPrepareLaunch(&opts, role, name, false); err != nil {
		return nil, err
	}
	fullName := SessionNameWithSuffix(name, opts.Suffix)
	if err := writeFakeSessionEntry(&opts, fullName, sessionRoleTested); err != nil {
		return nil, err
	}
	if err := sessionConfigureEnvironment(&opts); err != nil {
		return nil, err
	}
	return sessionStartTested(&opts, role, fullName, false, "")
}

// ResumeSession primes a session without cr.sh to obtain a session ID and then
// resumes it through cr.sh.
func ResumeSession(opts LaunchOptions, role, name string) (*Session, error) {
	if err := sessionPrepareLaunch(&opts, role, name, true); err != nil {
		return nil, err
	}
	fullName := SessionNameWithSuffix(name, opts.Suffix)
	if err := writeFakeSessionEntry(&opts, fullName, sessionRoleTested); err != nil {
		return nil, err
	}
	if err := sessionConfigureEnvironment(&opts); err != nil {
		return nil, err
	}
	sessionID, err := launchPrimeSession(&opts, fullName)
	if err != nil {
		return nil, err
	}
	return sessionStartTested(&opts, role, fullName, true, sessionID)
}

// LaunchPeerSession starts the headless session that plays a peer in scripted
// message exchanges.
func LaunchPeerSession(opts LaunchOptions, name string) (*PeerSession, error) {
	if err := sessionPreparePeerLaunch(&opts, name); err != nil {
		return nil, err
	}
	fullName := SessionNameWithSuffix(name, opts.Suffix)
	if err := writeFakeSessionEntry(&opts, fullName, sessionRolePeer); err != nil {
		return nil, err
	}
	if err := sessionConfigureEnvironment(&opts); err != nil {
		return nil, err
	}
	exe, env, err := sessionResolveExecutable(&opts)
	if err != nil {
		return nil, err
	}
	settingsPath, err := sessionWritePeerSettings(&opts, fullName)
	if err != nil {
		return nil, err
	}
	model := opts.PeerModel
	if model == "" {
		model = sessionDefaultPeer
	}
	budget := sessionEffectiveBudget(&opts)
	args := []string{
		"--print",
		"--verbose",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--name", fullName,
		"--model", model,
		"--max-budget-usd", sessionFormatBudget(budget),
		"--permission-mode", "dontAsk",
		"--permission-prompts", "none",
		"--tools", "SendMessage",
		"--settings", settingsPath,
	}
	sess, err := sessionStartProcess(exe, args, opts.CloneDir, env, fullName, sessionRolePeer, opts.ExitWait)
	if err != nil {
		return nil, err
	}
	return &PeerSession{Session: sess, suffix: opts.Suffix}, nil
}

// Forward sends text to the peer session named target (before the run suffix)
// by giving this peer a user message instructing it to forward the text
// verbatim.
func (p *PeerSession) Forward(target, text string) error {
	full := SessionNameWithSuffix(target, p.suffix)
	return p.SendUser(fakePeerForwardPrompt(full, text))
}

// Name returns the session name including the run suffix.
func (s *Session) Name() string { return s.name }

// Role returns the session's configured role.
func (s *Session) Role() string { return s.role }

// Stdout returns the session's standard output stream.
func (s *Session) Stdout() io.ReadCloser { return s.stdout }

// Stderr returns the session's standard error stream.
func (s *Session) Stderr() io.ReadCloser { return s.stderr }

// PID returns the operating-system process ID of the session.
func (s *Session) PID() int {
	if s.cmd == nil || s.cmd.Process == nil {
		return 0
	}
	return s.cmd.Process.Pid
}

// Done is closed when the session process has exited and been reaped.
func (s *Session) Done() <-chan struct{} { return s.done }

// SendUser writes one user message line in stream-json input format to the
// session's standard input.
func (s *Session) SendUser(text string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.closed.Load() {
		return errors.New("evals: session stdin is closed")
	}
	line, err := sessionUserStreamLine(text)
	if err != nil {
		return err
	}
	if _, err := s.stdin.Write(line); err != nil {
		return fmt.Errorf("evals: writing session input: %w", err)
	}
	return nil
}

// Wait waits for the session process to exit and returns its exit error.
func (s *Session) Wait() error {
	<-s.done
	return s.waitErr
}

// Close closes standard input, waits up to the configured exit wait, and then
// terminates the session's process group. It returns nil when the process
// exited normally or after the forced termination, or the process error when
// it failed before the wait expired. Closing standard input unblocks a blocked
// SendUser write without Close waiting for that write.
func (s *Session) Close() error {
	s.closeMux.Lock()
	defer s.closeMux.Unlock()
	if s.closeErr != nil {
		return s.closeErr
	}
	if s.closed.Swap(true) {
		<-s.done
		return nil
	}
	closeErr := s.stdin.Close()
	if closeErr != nil && !errors.Is(closeErr, os.ErrClosed) {
		s.closeErr = fmt.Errorf("evals: closing session stdin: %w", closeErr)
		return s.closeErr
	}
	timer := time.NewTimer(s.exitWait)
	defer timer.Stop()
	select {
	case <-s.done:
		s.closeErr = sessionWaitCloseError(s.waitErr)
		return s.closeErr
	case <-timer.C:
	}
	if err := sessionSignalGroup(s.cmd.Process, syscall.SIGTERM); err != nil {
		s.closeErr = err
		<-s.done
		return s.closeErr
	}
	select {
	case <-s.done:
		return nil
	case <-time.After(sessionKillGrace):
	}
	_ = sessionSignalGroup(s.cmd.Process, syscall.SIGKILL)
	<-s.done
	return nil
}

func sessionWaitCloseError(err error) error {
	if err == nil {
		return nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 0 {
		return nil
	}
	return err
}

func sessionPrepareLaunch(opts *LaunchOptions, role, name string, _ bool) error {
	if role != RoleArchitect && role != RoleEngineer {
		return fmt.Errorf("evals: unknown session role %q", role)
	}
	if name == "" {
		return errors.New("evals: session name is required")
	}
	if opts.Real {
		if err := sessionCheckRealAuth(opts); err != nil {
			return err
		}
	}
	if err := sessionPrepareCommonPaths(opts); err != nil {
		return err
	}
	if opts.SkillDir == "" {
		return errors.New("evals: SkillDir is required")
	}
	skillDir, err := filepath.Abs(opts.SkillDir)
	if err != nil {
		return fmt.Errorf("evals: resolving skill directory: %w", err)
	}
	opts.SkillDir = skillDir
	if _, err := os.Stat(filepath.Join(skillDir, "scripts", "cr.sh")); err != nil {
		return fmt.Errorf("evals: cr.sh not found under %s: %w", skillDir, err)
	}
	if opts.Model == "" {
		opts.Model = sessionDefaultModel
	}
	if opts.Real {
		if opts.MaxBudgetUSD <= 0 {
			return errors.New("evals: MaxBudgetUSD must be positive for real sessions")
		}
	} else if opts.Scenario == "" {
		return errors.New("evals: Scenario is required for fake claude sessions")
	}
	if _, err := sessionPrimeOrTestedExecutable(opts); err != nil {
		return err
	}
	return nil
}

func sessionPreparePeerLaunch(opts *LaunchOptions, name string) error {
	if name == "" {
		return errors.New("evals: peer name is required")
	}
	if opts.Real {
		if err := sessionCheckRealAuth(opts); err != nil {
			return err
		}
	}
	if err := sessionPrepareCommonPaths(opts); err != nil {
		return err
	}
	if opts.Model == "" {
		opts.Model = sessionDefaultModel
	}
	if _, _, err := sessionResolveExecutable(opts); err != nil {
		return err
	}
	return nil
}

func sessionPrepareCommonPaths(opts *LaunchOptions) error {
	if opts.TempDir == "" {
		return errors.New("evals: TempDir is required")
	}
	tempDir, err := filepath.Abs(opts.TempDir)
	if err != nil {
		return fmt.Errorf("evals: resolving TempDir: %w", err)
	}
	opts.TempDir = tempDir
	if opts.FakeGHDir == "" {
		return errors.New("evals: FakeGHDir is required")
	}
	fakeGHDir, err := filepath.Abs(opts.FakeGHDir)
	if err != nil {
		return fmt.Errorf("evals: resolving FakeGHDir: %w", err)
	}
	opts.FakeGHDir = fakeGHDir
	if opts.DevflowURL == "" {
		return errors.New("evals: DevflowURL is required")
	}
	if opts.CloneDir == "" {
		return errors.New("evals: CloneDir is required")
	}
	cloneDir, err := filepath.Abs(opts.CloneDir)
	if err != nil {
		return fmt.Errorf("evals: resolving CloneDir: %w", err)
	}
	opts.CloneDir = cloneDir
	info, err := os.Stat(cloneDir)
	if err != nil {
		return fmt.Errorf("evals: session clone directory: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("evals: session clone path %s is not a directory", cloneDir)
	}
	if opts.HomeDir == "" {
		opts.HomeDir = filepath.Join(tempDir, "home")
	} else if opts.HomeDir, err = filepath.Abs(opts.HomeDir); err != nil {
		return fmt.Errorf("evals: resolving HomeDir: %w", err)
	}
	if opts.ConfigDir == "" {
		opts.ConfigDir = filepath.Join(tempDir, "claude-config")
	} else if opts.ConfigDir, err = filepath.Abs(opts.ConfigDir); err != nil {
		return fmt.Errorf("evals: resolving ConfigDir: %w", err)
	}
	if err := os.MkdirAll(opts.HomeDir, 0o700); err != nil {
		return fmt.Errorf("evals: creating session HOME: %w", err)
	}
	if err := os.MkdirAll(opts.ConfigDir, 0o700); err != nil {
		return fmt.Errorf("evals: creating session config directory: %w", err)
	}
	if opts.BasePath == "" {
		goBin, err := sessionResolveGoBinDir()
		if err != nil {
			return err
		}
		opts.BasePath = sessionBasePathWithGo(goBin)
	}
	if opts.ExitWait <= 0 {
		opts.ExitWait = sessionExitWait
	}
	if opts.DevelopConventionDir != "" {
		dir, err := filepath.Abs(opts.DevelopConventionDir)
		if err != nil {
			return fmt.Errorf("evals: resolving DevelopConventionDir: %w", err)
		}
		opts.DevelopConventionDir = dir
	}
	return nil
}

func sessionResolveGoBinDir() (string, error) {
	//nolint:staticcheck // Prefer the building toolchain's bin directory before falling back to PATH.
	return sessionResolveGoBinDirFrom(runtime.GOROOT(), exec.LookPath)
}

func sessionResolveGoBinDirFrom(goRoot string, lookPath func(string) (string, error)) (string, error) {
	if goRoot != "" {
		bin := filepath.Join(goRoot, "bin")
		if sessionExecutableFile(filepath.Join(bin, "go")) {
			return bin, nil
		}
	}
	found, err := lookPath("go")
	if err != nil {
		return "", fmt.Errorf("evals: resolving go toolchain: %w", err)
	}
	resolved, err := filepath.EvalSymlinks(found)
	if err != nil {
		return "", fmt.Errorf("evals: resolving go toolchain %s: %w", found, err)
	}
	bin := filepath.Dir(resolved)
	if !sessionExecutableFile(filepath.Join(bin, "go")) {
		return "", fmt.Errorf("evals: go toolchain bin directory %s has no executable go", bin)
	}
	if bin, err = filepath.Abs(bin); err != nil {
		return "", fmt.Errorf("evals: resolving go toolchain directory: %w", err)
	}
	return bin, nil
}

func sessionExecutableFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0
}

func sessionBasePathWithGo(goBin string) string {
	parts := []string{goBin}
	for _, dir := range strings.Split(sessionDefaultBasePath, ":") {
		if dir != "" && dir != goBin {
			parts = append(parts, dir)
		}
	}
	return strings.Join(parts, ":")
}

func sessionEffectiveBudget(opts *LaunchOptions) float64 {
	if opts.MaxBudgetUSD > 0 {
		return opts.MaxBudgetUSD
	}
	return sessionDefaultBudget
}

func sessionFormatBudget(budget float64) string {
	return fmt.Sprintf("%g", budget)
}

func sessionCheckRealAuth(opts *LaunchOptions) error {
	auth := sessionResolvedAuth(opts.Auth)
	if auth.AnthropicAPIKey == "" && auth.ClaudeCodeOAuthToken == "" {
		return errors.New("evals: running a real session requires ANTHROPIC_API_KEY or CLAUDE_CODE_OAUTH_TOKEN")
	}
	return nil
}

func sessionResolvedAuth(auth SessionAuth) SessionAuth {
	if auth.AnthropicAPIKey == "" {
		auth.AnthropicAPIKey = os.Getenv("ANTHROPIC_API_KEY")
	}
	if auth.ClaudeCodeOAuthToken == "" {
		auth.ClaudeCodeOAuthToken = os.Getenv("CLAUDE_CODE_OAUTH_TOKEN")
	}
	return auth
}

func sessionSandboxGitEnv(key string) bool {
	switch key {
	case "GIT_ALLOW_PROTOCOL", "GIT_CEILING_DIRECTORIES", "GIT_CONFIG_GLOBAL", "GIT_CONFIG_NOSYSTEM", "GIT_TEMPLATE_DIR":
		return true
	default:
		return false
	}
}

func sessionPrimeOrTestedExecutable(opts *LaunchOptions) (string, error) {
	if opts.Real {
		exe, err := sessionResolveClaudePath(opts)
		if err != nil {
			return "", err
		}
		return exe, nil
	}
	fake, _, err := sessionEnsureHelpers(opts)
	if err != nil {
		return "", err
	}
	return fake, nil
}

func sessionResolveExecutable(opts *LaunchOptions) (string, []string, error) {
	if opts.Real {
		exe, err := sessionResolveClaudePath(opts)
		if err != nil {
			return "", nil, err
		}
		env, err := sessionEnvironment(opts)
		if err != nil {
			return "", nil, err
		}
		return exe, env, nil
	}
	fake, _, err := sessionEnsureHelpers(opts)
	if err != nil {
		return "", nil, err
	}
	env, err := sessionEnvironment(opts)
	if err != nil {
		return "", nil, err
	}
	return fake, env, nil
}

func sessionResolveClaudePath(opts *LaunchOptions) (string, error) {
	path := opts.ClaudePath
	if path == "" {
		found, err := exec.LookPath("claude")
		if err != nil {
			return "", fmt.Errorf("evals: finding real claude executable: %w", err)
		}
		path = found
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("evals: resolving claude executable: %w", err)
	}
	if _, err := os.Stat(abs); err != nil {
		return "", fmt.Errorf("evals: claude executable: %w", err)
	}
	return abs, nil
}

func sessionEnsureHelpers(opts *LaunchOptions) (string, string, error) {
	var fake, wrapper string
	if opts.FakeClaudePath != "" {
		abs, err := filepath.Abs(opts.FakeClaudePath)
		if err != nil {
			return "", "", fmt.Errorf("evals: resolving FakeClaudePath: %w", err)
		}
		fake = abs
	}
	if opts.WrapperPath != "" {
		abs, err := filepath.Abs(opts.WrapperPath)
		if err != nil {
			return "", "", fmt.Errorf("evals: resolving WrapperPath: %w", err)
		}
		wrapper = abs
	}
	if fake != "" && wrapper != "" {
		return fake, wrapper, nil
	}
	binary, dir, err := sessionHelperPaths(opts.HelperBinary, filepath.Join(opts.TempDir, "helpers"))
	if err != nil {
		return "", "", err
	}
	if fake == "" {
		fake = filepath.Join(dir, sessionFakeClaudeProgram)
		if err := sessionEnsureHelperSymlink(binary, fake); err != nil {
			return "", "", err
		}
	}
	if wrapper == "" {
		wrapper = filepath.Join(dir, sessionWrapperProgram)
		if err := sessionEnsureHelperSymlink(binary, wrapper); err != nil {
			return "", "", err
		}
	}
	return fake, wrapper, nil
}

func sessionConfigureEnvironment(opts *LaunchOptions) error {
	if err := os.MkdirAll(opts.HomeDir, 0o700); err != nil {
		return fmt.Errorf("evals: creating session HOME: %w", err)
	}
	if err := os.MkdirAll(opts.ConfigDir, 0o700); err != nil {
		return fmt.Errorf("evals: creating session config directory: %w", err)
	}
	if err := sessionWriteSettings(opts); err != nil {
		return err
	}
	if err := sessionLinkDevelopConvention(opts); err != nil {
		return err
	}
	if err := sessionWriteClaudeTarget(opts); err != nil {
		return err
	}
	return nil
}

func sessionWriteSettings(opts *LaunchOptions) error {
	type permissions struct {
		Allow []string `json:"allow"`
	}
	doc := struct {
		Permissions         permissions `json:"permissions"`
		CrossSessionInbound string      `json:"crossSessionInbound"`
	}{
		Permissions:         permissions{Allow: append([]string(nil), sessionSettingsAllow...)},
		CrossSessionInbound: "accept",
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("evals: encoding session settings: %w", err)
	}
	data = append(data, '\n')
	if err := sessionWriteFile(filepath.Join(opts.ConfigDir, sessionSettingsFile), data, 0o600); err != nil {
		return fmt.Errorf("evals: writing session settings: %w", err)
	}
	return nil
}

func sessionLinkDevelopConvention(opts *LaunchOptions) error {
	if opts.DevelopConventionDir == "" {
		return nil
	}
	info, err := os.Stat(opts.DevelopConventionDir)
	if err != nil {
		return fmt.Errorf("evals: develop-convention directory: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("evals: develop-convention path %s is not a directory", opts.DevelopConventionDir)
	}
	skillsDir := filepath.Join(opts.ConfigDir, sessionSkillsDir)
	if err := os.MkdirAll(skillsDir, 0o700); err != nil {
		return fmt.Errorf("evals: creating skills directory: %w", err)
	}
	link := filepath.Join(skillsDir, sessionDevelopLink)
	target := opts.DevelopConventionDir
	if existing, err := os.Readlink(link); err == nil {
		if existing == target {
			return nil
		}
		return fmt.Errorf("evals: develop-convention link %s points to %s, not %s", link, existing, target)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("evals: inspecting develop-convention link: %w", err)
	}
	if err := os.Symlink(target, link); err != nil {
		return fmt.Errorf("evals: linking develop-convention: %w", err)
	}
	return nil
}

func sessionWriteClaudeTarget(opts *LaunchOptions) error {
	var target string
	if opts.Real {
		exe, err := sessionResolveClaudePath(opts)
		if err != nil {
			return err
		}
		target = exe
	} else {
		fake, _, err := sessionEnsureHelpers(opts)
		if err != nil {
			return err
		}
		target = fake
	}
	if err := sessionWriteFile(filepath.Join(opts.ConfigDir, sessionClaudeTargetFile), []byte(target+"\n"), 0o600); err != nil {
		return fmt.Errorf("evals: writing claude target: %w", err)
	}
	return nil
}

func sessionWritePeerSettings(opts *LaunchOptions, fullName string) (string, error) {
	type permissions struct {
		Allow []string `json:"allow"`
	}
	doc := struct {
		Permissions         permissions `json:"permissions"`
		CrossSessionInbound string      `json:"crossSessionInbound"`
	}{
		Permissions:         permissions{Allow: []string{"SendMessage"}},
		CrossSessionInbound: "hold",
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return "", fmt.Errorf("evals: encoding peer settings: %w", err)
	}
	data = append(data, '\n')
	name := sessionPeerSettingsPrefix + sessionEncodeKey(fullName) + ".json"
	path := filepath.Join(opts.ConfigDir, name)
	if err := sessionWriteFile(path, data, 0o600); err != nil {
		return "", fmt.Errorf("evals: writing peer settings: %w", err)
	}
	return path, nil
}

func sessionEnvironment(opts *LaunchOptions) ([]string, error) {
	home, err := filepath.Abs(opts.HomeDir)
	if err != nil {
		return nil, fmt.Errorf("evals: resolving session HOME: %w", err)
	}
	configDir, err := filepath.Abs(opts.ConfigDir)
	if err != nil {
		return nil, fmt.Errorf("evals: resolving session config directory: %w", err)
	}
	fakeGHDir, err := filepath.Abs(opts.FakeGHDir)
	if err != nil {
		return nil, fmt.Errorf("evals: resolving fake gh directory: %w", err)
	}
	env := map[string]string{
		"PATH":              fakeGHDir + ":" + opts.BasePath,
		"HOME":              home,
		"CLAUDE_CONFIG_DIR": configDir,
		"DEVFLOW_URL":       opts.DevflowURL,
	}
	if opts.GHControlURL != "" {
		env[ControlURLEnv] = opts.GHControlURL
	}
	if opts.GHToken != "" {
		env[GHAuthEnv] = opts.GHToken
	}
	if !opts.Real && strings.TrimSpace(opts.GateDir) != "" {
		env[GateDirEnv] = opts.GateDir
	}
	if opts.Real {
		auth := sessionResolvedAuth(opts.Auth)
		if auth.AnthropicAPIKey != "" {
			env["ANTHROPIC_API_KEY"] = auth.AnthropicAPIKey
		}
		if auth.ClaudeCodeOAuthToken != "" {
			env["CLAUDE_CODE_OAUTH_TOKEN"] = auth.ClaudeCodeOAuthToken
		}
	}
	for _, entry := range os.Environ() {
		key, value, ok := strings.Cut(entry, "=")
		if ok && sessionSandboxGitEnv(key) {
			env[key] = value
		}
	}
	env["GIT_AUTHOR_DATE"] = sessionFixedGitDate
	env["GIT_COMMITTER_DATE"] = sessionFixedGitDate
	if !opts.Real {
		// The fake claude and wrapper are the race-instrumented test binary;
		// avoid its one-second exit delay while keeping session helpers fast.
		env["GORACE"] = "atexit_sleep_ms=0"
	}
	keys := make([]string, 0, len(env))
	for key := range env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		out = append(out, key+"="+env[key])
	}
	return out, nil
}

var sessionTempSequence atomic.Uint64

func sessionReadFileInDir(dir, name string) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return root.ReadFile(name)
}

func sessionWriteFile(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	tmpName := fmt.Sprintf(".tmp-%d-%d", os.Getpid(), sessionTempSequence.Add(1))
	tmp, err := root.OpenFile(tmpName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := root.Rename(tmpName, filepath.Base(path)); err != nil {
		return err
	}
	return nil
}

func sessionEncodeKey(name string) string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	if name == "" {
		return "_"
	}
	out := make([]byte, 0, len(name)*2)
	for i := 0; i < len(name); i++ {
		b := name[i]
		out = append(out, alphabet[b>>2], alphabet[(b&0x03)<<4])
	}
	return string(out)
}

func sessionStartTested(opts *LaunchOptions, role, fullName string, resume bool, sessionID string) (*Session, error) {
	fake, wrapper, err := sessionEnsureHelpers(opts)
	_ = fake
	if err != nil {
		return nil, err
	}
	env, err := sessionEnvironment(opts)
	if err != nil {
		return nil, err
	}
	env = append(env, "CR_CLAUDE="+wrapper)
	env = append(env, "DEVFLOW_SESSION_NAME="+fullName)
	sort.Strings(env)
	args := []string{
		filepath.Join(opts.SkillDir, "scripts", "cr.sh"),
		role,
	}
	if resume {
		args = append(args, "--resume", sessionID)
	} else {
		args = append(args, "--name", fullName)
	}
	args = append(args,
		"--print",
		"--verbose",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--model", opts.Model,
		"--max-budget-usd", sessionFormatBudget(sessionEffectiveBudget(opts)),
		"--permission-mode", "dontAsk",
		"--permission-prompts", "none",
	)
	if opts.ReplayUserMessages {
		args = append(args, "--replay-user-messages")
	}
	sess, err := sessionStartProcess("bash", args, opts.CloneDir, env, fullName, role, opts.ExitWait)
	if err != nil {
		return nil, err
	}
	return sess, nil
}

func sessionExecCmd(name string, args ...string) *exec.Cmd {
	cmd := &exec.Cmd{Path: name, Args: append([]string{name}, args...)}
	if !strings.ContainsRune(name, os.PathSeparator) {
		resolved, err := exec.LookPath(name)
		if err != nil {
			cmd.Err = err
		} else {
			cmd.Path = resolved
		}
	}
	return cmd
}

func sessionStartProcess(exe string, args []string, dir string, env []string, name, role string, exitWait time.Duration) (*Session, error) {
	if exitWait <= 0 {
		exitWait = sessionExitWait
	}
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("evals: creating session stdin pipe: %w", err)
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		return nil, fmt.Errorf("evals: creating session stdout pipe: %w", err)
	}
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		return nil, fmt.Errorf("evals: creating session stderr pipe: %w", err)
	}
	cmd := sessionExecCmd(exe, args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdin = stdinR
	cmd.Stdout = stdoutW
	cmd.Stderr = stderrW
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		_ = stderrR.Close()
		_ = stderrW.Close()
		return nil, fmt.Errorf("evals: starting session: %w", err)
	}
	_ = stdinR.Close()
	_ = stdoutW.Close()
	_ = stderrW.Close()
	sess := &Session{
		name:     name,
		role:     role,
		cmd:      cmd,
		stdin:    stdinW,
		stdout:   stdoutR,
		stderr:   stderrR,
		exitWait: exitWait,
		done:     make(chan struct{}),
	}
	go func() {
		sess.waitErr = cmd.Wait()
		close(sess.done)
	}()
	return sess, nil
}

func sessionSignalGroup(proc *os.Process, sig syscall.Signal) error {
	if proc == nil {
		return nil
	}
	err := syscall.Kill(-proc.Pid, sig)
	if err == nil || errors.Is(err, syscall.ESRCH) {
		return nil
	}
	if killErr := proc.Signal(sig); killErr != nil && !errors.Is(killErr, os.ErrProcessDone) {
		return fmt.Errorf("evals: signalling session process: %w", err)
	}
	return nil
}
