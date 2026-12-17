package external

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/testkit/sandbox"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

var originStart = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

const originSSHConfig = `
Host github.com
    HostName ssh.github.com
    Port 443
    User git

Host work-github
    HostName github.com

Host work-ssh443
    HostName ssh.github.com
    Port 443

Host gitlab-alias
    HostName gitlab.example.com

Host gitlab.example.com
    HostName github.com
`

// TestParseOriginAccepted checks every accepted remote address form.
func TestParseOriginAccepted(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		raw  string
		want originRef
	}{
		{name: "scp with git user and .git", raw: "git@github.com:owner/repo.git", want: originRef{Name: "owner/repo", Host: "github.com", SSH: true}},
		{name: "scp with git user", raw: "git@github.com:owner/repo", want: originRef{Name: "owner/repo", Host: "github.com", SSH: true}},
		{name: "scp without user", raw: "github.com:owner/repo", want: originRef{Name: "owner/repo", Host: "github.com", SSH: true}},
		{name: "scp with trailing slash", raw: "git@github.com:owner/repo.git/", want: originRef{Name: "owner/repo", Host: "github.com", SSH: true}},
		{name: "scp with trailing slash without .git", raw: "git@github.com:owner/repo/", want: originRef{Name: "owner/repo", Host: "github.com", SSH: true}},
		{name: "scp takes last two segments", raw: "git@github.com:prefix/more/owner/repo.git", want: originRef{Name: "owner/repo", Host: "github.com", SSH: true}},
		{name: "scp preserves case", raw: "git@GITHUB.COM:Owner/Repo.git", want: originRef{Name: "Owner/Repo", Host: "GITHUB.COM", SSH: true}},
		{name: "scp ssh.github.com", raw: "git@ssh.github.com:owner/repo.git", want: originRef{Name: "owner/repo", Host: "ssh.github.com", SSH: true}},
		{name: "scp ssh alias", raw: "git@work-github:owner/repo.git", want: originRef{Name: "owner/repo", Host: "work-github", SSH: true}},
		{name: "ssh URL", raw: "ssh://git@github.com/owner/repo.git", want: originRef{Name: "owner/repo", Host: "github.com", SSH: true}},
		{name: "ssh URL with port", raw: "ssh://git@github.com:22/owner/repo", want: originRef{Name: "owner/repo", Host: "github.com", SSH: true}},
		{name: "ssh URL on ssh.github.com port 443", raw: "ssh://git@ssh.github.com:443/owner/repo.git", want: originRef{Name: "owner/repo", Host: "ssh.github.com", SSH: true}},
		{name: "ssh URL without user", raw: "ssh://github.com/owner/repo", want: originRef{Name: "owner/repo", Host: "github.com", SSH: true}},
		{name: "ssh URL with alias and port and trailing slash", raw: "ssh://git@work-github:2222/prefix/owner/repo.git/", want: originRef{Name: "owner/repo", Host: "work-github", SSH: true}},
		{name: "https URL", raw: "https://github.com/owner/repo", want: originRef{Name: "owner/repo", Host: "github.com", SSH: false}},
		{name: "uppercase https scheme", raw: "HTTPS://GitHub.com/Owner/Repo.git", want: originRef{Name: "Owner/Repo", Host: "GitHub.com", SSH: false}},
		{name: "uppercase ssh scheme", raw: "SSH://git@GitHub.com/Owner/Repo.git", want: originRef{Name: "Owner/Repo", Host: "GitHub.com", SSH: true}},
		{name: "https URL with .git", raw: "https://github.com/owner/repo.git", want: originRef{Name: "owner/repo", Host: "github.com", SSH: false}},
		{name: "https URL with port and slash", raw: "https://github.com:443/owner/repo/", want: originRef{Name: "owner/repo", Host: "github.com", SSH: false}},
		{name: "https URL with user and password", raw: "https://user:secret@github.com/owner/repo.git", want: originRef{Name: "owner/repo", Host: "github.com", SSH: false}},
		{name: "https URL preserves case", raw: "https://GitHub.com/Owner/Repo.git", want: originRef{Name: "Owner/Repo", Host: "GitHub.com", SSH: false}},
		{name: "https URL takes last two segments", raw: "https://github.com/a/b/owner/repo.git", want: originRef{Name: "owner/repo", Host: "github.com", SSH: false}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseOrigin(tc.raw)
			if err != nil {
				t.Fatalf("parseOrigin(%q) error = %v", tc.raw, err)
			}
			if got != tc.want {
				t.Errorf("parseOrigin(%q) = %+v, want %+v", tc.raw, got, tc.want)
			}
		})
	}
}

