package external

import (
	"context"
	"errors"
	"net/url"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external/git"
)

const sshHostLookupLimit = 10 * time.Second

// originRef is a remote URL parsed into the repository name and host it names.
type originRef struct {
	Name string // owner/repo as written, without a .git suffix.
	Host string // host as written, without port or user info.
	SSH  bool   // whether the URL uses SSH and its host may be an SSH alias.
}

// parseOrigin parses an SSH or HTTPS remote URL into its owner/repo name and
// host. It accepts scp-like [user@]host:path and ssh:// or https:// URLs, with
// optional host ports and optional trailing slashes and .git suffixes. It rejects
// other schemes, local paths, and paths with fewer than two segments or with
// characters outside letters, digits, "-", "_" and "." in owner or repo.
func parseOrigin(raw string) (originRef, error) {
	if raw == "" {
		return originRef{}, errors.New("remote URL is empty")
	}
	if strings.IndexFunc(raw, unicode.IsSpace) >= 0 {
		return originRef{}, errors.New("remote URL contains whitespace")
	}

	var host, repoPath string
	ssh := false
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil {
			return originRef{}, errors.New("remote URL format is invalid")
		}
		scheme := strings.ToLower(u.Scheme)
		if scheme != "ssh" && scheme != "https" {
			return originRef{}, errors.New("unsupported remote URL scheme")
		}
		if u.Opaque != "" || u.Host == "" {
			return originRef{}, errors.New("remote URL is missing a host")
		}
		if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
			return originRef{}, errors.New("remote URL cannot have a query or fragment")
		}
		host = u.Hostname()
		repoPath = u.Path
		ssh = scheme == "ssh"
	} else {
		colon := strings.IndexByte(raw, ':')
		if colon <= 0 {
			return originRef{}, errors.New("not a supported remote URL")
		}
		authority := raw[:colon]
		if strings.ContainsAny(authority, `/\`) || bareScheme(authority) {
			return originRef{}, errors.New("not a supported remote URL")
		}
		if at := strings.LastIndexByte(authority, '@'); at >= 0 {
			if at == 0 {
				return originRef{}, errors.New("remote URL username is invalid")
			}
			host = authority[at+1:]
		} else {
			host = authority
		}
		repoPath = raw[colon+1:]
		ssh = true
	}

	if err := validateOriginHost(host); err != nil {
		return originRef{}, err
	}
	name, ok := ownerRepo(repoPath)
	if !ok {
		return originRef{}, errors.New("remote URL path has fewer than two segments or an invalid name")
	}
	return originRef{Name: name, Host: host, SSH: ssh}, nil
}

func bareScheme(authority string) bool {
	switch strings.ToLower(authority) {
	case "git", "http", "https", "ssh", "file":
		return true
	}
	return false
}

func validateOriginHost(host string) error {
	if host == "" {
		return errors.New("remote URL is missing a host")
	}
	if strings.HasPrefix(host, "-") || strings.ContainsAny(host, "/\\@:[]") {
		return errors.New("hostname is invalid")
	}
	if strings.IndexFunc(host, unicode.IsSpace) >= 0 || strings.IndexFunc(host, unicode.IsControl) >= 0 {
		return errors.New("hostname is invalid")
	}
	return nil
}

func ownerRepo(p string) (string, bool) {
	p = strings.TrimRight(p, "/")
	if p == "" {
		return "", false
	}
	parts := make([]string, 0, 3)
	for _, part := range strings.Split(p, "/") {
		if part != "" {
			parts = append(parts, part)
		}
	}
	if len(parts) < 2 {
		return "", false
	}
	for i, part := range parts {
		if i == len(parts)-1 {
			part = strings.TrimSuffix(part, ".git")
		}
		if !ValidProjectSegment(part) {
			return "", false
		}
	}
	return parts[len(parts)-2] + "/" + strings.TrimSuffix(parts[len(parts)-1], ".git"), true
}

// canonicalHost lowercases host and maps GitHub's SSH-over-443 host to
// github.com for comparison.
func canonicalHost(host string) string {
	h := strings.ToLower(host)
	if h == "ssh.github.com" {
		return "github.com"
	}
	return h
}

// isGitHubHost reports whether host names GitHub after normalization.
func isGitHubHost(host string) bool {
	return canonicalHost(host) == "github.com"
}

// originHostCandidates returns the hosts that identify o's remote: the host as
// written, followed for an SSH URL whose host is not GitHub by the host ssh
// resolves it to. A failed SSH lookup leaves only the written host; caller
// cancellation returns the cancellation error unchanged.
func originHostCandidates(ctx context.Context, clk clock.Clock, runner *git.Runner, o originRef) ([]string, error) {
	hosts := []string{o.Host}
	if !o.SSH || isGitHubHost(o.Host) {
		return hosts, nil
	}
	resolved, err := func() (string, error) {
		sshCtx, cancel := withLimit(ctx, clk, sshHostLookupLimit)
		defer cancel()
		return runner.SSHHost(sshCtx, o.Host)
	}()
	if err != nil {
		if ctx.Err() != nil && errors.Is(err, context.Cause(ctx)) {
			return nil, err
		}
		return hosts, nil
	}
	if resolved != "" {
		hosts = append(hosts, resolved)
	}
	return hosts, nil
}

// originMatchesHost reports whether o names host, either as written or through
// a local SSH host alias. An SSH lookup failure leaves the written host only.
func originMatchesHost(ctx context.Context, clk clock.Clock, runner *git.Runner, o originRef, host string) (bool, error) {
	candidates, err := originHostCandidates(ctx, clk, runner, o)
	if err != nil {
		return false, err
	}
	want := canonicalHost(host)
	for _, candidate := range candidates {
		if canonicalHost(candidate) == want {
			return true, nil
		}
	}
	return false, nil
}

type inspectedClone struct {
	clone  string
	origin originRef
}

// inspectClone resolves dir to its clone and parses the clone's origin.
func (m *module) inspectClone(ctx context.Context, dir string) (inspectedClone, error) {
	clone, err := m.git.Clone(ctx, dir)
	if err != nil {
		return inspectedClone{}, locateGitError(ctx, err)
	}
	raw, err := m.git.OriginURL(ctx, dir)
	if err != nil {
		return inspectedClone{}, locateGitError(ctx, err)
	}
	if raw == "" {
		return inspectedClone{}, apperr.New(apperr.InvalidArgument, "clone %s has no origin remote configured", clone)
	}
	origin, parseErr := parseOrigin(raw)
	if parseErr != nil {
		return inspectedClone{}, apperr.Wrap(apperr.InvalidArgument, parseErr, "origin %s", originUnparsedHint)
	}
	return inspectedClone{clone: clone, origin: origin}, nil
}

// Locate returns the clone containing dir and the owner/repo name written in
// its origin, without network access or registration. For a submodule it
// returns the submodule's git directory and project. It returns invalid-argument
// for a relative path, a missing directory, a directory not in a git repository,
// or an origin that does not point to GitHub, and external-unavailable for other
// local git failures.
func (m *module) Locate(ctx context.Context, dir string) (clone, name string, err error) {
	if !filepath.IsAbs(dir) {
		return "", "", apperr.New(apperr.InvalidArgument, "path must be absolute: %s", dir)
	}
	inspected, err := m.inspectClone(ctx, dir)
	if err != nil {
		return "", "", err
	}
	matches, err := originMatchesHost(ctx, m.clock, m.git, inspected.origin, "github.com")
	if err != nil {
		return "", "", err
	}
	if !matches {
		return "", "", apperr.New(apperr.InvalidArgument, "origin does not point to GitHub: %s", originLabel(inspected.origin))
	}
	return inspected.clone, inspected.origin.Name, nil
}

func locateGitError(ctx context.Context, err error) error {
	if ctx.Err() != nil && errors.Is(err, context.Cause(ctx)) {
		return err
	}
	if errors.Is(err, git.ErrNotRepo) {
		return apperr.Wrap(apperr.InvalidArgument, err, "%v", err)
	}
	return apperr.Wrap(apperr.ExternalUnavailable, err, "%v", err)
}

const originUnparsedHint = "this form is not accepted; remove the credentials from it and try again"

func originLabel(origin originRef) string {
	return origin.Host + "/" + origin.Name
}
