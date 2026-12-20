package github

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/wangzw/devflow/internal/clock"
)

// ErrAuth reports that GitHub login credentials could not be obtained or were rejected.
var ErrAuth = errors.New("GitHub login problem")

const (
	defaultGHCommand    = "gh"
	authTimeout         = 20 * time.Second
	authWaitDelay       = 100 * time.Millisecond
	maxGHOutputBytes    = 64 << 10
	maxErrorRunes       = 500
	redactedPlaceholder = "[masked]"
)

type tokenLoad struct {
	done chan struct{}
	tok  string
	err  error
}

type credentials struct {
	gh          string
	clk         clock.Clock
	env         []string
	outputLimit int

	mu  sync.RWMutex
	tok string

	loadMu  sync.Mutex
	loading *tokenLoad
}

func newCredentials(gh string, clk clock.Clock) *credentials {
	if gh == "" {
		gh = defaultGHCommand
	}
	if clk == nil {
		clk = clock.Real()
	}
	return &credentials{gh: gh, clk: clk, outputLimit: maxGHOutputBytes}
}

func (c *credentials) refresh(ctx context.Context) (bool, error) {
	return c.refreshWith(ctx, nil)
}

func (c *credentials) refreshWith(ctx context.Context, onChange func()) (bool, error) {
	if ctx.Err() != nil {
		return false, fmt.Errorf("caller ended before GitHub login credentials were obtained: %w", context.Cause(ctx))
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
		return false, fmt.Errorf("caller ended before GitHub login credentials were obtained: %w", context.Cause(ctx))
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
	if changed && onChange != nil {
		onChange()
	}
	c.mu.Unlock()
	return changed, nil
}

func (c *credentials) token() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.tok
}

// startLoad joins the in-flight credential load, or starts one when no
// credential is cached. It returns the cached credential when one is present.
func (c *credentials) startLoad() (flight *tokenLoad, cached string, leader bool) {
	c.loadMu.Lock()
	defer c.loadMu.Unlock()
	if tok := c.token(); tok != "" {
		return nil, tok, false
	}
	if c.loading != nil {
		return c.loading, "", false
	}
	flight = &tokenLoad{done: make(chan struct{})}
	c.loading = flight
	return flight, "", true
}

func (c *credentials) finishLoad(flight *tokenLoad, tok string, err error) {
	flight.tok = tok
	flight.err = err
	c.loadMu.Lock()
	if c.loading == flight {
		c.loading = nil
	}
	close(flight.done)
	c.loadMu.Unlock()
}

func (c *credentials) failure(stdout, stderr, format string, args ...any) error {
	secrets := outputSecrets(stdout)
	reason := c.scrub(fmt.Sprintf(format, args...), secrets...)
	if detail := c.scrub(strings.TrimSpace(stderr), secrets...); detail != "" {
		reason += ": " + truncateErrorText(detail)
	}
	return fmt.Errorf("%w: cannot get GitHub login credentials: %s", ErrAuth, reason)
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

func (c *credentials) scrub(text string, extra ...string) string {
	secrets := make([]string, 0, len(extra)+1)
	if tok := c.token(); tok != "" {
		secrets = append(secrets, tok)
	}
	secrets = append(secrets, extra...)
	return Redact(text, secrets...)
}

// Redact replaces every occurrence of secrets in text with "[masked]",
// longest secret first. Empty secrets are ignored.
func Redact(text string, secrets ...string) string {
	ordered := make([]string, 0, len(secrets))
	for _, secret := range secrets {
		if secret != "" {
			ordered = append(ordered, secret)
		}
	}
	if len(ordered) == 0 || text == "" {
		return text
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		return len(ordered[i]) > len(ordered[j])
	})

	var out strings.Builder
	start := 0
	changed := false
	for i := 0; i < len(text); {
		matched := ""
		for _, secret := range ordered {
			if strings.HasPrefix(text[i:], secret) {
				matched = secret
				break
			}
		}
		if matched == "" {
			i++
			continue
		}
		changed = true
		out.WriteString(text[start:i])
		out.WriteString(redactedPlaceholder)
		i += len(matched)
		start = i
	}
	if !changed {
		return text
	}
	out.WriteString(text[start:])
	return out.String()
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