// TestParseOriginRejected checks every rejected remote address form.
func TestParseOriginRejected(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		raw  string
	}{
		{name: "empty", raw: ""},
		{name: "git scheme", raw: "git://github.com/owner/repo.git"},
		{name: "http scheme", raw: "http://github.com/owner/repo.git"},
		{name: "file scheme", raw: "file:///tmp/owner/repo"},
		{name: "git scheme without slashes", raw: "git:github.com/owner/repo.git"},
		{name: "https scheme without slashes", raw: "https:github.com/owner/repo.git"},
		{name: "ssh scheme without slashes", raw: "ssh:git@github.com/owner/repo.git"},
		{name: "absolute local path", raw: "/tmp/owner/repo"},
		{name: "relative local path", raw: "./owner/repo"},
		{name: "parent local path", raw: "../owner/repo"},
		{name: "bare owner/repo", raw: "owner/repo"},
		{name: "scp too few segments", raw: "git@github.com:owner"},
		{name: "scp empty path", raw: "git@github.com:"},
		{name: "scp slash only", raw: "git@github.com:/"},
		{name: "scp trailing slash leaves one segment", raw: "git@github.com:owner/"},
		{name: "scp .git only segment", raw: "git@github.com:owner/.git"},
		{name: "scp missing colon", raw: "git@github.com"},
		{name: "scp option-like host", raw: "-oProxyCommand=bad:owner/repo"},
		{name: "scp option-like user host", raw: "git@-oProxyCommand=bad:owner/repo"},
		{name: "scp empty user", raw: "@github.com:owner/repo"},
		{name: "scp whitespace", raw: "git@github.com:owner/repo extra"},
		{name: "https no path", raw: "https://github.com/"},
		{name: "https one segment", raw: "https://github.com/owner"},
		{name: "https one segment trailing slash", raw: "https://github.com/owner/"},
		{name: "https missing host", raw: "https:///owner/repo"},
		{name: "https query", raw: "https://github.com/owner/repo?x=1"},
		{name: "https fragment", raw: "https://github.com/owner/repo#main"},
		{name: "https invalid port", raw: "https://github.com:notaport/owner/repo"},
		{name: "ssh missing host", raw: "ssh:///owner/repo"},
		{name: "ssh no path", raw: "ssh://github.com"},
		{name: "ssh one segment", raw: "ssh://github.com/owner"},
		{name: "whitespace", raw: "https://github.com/owner/repo "},
		{name: "bracketed ssh port host", raw: "[git@github.com:22]:o/r"},
		{name: "scp-like user with password", raw: "alice:SECRET@github.com:o/r.git"},
		{name: "owner with bracket", raw: "https://github.com/owner]x/repo"},
		{name: "owner with at sign", raw: "https://github.com/ow@ner/repo"},
		{name: "repo with at sign", raw: "https://github.com/owner/re@po"},
		{name: "owner with plus", raw: "https://github.com/own+er/repo"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseOrigin(tc.raw)
			if err == nil {
				t.Fatalf("parseOrigin(%q) = %+v, want error", tc.raw, got)
			}
		})
	}
}

