package github

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/wangzw/devflow/internal/clock"
)

// TokenRefresher obtains a fresh token and reports whether it changed.
type TokenRefresher interface {
	// Refresh obtains a fresh token, replaces the cached one on success, and
	// reports whether its value changed. A failure keeps the previous token.
	Refresh(ctx context.Context) (changed bool, err error)
}

const (
	defaultGHCommand = "gh"
	authTimeout      = 20 * time.Second
	authWaitDelay    = 100 * time.Millisecond
	maxGHOutputBytes = 64 << 10
	maxErrorRunes    = 500
)

var (
	_ TokenSource    = (*Credentials)(nil)
	_ TokenRefresher = (*Credentials)(nil)
)

type tokenLoad struct {
	ctx     context.Context
	cancel  context.CancelCauseFunc
	done    chan struct{}
	waiters int
	tok     string
	err     error
}

// Credentials lazily obtains a GitHub token from gh, caches it, and shares a
// single in-flight lazy load across concurrent callers. Safe for concurrent use.
type Credentials struct {
	gh          string
	clk         clock.Clock
	env         []string
	outputLimit int

	mu  sync.RWMutex
	tok string

	loadMu  sync.Mutex
	loading *tokenLoad

	changeMu    sync.Mutex
	changeHooks []func()
}

// NewCredentials returns a Credentials that runs gh, or PATH's gh when gh is
// empty, to obtain a token. It performs no I/O until Token or Refresh is called.
func NewCredentials(gh string, clk clock.Clock) *Credentials {
	if gh == "" {
		gh = defaultGHCommand
	}
	if clk == nil {
		clk = clock.Real()
	}
	return &Credentials{gh: gh, clk: clk, outputLimit: maxGHOutputBytes}
}

// Token returns the cached token, or lazily runs gh once for all concurrent
// callers when no token is cached. A failure caches nothing and redacts secrets
// as an Auth error; an ended caller context returns a caller-ended error
// preserving the context cause.
func (c *Credentials) Token(ctx context.Context) (string, error) {
	if tok := c.Current(); tok != "" {
		return tok, nil
	}
	if ctx.Err() != nil {
		return "", callerEndedError(ctx)
	}
	flight, cached, start := c.joinLoad()
	if cached != "" {
		return cached, nil
	}
	if start {
		go c.runLoad(flight)
	}
	defer c.leaveLoad(flight)
	select {
	case <-flight.done:
		if ctx.Err() != nil {
			return "", callerEndedError(ctx)
		}
		return flight.tok, flight.err
	case <-ctx.Done():
		return "", callerEndedError(ctx)
	}
}

// Refresh always runs gh once. On success it replaces the cached token and
// reports whether the token changed; a failure keeps the previous token.
func (c *Credentials) Refresh(ctx context.Context) (bool, error) {
	if ctx.Err() != nil {
		return false, callerEndedError(ctx)
	}

	timer := c.clk.After(authTimeout)
	cmd := ghAuthTokenCommand(c.gh)
	limit := c.outputLimit
	if limit <= 0 {
		limit = maxGHOutputBytes
	}
	var stdout, stderr limitedBuffer
	stdout.limit = limit
	stderr.limit = limit
	env := c.env
	if env == nil {
		env = os.Environ()
	}
	cmd.Env = authEnvironment(env)
	cmd.Stdin = nil
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = authWaitDelay

	if err := cmd.Start(); err != nil {
		return false, c.failure(stdout.String(), stderr.String(), "cannot run %s: %v", c.gh, err)
	}

	result := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		result <- cmd.Wait()
		close(finished)
	}()

	select {
	case err := <-result:
		if err != nil && !waitDelaySuccess(cmd, err) {
			return false, c.failure(stdout.String(), stderr.String(), "%s auth token failed: %v", c.gh, err)
		}
	case <-timer:
		killProcessGroup(cmd)
		<-finished
		return false, c.failure(stdout.String(), stderr.String(), "%s auth token timed out (%g seconds)", c.gh, authTimeout.Seconds())
	case <-ctx.Done():
		killProcessGroup(cmd)
		<-finished
		return false, callerEndedError(ctx)
	}

	tok := strings.TrimSpace(stdout.String())
	if tok == "" {
		return false, c.failure(stdout.String(), stderr.String(), "%s auth token produced no output", c.gh)
	}
	if !validCredential(tok) {
		return false, c.failure(stdout.String(), stderr.String(), "%s auth token output is not a credential", c.gh)
	}

	c.mu.Lock()
	previous := c.tok
	c.tok = tok
	changed := previous != tok
	if changed {
		// Notify before the new token becomes observable so readers cannot
		// observe the new credential alongside state kept for the old one.
		c.notifyChange()
	}
	c.mu.Unlock()
	return changed, nil
}

