package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

const fetchUnpackLimit = "2147483647"

// Ref is a branch name and the full commit hash it points to.
type Ref struct {
	// Name is the branch name without the refs/heads/ prefix.
	Name string
	// Commit is the full commit hash.
	Commit string
}

// RemoteHeads returns all heads of the origin remote of dir. dir must be the
// root of a repository or worktree; names omit the refs/heads/ prefix. It
// returns *ExitError when git fails and an error naming origin when dir has no
// origin remote.
func (r *Runner) RemoteHeads(ctx context.Context, dir string) ([]Ref, error) {
	if err := r.requireRoot(ctx, dir); err != nil {
		return nil, err
	}
	if err := r.requireOrigin(ctx, dir); err != nil {
		return nil, err
	}
	args, err := r.withCredential(ctx, dir, []string{"ls-remote", "--heads", "origin"})
	if err != nil {
		return nil, err
	}
	out, err := r.run(ctx, call{dir: dir, args: args})
	if err != nil {
		return nil, err
	}
	return parseRemoteHeads(out)
}

func (r *Runner) requireOrigin(ctx context.Context, dir string) error {
	origin, err := r.rawOriginURL(ctx, dir)
	if err != nil {
		return err
	}
	if origin == "" {
		return errors.New("no origin remote configured")
	}
	return nil
}

func parseRemoteHeads(out []byte) ([]Ref, error) {
	var refs []Ref
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			continue
		}
		commit, name, ok := strings.Cut(line, "\t")
		if !ok || commit == "" || !strings.HasPrefix(name, "refs/heads/") {
			return nil, fmt.Errorf("cannot parse remote branch returned by git: %q", line)
		}
		refs = append(refs, Ref{Name: strings.TrimPrefix(name, "refs/heads/"), Commit: commit})
	}
	return refs, nil
}

// FetchTarget fetches target from origin in dir into
// refs/remotes/origin/<target> only, without tags, submodules, pruning,
// FETCH_HEAD, commit graphs, bundle URIs, configured hooks or automatic
// maintenance. dir must be the root of a repository or worktree. An invalid
// target, a missing origin, or a symbolic refs/remotes/origin/<target> returns
// an error before git fetches; a missing remote branch wraps both ErrMissing
// and *ExitError.
func (r *Runner) FetchTarget(ctx context.Context, dir, target string) error {
	if err := validateTarget(target); err != nil {
		return err
	}
	if err := r.requireRoot(ctx, dir); err != nil {
		return err
	}
	if err := r.requireOrigin(ctx, dir); err != nil {
		return err
	}
	if err := r.rejectSymbolicTarget(ctx, dir, target); err != nil {
		return err
	}
	hookEnv, err := r.hookDisableEnv(ctx, dir)
	if err != nil {
		return err
	}
	fetchArgs := []string{
		"-c", "remote.origin.followRemoteHEAD=never",
		"-c", "fetch.bundleURI=",
		"-c", "fetch.unpackLimit=" + fetchUnpackLimit,
		"fetch",
		"--no-tags",
		"--no-recurse-submodules",
		"--no-write-fetch-head",
		"--no-auto-maintenance",
		"--no-write-commit-graph",
		"--no-prune",
		"--refmap=",
		"origin",
		"+refs/heads/" + target + ":refs/remotes/origin/" + target,
	}
	args, err := r.withCredential(ctx, dir, fetchArgs)
	if err != nil {
		return err
	}
	_, err = r.run(ctx, call{dir: dir, args: args, env: hookEnv, allowLazyFetch: true})
	if err != nil {
		var exitErr *ExitError
		if errors.As(err, &exitErr) && strings.Contains(exitErr.Stderr, "couldn't find remote ref") {
			return fmt.Errorf("%w: %w", ErrMissing, exitErr)
		}
		return err
	}
	return nil
}

func (r *Runner) rejectSymbolicTarget(ctx context.Context, dir, target string) error {
	ref := "refs/remotes/origin/" + target
	out, err := r.run(ctx, call{dir: dir, args: []string{"symbolic-ref", "-q", ref}})
	if err != nil {
		var exitErr *ExitError
		if errors.As(err, &exitErr) && exitErr.Code == 1 && strings.TrimSpace(exitErr.Stderr) == "" {
			return nil
		}
		return err
	}
	link := strings.TrimSpace(string(out))
	return fmt.Errorf("remote tracking branch %s is a symbolic ref (pointing to %s); not fetching", ref, link)
}

func (r *Runner) hookDisableEnv(ctx context.Context, dir string) ([]string, error) {
	out, err := r.run(ctx, call{
		dir:  dir,
		args: []string{"config", "--name-only", "-z", "--get-regexp", `^hook\..*\.event$`},
	})
	if err != nil {
		var exitErr *ExitError
		if errors.As(err, &exitErr) && exitErr.Code == 1 && strings.TrimSpace(exitErr.Stderr) == "" {
			return nil, nil
		}
		return nil, err
	}
	names := make([]string, 0)
	seen := make(map[string]struct{})
	for _, raw := range bytes.Split(out, []byte{0}) {
		if len(raw) == 0 {
			continue
		}
		name, ok := strings.CutPrefix(string(raw), "hook.")
		if !ok {
			continue
		}
		name, ok = strings.CutSuffix(name, ".event")
		if !ok || name == "" {
			continue
		}
		if _, duplicate := seen[name]; duplicate {
			continue
		}
		seen[name] = struct{}{}
		names = append(names, name)
	}
	sort.Strings(names)
	if len(names) == 0 {
		return nil, nil
	}
	env := make([]string, 0, 1+len(names)*2)
	env = append(env, "GIT_CONFIG_COUNT="+strconv.Itoa(len(names)))
	for i, name := range names {
		index := strconv.Itoa(i)
		env = append(env, "GIT_CONFIG_KEY_"+index+"=hook."+name+".enabled")
		env = append(env, "GIT_CONFIG_VALUE_"+index+"=false")
	}
	return env, nil
}