// TestOriginHostChecks checks host normalization and GitHub recognition.
func TestOriginHostChecks(t *testing.T) {
	t.Parallel()

	cases := []struct {
		host string
		want bool
	}{
		{host: "github.com", want: true},
		{host: "GitHub.COM", want: true},
		{host: "ssh.github.com", want: true},
		{host: "SSH.GITHUB.COM", want: true},
		{host: "github.com:443", want: false},
		{host: "gitlab.com", want: false},
		{host: "work-github", want: false},
		{host: "github.com.", want: false},
		{host: "", want: false},
	}
	for _, tc := range cases {
		if got := isGitHubHost(tc.host); got != tc.want {
			t.Errorf("isGitHubHost(%q) = %v, want %v", tc.host, got, tc.want)
		}
	}
}

// TestLocateAcceptedOriginForms checks that Locate finds the clone and the
// owner/repo name for every accepted origin form, including SSH aliases and
// GitHub SSH over port 443 (REQ-operations-006).
func TestLocateAcceptedOriginForms(t *testing.T) {
	env := sandbox.Setup(t)
	originInstallFakeSSH(t, originSSHConfig)
	m := newModule(Options{Clock: testclock.New(originStart)}, nil)
	ctx := context.Background()

	repo := env.Repo("example/app")
	clone := repo.Path()
	wantClone := originRealPath(t, clone)
	cases := []struct {
		name     string
		raw      string
		wantName string
	}{
		{name: "scp with user and .git", raw: "git@github.com:example/app.git", wantName: "example/app"},
		{name: "scp without user", raw: "github.com:example/app.git", wantName: "example/app"},
		{name: "scp without .git", raw: "git@github.com:example/app", wantName: "example/app"},
		{name: "scp with trailing slash", raw: "git@github.com:example/app.git/", wantName: "example/app"},
		{name: "scp with last two segments", raw: "git@github.com:prefix/more/example/app.git", wantName: "example/app"},
		{name: "scp preserves case and old name", raw: "git@GITHUB.COM:OldOwner/OldRepo.git", wantName: "OldOwner/OldRepo"},
		{name: "ssh.github.com scp", raw: "git@ssh.github.com:example/app.git", wantName: "example/app"},
		{name: "ssh URL", raw: "ssh://git@github.com/example/app.git", wantName: "example/app"},
		{name: "ssh URL with port", raw: "ssh://git@github.com:22/example/app", wantName: "example/app"},
		{name: "REQ-operations-006 ssh.github.com over 443", raw: "ssh://git@ssh.github.com:443/example/app.git", wantName: "example/app"},
		{name: "REQ-operations-006 github.com configured for port 443", raw: "git@github.com:example/app.git", wantName: "example/app"},
		{name: "https URL", raw: "https://github.com/example/app", wantName: "example/app"},
		{name: "https URL with .git and slash", raw: "https://github.com/example/app.git/", wantName: "example/app"},
		{name: "https URL with port and prefix", raw: "https://github.com:443/prefix/example/app.git", wantName: "example/app"},
		{name: "https URL with credentials", raw: "https://user:secret@github.com/example/app.git", wantName: "example/app"},
		{name: "ssh config alias", raw: "git@work-github:example/app.git", wantName: "example/app"},
		{name: "ssh config alias URL with port", raw: "ssh://git@work-github:2222/example/app", wantName: "example/app"},
		{name: "ssh config alias to ssh.github.com", raw: "git@work-ssh443:example/app.git", wantName: "example/app"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			originSetURL(t, repo, clone, tc.raw)
			gotClone, gotName, err := m.Locate(ctx, clone)
			if err != nil {
				t.Fatalf("Locate(%q) error = %v", tc.raw, err)
			}
			if gotClone != wantClone {
				t.Errorf("Locate(%q) clone = %q, want %q", tc.raw, gotClone, wantClone)
			}
			if gotName != tc.wantName {
				t.Errorf("Locate(%q) name = %q, want %q", tc.raw, gotName, tc.wantName)
			}
		})
	}
}