// addChangeHook registers fn to run after the cached token changes. Hooks run
// while the credentials lock is held and must not call Credentials methods.
func (c *Credentials) addChangeHook(fn func()) {
	if fn == nil {
		return
	}
	c.changeMu.Lock()
	c.changeHooks = append(c.changeHooks, fn)
	c.changeMu.Unlock()
}

func (c *Credentials) notifyChange() {
	c.changeMu.Lock()
	hooks := append([]func(){}, c.changeHooks...)
	c.changeMu.Unlock()
	for _, hook := range hooks {
		hook()
	}
}

// Current returns the cached token without doing I/O.
func (c *Credentials) Current() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.tok
}

// joinLoad joins the in-flight credential load, or starts one when no
// credential is cached. It returns the cached credential when one is present.
// Each participant counts as a waiter until it leaves the load.
func (c *Credentials) joinLoad() (flight *tokenLoad, cached string, start bool) {
	c.loadMu.Lock()
	defer c.loadMu.Unlock()
	if tok := c.Current(); tok != "" {
		return nil, tok, false
	}
	if c.loading == nil {
		ctx, cancel := context.WithCancelCause(context.Background())
		c.loading = &tokenLoad{
			ctx:    ctx,
			cancel: cancel,
			done:   make(chan struct{}),
		}
		start = true
	}
	flight = c.loading
	flight.waiters++
	return flight, "", start
}

// leaveLoad removes one waiter from flight. The load is canceled only when
// its last waiter leaves.
func (c *Credentials) leaveLoad(flight *tokenLoad) {
	c.loadMu.Lock()
	if flight.waiters > 0 {
		flight.waiters--
	}
	cancel := false
	if flight.waiters == 0 && c.loading == flight {
		c.loading = nil
		cancel = true
	}
	c.loadMu.Unlock()
	if cancel {
		flight.cancel(context.Canceled)
	}
}

func (c *Credentials) finishLoad(flight *tokenLoad, tok string, err error) {
	c.loadMu.Lock()
	flight.tok = tok
	flight.err = err
	if c.loading == flight {
		c.loading = nil
	}
	close(flight.done)
	c.loadMu.Unlock()
}

func (c *Credentials) runLoad(flight *tokenLoad) {
	defer flight.cancel(nil)
	_, err := c.Refresh(flight.ctx)
	tok := ""
	if err == nil {
		tok = c.Current()
	}
	c.finishLoad(flight, tok, err)
}

func callerEndedError(ctx context.Context) error {
	cause := context.Cause(ctx)
	if cause == nil {
		cause = ctx.Err()
	}
	return fmt.Errorf("caller ended before GitHub login credentials were obtained: %w", cause)
}

func (c *Credentials) failure(stdout, stderr, format string, args ...any) error {
	secrets := outputSecrets(stdout)
	reason := c.scrub(fmt.Sprintf(format, args...), secrets...)
	if detail := c.scrub(strings.TrimSpace(stderr), secrets...); detail != "" {
		reason += ": " + truncateErrorText(detail)
	}
	return &Error{
		Kind:    Auth,
		Message: "GitHub login problem: cannot get GitHub login credentials: " + reason,
	}
}

func outputSecrets(stdout string) []string {
	var secrets []string
	for _, line := range strings.Split(stdout, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			secrets = append(secrets, line)
		}
	}
	return secrets
}

func (c *Credentials) scrub(text string, extra ...string) string {
	secrets := make([]string, 0, len(extra)+1)
	if tok := c.Current(); tok != "" {
		secrets = append(secrets, tok)
	}
	secrets = append(secrets, extra...)
	return Redact(text, secrets...)
}

func ghAuthTokenCommand(gh string) *exec.Cmd {
	return exec.Command(gh, "auth", "token", "--hostname", "github.com")
}

func authEnvironment(env []string) []string {
	out := make([]string, 0, len(env)+2)
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "GH_PROMPT_DISABLED", "GH_NO_UPDATE_NOTIFIER", "GH_TOKEN", "GITHUB_TOKEN":
			continue
		}
		out = append(out, entry)
	}
	return append(out, "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1")
}

func waitDelaySuccess(cmd *exec.Cmd, err error) bool {
	return errors.Is(err, exec.ErrWaitDelay) && cmd.ProcessState != nil && cmd.ProcessState.Success()
}

func validCredential(tok string) bool {
	if tok == "" || !utf8.ValidString(tok) {
		return false
	}
	for _, r := range tok {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func truncateErrorText(text string) string {
	runes := []rune(text)
	if len(runes) <= maxErrorRunes {
		return text
	}
	return string(runes[:maxErrorRunes-1]) + "…"
}

type limitedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if remaining := b.limit - b.buf.Len(); remaining > 0 {
		if len(p) > remaining {
			p = p[:remaining]
		}
		_, _ = b.buf.Write(p)
	}
	return n, nil
}

func (b *limitedBuffer) String() string {
	return b.buf.String()
}

func killProcessGroup(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
		_ = cmd.Process.Kill()
	}
}
