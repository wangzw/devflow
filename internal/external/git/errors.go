package git

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

var (
	// ErrNotRepo reports a path that does not exist, is not a directory, is not
	// inside a git repository, or is not the repository or worktree root for
	// methods that require one.
	ErrNotRepo = errors.New("not a git repository")
	// ErrMissing reports a commit that does not exist, or a remote branch that
	// FetchTarget could not find on origin.
	ErrMissing = errors.New("commit or ref not found")
)

// ExitError reports a command that exited with a non-zero status.
type ExitError struct {
	// Args are the arguments after the executable. For git calls it omits
	// "git", the -C directory and the runner's fixed
	// -c core.hooksPath=/dev/null option; options added by the called method
	// remain.
	Args []string
	// Code is the command's exit status.
	Code int
	// Stderr is the tail of standard error, at most 4 KiB and valid UTF-8,
	// with URL credentials and query values masked.
	Stderr string

	program string
}

// Error returns an English explanation followed by the command's standard error.
func (e *ExitError) Error() string {
	name := e.program
	if name == "" {
		name = "git"
	}
	if e.Stderr == "" {
		return fmt.Sprintf("command %s failed (exit code %d)", name, e.Code)
	}
	return fmt.Sprintf("command %s failed (exit code %d): %s", name, e.Code, e.Stderr)
}

const maxStderr = 4 << 10

var (
	urlToken      = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^\s'"<>]+`)
	credentialSCP = regexp.MustCompile(`([A-Za-z0-9._~-]+(?::[^@\s/]+)?)@([A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+):`)
)

func cleanStderr(raw []byte) string {
	text := strings.ToValidUTF8(string(raw), "�")
	text = urlToken.ReplaceAllStringFunc(text, maskURLToken)
	text = credentialSCP.ReplaceAllString(text, "***@${2}:")
	if len(text) > maxStderr {
		start := len(text) - maxStderr
		for start < len(text) && !utf8.RuneStart(text[start]) {
			start++
		}
		text = text[start:]
	}
	return text
}

func maskURLToken(token string) string {
	schemeEnd := strings.Index(token, "://")
	if schemeEnd < 0 {
		return token
	}
	prefix := token[:schemeEnd+3]
	rest := token[schemeEnd+3:]
	queryStart := strings.IndexByte(rest, '?')
	authority := rest
	if queryStart >= 0 {
		authority = rest[:queryStart]
	}
	if at := strings.LastIndexByte(authority, '@'); at >= 0 {
		userinfo := authority[:at]
		if strings.Contains(userinfo, ":") {
			rest = "***:***@" + authority[at+1:] + rest[len(authority):]
		} else {
			rest = "***@" + authority[at+1:] + rest[len(authority):]
		}
	}
	if queryStart >= 0 {
		queryStart = strings.IndexByte(rest, '?')
		before := rest[:queryStart+1]
		query := rest[queryStart+1:]
		parts := strings.Split(query, "&")
		for i, part := range parts {
			if key, _, ok := strings.Cut(part, "="); ok {
				parts[i] = key + "=***"
			}
		}
		rest = before + strings.Join(parts, "&")
	}
	return prefix + rest
}