// TestLocateRejectsInvalidInput checks the four rejected directory and origin
// cases, all with invalid-argument.
func TestLocateRejectsInvalidInput(t *testing.T) {
	env := sandbox.Setup(t)
	originInstallFakeSSH(t, originSSHConfig)
	m := newModule(Options{Clock: testclock.New(originStart)}, nil)
	ctx := context.Background()

	t.Run("relative path", func(t *testing.T) {
		clone, name, err := m.Locate(ctx, "example/app")
		if clone != "" || name != "" {
			t.Errorf("Locate = %q, %q on error", clone, name)
		}
		originRequireCode(t, err, apperr.InvalidArgument)
	})

	t.Run("missing directory", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "missing")
		clone, name, err := m.Locate(ctx, dir)
		if clone != "" || name != "" {
			t.Errorf("Locate = %q, %q on error", clone, name)
		}
		originRequireCode(t, err, apperr.InvalidArgument)
	})

	t.Run("not a git repository", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(dir))
		clone, name, err := m.Locate(ctx, dir)
		if clone != "" || name != "" {
			t.Errorf("Locate = %q, %q on error", clone, name)
		}
		e := originRequireCode(t, err, apperr.InvalidArgument)
		if e.Detail == "" {
			t.Errorf("invalid-argument detail is empty")
		}
	})

	t.Run("no origin", func(t *testing.T) {
		repo := env.Repo("example/no-origin")
		clone := repo.Path()
		if _, err := repo.Git(clone, "remote", "remove", "origin"); err != nil {
			t.Fatalf("remove origin: %v", err)
		}
		gotClone, name, err := m.Locate(ctx, clone)
		if gotClone != "" || name != "" {
			t.Errorf("Locate = %q, %q on error", gotClone, name)
		}
		originRequireCode(t, err, apperr.InvalidArgument)
	})

	t.Run("non-GitHub SSH origin", func(t *testing.T) {
		repo := env.Repo("example/non-github-ssh")
		clone := repo.Path()
		originSetURL(t, repo, clone, "git@gitlab-alias:example/non-github-ssh.git")
		gotClone, name, err := m.Locate(ctx, clone)
		if gotClone != "" || name != "" {
			t.Errorf("Locate = %q, %q on error", gotClone, name)
		}
		originRequireCode(t, err, apperr.InvalidArgument)
	})

	t.Run("non-GitHub HTTPS origin ignores SSH alias", func(t *testing.T) {
		repo := env.Repo("example/non-github-https")
		clone := repo.Path()
		originSetURL(t, repo, clone, "https://gitlab.example.com/example/non-github-https.git")
		gotClone, name, err := m.Locate(ctx, clone)
		if gotClone != "" || name != "" {
			t.Errorf("Locate = %q, %q on error", gotClone, name)
		}
		originRequireCode(t, err, apperr.InvalidArgument)
	})

	t.Run("unsupported schemes and local paths", func(t *testing.T) {
		repo := env.Repo("example/unsupported")
		clone := repo.Path()
		for _, raw := range []string{
			"git://github.com/example/unsupported.git",
			"http://github.com/example/unsupported.git",
			"/tmp/example/unsupported",
			"https://github.com/example",
		} {
			originSetURL(t, repo, clone, raw)
			gotClone, name, err := m.Locate(ctx, clone)
			if gotClone != "" || name != "" {
				t.Errorf("Locate(%q) = %q, %q on error", raw, gotClone, name)
			}
			originRequireCode(t, err, apperr.InvalidArgument)
		}
	})
}