func validateTarget(target string) error {
	if target == "" {
		return errors.New("target branch cannot be empty")
	}
	if strings.HasPrefix(target, "-") {
		return fmt.Errorf("target branch cannot start with -: %s", target)
	}
	if target == "HEAD" {
		return fmt.Errorf("target branch cannot be HEAD: %s", target)
	}
	if !validRefName("refs/heads/" + target) {
		return fmt.Errorf("invalid target branch name: %q", target)
	}
	return nil
}

func validRefName(name string) bool {
	if name == "" || name == "@" {
		return false
	}
	if strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/") || strings.Contains(name, "//") {
		return false
	}
	if strings.HasSuffix(name, ".") || strings.Contains(name, "..") || strings.Contains(name, "@{") {
		return false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f || r == ' ' || r == '~' || r == '^' || r == ':' ||
			r == '?' || r == '*' || r == '[' || r == '\\' {
			return false
		}
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

func (r *Runner) withCredential(ctx context.Context, dir string, args []string) ([]string, error) {
	out, err := r.run(ctx, call{dir: dir, args: []string{"ls-remote", "--get-url", "origin"}})
	if err != nil {
		return nil, err
	}
	rawURL := strings.TrimSpace(string(out))
	u, err := url.Parse(rawURL)
	if err != nil || (!strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https")) {
		return args, nil
	}
	helperOut, err := r.run(ctx, call{
		dir:  dir,
		args: []string{"config", "--get-urlmatch", "--show-scope", "credential.helper", credentialMatchURL(u)},
	})
	if err != nil {
		var exitErr *ExitError
		if errors.As(err, &exitErr) && exitErr.Code == 1 && strings.TrimSpace(exitErr.Stderr) == "" {
			return append(r.ghCredentialArgs(), args...), nil
		}
		return nil, err
	}
	if credentialHelperConfigured(helperOut) {
		return args, nil
	}
	return append(r.ghCredentialArgs(), args...), nil
}

// credentialMatchURL keeps the user name so git matches credential sections
// such as credential.https://alice@host.helper, and removes any password. A
// URL with only a user name therefore passes that name, which may itself be a
// token, to git config --get-urlmatch; a password never appears on a command
// line.
func credentialMatchURL(u *url.URL) string {
	match := *u
	if match.User != nil {
		if username := match.User.Username(); username != "" {
			match.User = url.User(username)
		} else {
			match.User = nil
		}
	}
	return match.String()
}

func credentialHelperConfigured(out []byte) bool {
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			continue
		}
		scope, value, ok := strings.Cut(line, "\t")
		if !ok {
			if strings.TrimSpace(line) != "" {
				return true
			}
			continue
		}
		if strings.TrimSpace(value) == "" || scope == "system" {
			continue
		}
		return true
	}
	return false
}

func (r *Runner) ghCredentialArgs() []string {
	return []string{
		"-c", "credential.helper=",
		"-c", "credential.helper=!" + quoteShellWord(r.gh) + " auth git-credential",
	}
}

func quoteShellWord(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// SSHHost returns the hostname ssh resolves for host without connecting. It
// returns host unchanged when ssh is not installed, and returns an error for
// an empty host, a host containing whitespace, or a host starting with "-".
// Failures reported by ssh are *ExitError values whose text names ssh.
func (r *Runner) SSHHost(ctx context.Context, host string) (string, error) {
	if err := validateSSHHost(host); err != nil {
		return "", err
	}
	out, err := r.runSSH(ctx, []string{"-G", host})
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
			return host, nil
		}
		return "", err
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSuffix(line, "\r")
		name, value, ok := strings.Cut(line, " ")
		if !ok || name != "hostname" {
			continue
		}
		value = strings.TrimSpace(value)
		if value == "" {
			return "", fmt.Errorf("ssh did not provide a hostname: %s", host)
		}
		return value, nil
	}
	return "", fmt.Errorf("ssh output has no hostname: %s", host)
}

func validateSSHHost(host string) error {
	if host == "" {
		return errors.New("hostname cannot be empty")
	}
	if strings.HasPrefix(host, "-") {
		return fmt.Errorf("hostname cannot start with -: %s", host)
	}
	if strings.IndexFunc(host, unicode.IsSpace) >= 0 {
		return fmt.Errorf("hostname cannot contain whitespace: %q", host)
	}
	return nil
}

func (r *Runner) runSSH(ctx context.Context, args []string) ([]byte, error) {
	return runCommand(ctx, r.ssh, "ssh", args, args, nil, commandEnv(nil, true))
}