// TestLocateErrorHidesOriginPassword checks that addresses quoted in errors omit
// user names and passwords.
func TestLocateErrorHidesOriginPassword(t *testing.T) {
	env := sandbox.Setup(t)
	originInstallFakeSSH(t, originSSHConfig)
	m := newModule(Options{Clock: testclock.New(originStart)}, nil)
	ctx := context.Background()
	repo := env.Repo("example/hidden")
	clone := repo.Path()

	cases := []struct {
		name   string
		raw    string
		secret []string
	}{
		{
			name:   "non-GitHub HTTPS host",
			raw:    "https://alice:supersecret@gitlab.example.com/example/hidden.git",
			secret: []string{"alice", "supersecret"},
		},
		{
			name:   "parse failure on short path",
			raw:    "https://alice:supersecret@github.com/example",
			secret: []string{"alice", "supersecret"},
		},
		{
			name:   "unsupported scheme",
			raw:    "git://alice:supersecret@github.com/example/hidden.git",
			secret: []string{"alice", "supersecret"},
		},
		{
			name:   "SSH user in scp address",
			raw:    "git@gitlab-alias:example/hidden.git",
			secret: []string{"git@"},
		},
		{
			name:   "password with slash",
			raw:    "https://alice:pa/ss@github.com/o/r.git",
			secret: []string{"alice", "pa/ss", "ss@"},
		},
		{
			name:   "password with fragment character",
			raw:    "https://alice:pa#ss@github.com/o/r.git",
			secret: []string{"alice", "pa#ss", "ss@"},
		},
		{
			name:   "password with query character",
			raw:    "https://alice:pa?ss@gitlab.example.com/o/r.git",
			secret: []string{"alice", "pa?ss", "ss@"},
		},
		{
			name:   "query token",
			raw:    "https://github.com/o/r.git?access_token=SECRET",
			secret: []string{"access_token", "SECRET"},
		},
		{
			name:   "scp-like password",
			raw:    "alice:SECRET@github.com:o/r.git",
			secret: []string{"alice", "SECRET"},
		},
		{
			name:   "path segment with credentials",
			raw:    "https://alice:12/SECRET@github.com/example/app.git",
			secret: []string{"alice", "12", "SECRET"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			originSetURL(t, repo, clone, tc.raw)
			_, _, err := m.Locate(ctx, clone)
			e := originRequireCode(t, err, apperr.InvalidArgument)
			for _, secret := range tc.secret {
				if strings.Contains(err.Error(), secret) {
					t.Errorf("error %q contains %q", err.Error(), secret)
				}
				if strings.Contains(e.Detail, secret) {
					t.Errorf("detail %q contains %q", e.Detail, secret)
				}
			}
			if strings.Contains(e.Detail, "@") {
				t.Errorf("detail %q retains user info", e.Detail)
			}
		})
	}
}

// TestLocateSSHLookupFailure checks that a failed SSH host lookup is treated as
// not resolving the origin to GitHub.
func TestLocateSSHLookupFailure(t *testing.T) {
	env := sandbox.Setup(t)
	m := newModule(Options{Clock: testclock.New(originStart)}, nil)
	repo := env.Repo("example/ssh-failure")
	clone := repo.Path()
	originSetURL(t, repo, clone, "git@broken-alias:example/ssh-failure.git")

	fakeDir := t.TempDir()
	script := filepath.Join(fakeDir, "ssh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nprintf '%s\\n' 'ssh: connect failed' >&2\nexit 1\n"), 0o700); err != nil {
		t.Fatalf("write fake ssh: %v", err)
	}
	t.Setenv("PATH", fakeDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	gotClone, name, err := m.Locate(context.Background(), clone)
	if gotClone != "" || name != "" {
		t.Errorf("Locate = %q, %q on error", gotClone, name)
	}
	originRequireCode(t, err, apperr.InvalidArgument)
}

// TestLocateSSHHostTimeout checks that SSH host lookup stops at 10 seconds on
// the injected clock and is treated as not resolving to GitHub.
func TestLocateSSHHostTimeout(t *testing.T) {
	env := sandbox.Setup(t)
	clk := testclock.New(originStart)
	m := newModule(Options{Clock: clk}, nil)
	repo := env.Repo("example/slow-ssh")
	clone := repo.Path()
	originSetURL(t, repo, clone, "git@slow-alias:example/slow-ssh.git")

	fakeDir := t.TempDir()
	marker := filepath.Join(t.TempDir(), "ssh-started")
	script := filepath.Join(fakeDir, "ssh")
	body := "#!/bin/sh\nprintf 'started' > " + originShellQuote(marker) + "\nexec sleep 30\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatalf("write fake ssh: %v", err)
	}
	t.Setenv("PATH", fakeDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	type locateResult struct {
		clone string
		name  string
		err   error
	}
	resultCh := make(chan locateResult, 1)
	go func() {
		gotClone, gotName, err := m.Locate(context.Background(), clone)
		resultCh <- locateResult{clone: gotClone, name: gotName, err: err}
	}()

	originWaitFor(t, "ssh start", func() bool {
		_, err := os.Stat(marker)
		return err == nil
	})
	originWaitFor(t, "SSH host lookup deadline", func() bool {
		return clk.Waiters() > 0
	})
	clk.Advance(9 * time.Second)
	if got := clk.Waiters(); got != 1 {
		t.Fatalf("Waiters() after 9s = %d, want 1", got)
	}
	select {
	case res := <-resultCh:
		t.Fatalf("Locate returned before the 10s SSH host lookup deadline: %+v", res)
	default:
	}
	clk.Advance(time.Second)
	if got := clk.Waiters(); got != 0 {
		t.Errorf("Waiters() after 10s = %d, want 0", got)
	}

	select {
	case res := <-resultCh:
		if res.clone != "" || res.name != "" {
			t.Errorf("Locate = %q, %q on error", res.clone, res.name)
		}
		originRequireCode(t, res.err, apperr.InvalidArgument)
	case <-time.After(5 * time.Second):
		t.Fatal("Locate did not return after SSH host lookup deadline")
	}
}

// TestLocateSSHCanceled checks that canceling the caller's context during an
// SSH host lookup returns the cancellation cause unchanged.
func TestLocateSSHCanceled(t *testing.T) {
	env := sandbox.Setup(t)
	clk := testclock.New(originStart)
	m := newModule(Options{Clock: clk}, nil)
	repo := env.Repo("example/ssh-canceled")
	clone := repo.Path()
	originSetURL(t, repo, clone, "git@slow-alias:example/ssh-canceled.git")

	fakeDir := t.TempDir()
	marker := filepath.Join(t.TempDir(), "ssh-started")
	script := filepath.Join(fakeDir, "ssh")
	body := "#!/bin/sh\nprintf 'started' > " + originShellQuote(marker) + "\nexec sleep 30\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatalf("write fake ssh: %v", err)
	}
	t.Setenv("PATH", fakeDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	cause := errors.New("caller stopped")
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	type locateResult struct {
		clone string
		name  string
		err   error
	}
	resultCh := make(chan locateResult, 1)
	go func() {
		gotClone, gotName, err := m.Locate(ctx, clone)
		resultCh <- locateResult{clone: gotClone, name: gotName, err: err}
	}()

	originWaitFor(t, "ssh start", func() bool {
		_, err := os.Stat(marker)
		return err == nil
	})
	originWaitFor(t, "SSH host lookup wait", func() bool {
		return clk.Waiters() > 0
	})
	cancel(cause)

	select {
	case res := <-resultCh:
		if res.clone != "" || res.name != "" {
			t.Errorf("Locate = %q, %q on error", res.clone, res.name)
		}
		if !errors.Is(res.err, cause) {
			t.Errorf("Locate error = %v, want cancellation cause %v", res.err, cause)
		}
		if code, ok := apperr.CodeOf(res.err); ok {
			t.Errorf("Locate error has apperr code %q, want none", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Locate did not return after context cancellation")
	}
}

// TestLocateCloneKinds checks that subdirectories, linked worktrees and bare
// repositories all resolve to their clone.
func TestLocateCloneKinds(t *testing.T) {
	env := sandbox.Setup(t)
	m := newModule(Options{Clock: testclock.New(originStart)}, nil)
	ctx := context.Background()

	repo := env.Repo("example/app")
	clone := repo.Path()
	wantClone := originRealPath(t, clone)
	repo.Commit(clone, map[string]string{"nested/deep/file.txt": "content\n"})
	subdir := filepath.Join(clone, "nested", "deep")

	gotClone, gotName, err := m.Locate(ctx, subdir)
	if err != nil {
		t.Fatalf("Locate(subdirectory) error = %v", err)
	}
	if gotClone != wantClone || gotName != "example/app" {
		t.Errorf("Locate(subdirectory) = %q, %q, want %q, example/app", gotClone, gotName, wantClone)
	}

	worktree := repo.Worktree(clone, "feature/locate")
	gotClone, gotName, err = m.Locate(ctx, worktree)
	if err != nil {
		t.Fatalf("Locate(worktree) error = %v", err)
	}
	if gotClone != wantClone || gotName != "example/app" {
		t.Errorf("Locate(worktree) = %q, %q, want %q, example/app", gotClone, gotName, wantClone)
	}

	bare := filepath.Join(t.TempDir(), "bare.git")
	originRunGit(t, filepath.Dir(bare), "init", "--bare", "-q", "-b", "main", bare)
	originRunGit(t, bare, "config", "remote.origin.url", "git@github.com:example/bare.git")
	wantBare := originRealPath(t, bare)
	gotClone, gotName, err = m.Locate(ctx, bare)
	if err != nil {
		t.Fatalf("Locate(bare) error = %v", err)
	}
	if gotClone != wantBare || gotName != "example/bare" {
		t.Errorf("Locate(bare) = %q, %q, want %q, example/bare", gotClone, gotName, wantBare)
	}
}

// TestLocateSubmodule checks that a submodule and its subdirectories resolve to
// the submodule's git directory and project rather than the superproject's.
func TestLocateSubmodule(t *testing.T) {
	env := sandbox.Setup(t)
	m := newModule(Options{Clock: testclock.New(originStart)}, nil)
	ctx := context.Background()
	repo := env.Repo("example/sub")
	super := t.TempDir()
	sub := originMakeSubmodule(t, repo, super)
	if _, err := repo.Git(super, "remote", "add", "origin", "https://github.com/example/super.git"); err != nil {
		t.Fatalf("configure superproject origin: %v", err)
	}
	if _, err := repo.Git(sub, "config", "remote.origin.url", "https://github.com/example/sub.git"); err != nil {
		t.Fatalf("configure submodule origin: %v", err)
	}
	subdir := filepath.Join(sub, "nested")
	repo.Edit(super, func() {
		if err := os.MkdirAll(subdir, 0o700); err != nil {
			t.Fatalf("create submodule subdirectory: %v", err)
		}
	})
	wantClone := originRealPath(t, filepath.Join(super, ".git", "modules", "sub"))
	for _, dir := range []string{sub, subdir} {
		gotClone, gotName, err := m.Locate(ctx, dir)
		if err != nil {
			t.Fatalf("Locate(%s) error = %v", dir, err)
		}
		if gotClone != wantClone || gotName != "example/sub" {
			t.Errorf("Locate(%s) = %q, %q, want %q, example/sub", dir, gotClone, gotName, wantClone)
		}
	}
	gotClone, gotName, err := m.Locate(ctx, super)
	if err != nil {
		t.Fatalf("Locate(superproject) error = %v", err)
	}
	wantSuper := originRealPath(t, super)
	if gotClone != wantSuper || gotName != "example/super" {
		t.Errorf("Locate(superproject) = %q, %q, want %q, example/super", gotClone, gotName, wantSuper)
	}
}

func originRealPath(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatalf("resolve symlinks in %s: %v", path, err)
	}
	return resolved
}

func originMakeSubmodule(t *testing.T, repo *sandbox.Repo, super string) string {
	t.Helper()
	if _, err := repo.Git(super, "init", "-q", "-b", "main"); err != nil {
		t.Fatalf("init superproject: %v", err)
	}
	if _, err := repo.Git(super, "submodule", "add", "-q", repo.Path(), "sub"); err != nil {
		t.Fatalf("add submodule: %v", err)
	}
	return filepath.Join(super, "sub")
}

// TestLocateLocalGitFailures checks that local git failures outside the
// rejection table return external-unavailable with git's error.
func TestLocateLocalGitFailures(t *testing.T) {
	sandbox.Setup(t)
	clk := testclock.New(originStart)
	ctx := context.Background()

	t.Run("git executable missing", func(t *testing.T) {
		gitPath := filepath.Join(t.TempDir(), "no-such-git")
		m := newModule(Options{Clock: clk, Git: gitPath}, nil)
		_, _, err := m.Locate(ctx, t.TempDir())
		e := originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(e.Detail, "no-such-git") {
			t.Errorf("detail %q does not carry git's error", e.Detail)
		}
	})

	t.Run("dubious ownership", func(t *testing.T) {
		scriptDir := t.TempDir()
		script := filepath.Join(scriptDir, "git")
		body := `#!/bin/sh
printf '%s\n' "fatal: detected dubious ownership in repository at '/tmp/example'" >&2
exit 128
`
		if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
			t.Fatalf("write fake git: %v", err)
		}
		m := newModule(Options{Clock: clk, Git: script}, nil)
		_, _, err := m.Locate(ctx, t.TempDir())
		e := originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(e.Detail, "dubious ownership") {
			t.Errorf("detail %q does not carry git's error", e.Detail)
		}
	})

	t.Run("origin config read fails", func(t *testing.T) {
		scriptDir := t.TempDir()
		script := filepath.Join(scriptDir, "git")
		body := `#!/bin/sh
case "$*" in
  *"worktree list"*)
    printf 'worktree /tmp/example-clone\000'
    exit 0
    ;;
esac
printf '%s\n' 'fatal: bad config' >&2
exit 128
`
		if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
			t.Fatalf("write fake git: %v", err)
		}
		m := newModule(Options{Clock: clk, Git: script}, nil)
		_, _, err := m.Locate(ctx, t.TempDir())
		e := originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(e.Detail, "bad config") {
			t.Errorf("detail %q does not carry git's error", e.Detail)
		}
	})
}

func originRequireCode(t *testing.T, err error, want apperr.Code) *apperr.Error {
	t.Helper()
	if err == nil {
		t.Fatalf("error = nil, want %s", want)
	}
	code, ok := apperr.CodeOf(err)
	if !ok {
		t.Fatalf("error %v has no apperr code, want %s", err, want)
	}
	if code != want {
		t.Fatalf("error code = %s, want %s (error: %v)", code, want, err)
	}
	var appErr *apperr.Error
	if !errors.As(err, &appErr) {
		t.Fatalf("error %v does not contain *apperr.Error", err)
	}
	return appErr
}

func originSetURL(t *testing.T, repo *sandbox.Repo, clone, raw string) {
	t.Helper()
	if _, err := repo.Git(clone, "config", "remote.origin.url", raw); err != nil {
		t.Fatalf("set origin URL %q: %v", raw, err)
	}
}

func originInstallFakeSSH(t *testing.T, config string) {
	t.Helper()
	realSSH, err := exec.LookPath("ssh")
	if err != nil {
		t.Fatalf("ssh not found in PATH: %v", err)
	}
	dir := t.TempDir()
	configPath := filepath.Join(dir, "ssh_config")
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatalf("write ssh config: %v", err)
	}
	scriptPath := filepath.Join(dir, "ssh")
	body := "#!/bin/sh\nexec " + originShellQuote(realSSH) + " -F " + originShellQuote(configPath) + " \"$@\"\n"
	if err := os.WriteFile(scriptPath, []byte(body), 0o700); err != nil {
		t.Fatalf("write fake ssh: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func originShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func originRunGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "maintenance.auto=false", "-c", "gc.auto=0", "-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func originWaitFor(t *testing.T, what string, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ready() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		runtime.Gosched()
	}
}
