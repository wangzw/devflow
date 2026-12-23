package external

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	speedlog "github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external/git"
	"github.com/wangzw/devflow/internal/external/github"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/sandbox"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

const registerGitHubTimeout = 20 * time.Second

type registerLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *registerLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *registerLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func registerCapturedContext() (context.Context, *registerLogBuffer) {
	buf := &registerLogBuffer{}
	logger := slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return speedlog.WithLogger(context.Background(), logger), buf
}

func registerRequireCode(t *testing.T, err error, want apperr.Code) *apperr.Error {
	t.Helper()
	return originRequireCode(t, err, want)
}

func registerAssertFailure(t *testing.T, f *fixture, path, target string, want apperr.Code) *apperr.Error {
	t.Helper()
	before := dbtest.Dump(t, f.DB)
	_, err := f.M.Register(t.Context(), path, target)
	appErr := registerRequireCode(t, err, want)
	if after := dbtest.Dump(t, f.DB); after != before {
		t.Errorf("database changed after failed Register\nbefore:\n%s\nafter:\n%s", before, after)
	}
	return appErr
}

func registerAssertClones(t *testing.T, f *fixture, id ProjectID, wantRegistered string, wantAll []cloneRow) {
	t.Helper()
	registered, all, err := f.M.clonesOf(f.DB, id)
	if err != nil {
		t.Fatalf("clonesOf(%d): %v", id, err)
	}
	want := slices.Clone(wantAll)
	slices.SortFunc(want, func(a, b cloneRow) int {
		return strings.Compare(a.Path, b.Path)
	})
	if registered != wantRegistered || !reflect.DeepEqual(all, want) {
		t.Errorf("clonesOf(%d) = %q, %+v; want %q, %+v", id, registered, all, wantRegistered, want)
	}
}

func registerWriteFaultModule(fault *dbtest.WriteFault) core.Module {
	return core.Module{
		Name:      "test-register-write-fault",
		Resources: []any{fault.Plugin()},
	}
}

func registerSetHeads(f *fixture, project string, heads func() map[string]string) {
	f.GitHub.SetRepo(project, fakegithub.Repo{Heads: heads})
}

func registerCreateBranch(t *testing.T, repo *sandbox.Repo, clone, branch string, files map[string]string) string {
	t.Helper()
	if _, err := repo.Git(clone, "checkout", "-q", "-b", branch); err != nil {
		t.Fatalf("create branch %s: %v", branch, err)
	}
	commit := repo.Commit(clone, files)
	repo.Push(clone, branch)
	if _, err := repo.Git(clone, "checkout", "-q", "main"); err != nil {
		t.Fatalf("return to main: %v", err)
	}
	return commit
}

func registerAdvanceBranch(t *testing.T, repo *sandbox.Repo, clone, branch string, files map[string]string) string {
	t.Helper()
	if _, err := repo.Git(clone, "checkout", "-q", branch); err != nil {
		t.Fatalf("checkout branch %s: %v", branch, err)
	}
	commit := repo.Commit(clone, files)
	repo.Push(clone, branch)
	if _, err := repo.Git(clone, "checkout", "-q", "main"); err != nil {
		t.Fatalf("return to main: %v", err)
	}
	return commit
}

// TestRegisterREQOperations006 checks registration from a clone path, rejection
// of non-repositories and missing GitHub origins, and SSH over port 443.
func TestRegisterREQOperations006(t *testing.T) {
	f := newFixture(t)
	originInstallFakeSSH(t, originSSHConfig)
	ctx := context.Background()

	repo := f.Repo("example/app")
	project, err := f.M.Register(ctx, repo.Path(), "")
	if err != nil {
		t.Fatalf("Register(example/app): %v", err)
	}
	if project.Name != "example/app" || project.Target != "main" {
		t.Errorf("project = %+v, want name example/app and target main", project)
	}
	if want := repo.RemoteHeads()["main"]; project.Baseline != want {
		t.Errorf("baseline = %q, want %q", project.Baseline, want)
	}

	t.Run("ssh over 443", func(t *testing.T) {
		sshRepo := f.Repo("example/ssh443")
		originSetURL(t, sshRepo, sshRepo.Path(), "ssh://git@ssh.github.com:443/example/ssh443.git")
		got, err := f.M.Register(ctx, sshRepo.Path(), "")
		if err != nil {
			t.Fatalf("Register(ssh443): %v", err)
		}
		if got.Name != "example/ssh443" {
			t.Errorf("name = %q, want example/ssh443", got.Name)
		}
	})

	t.Run("ssh config sends github.com over 443", func(t *testing.T) {
		sshRepo := f.Repo("example/port443")
		originSetURL(t, sshRepo, sshRepo.Path(), "git@github.com:example/port443.git")
		got, err := f.M.Register(ctx, sshRepo.Path(), "")
		if err != nil {
			t.Fatalf("Register(port443): %v", err)
		}
		if got.Name != "example/port443" {
			t.Errorf("name = %q, want example/port443", got.Name)
		}
	})

	t.Run("not a git repository", func(t *testing.T) {
		appErr := registerAssertFailure(t, f, t.TempDir(), "", apperr.InvalidArgument)
		if appErr.Detail == "" {
			t.Error("detail is empty")
		}
	})

	t.Run("no origin", func(t *testing.T) {
		repo := f.Env.Repo("example/no-origin")
		clone := repo.Path()
		if _, err := repo.Git(clone, "remote", "remove", "origin"); err != nil {
			t.Fatalf("remove origin: %v", err)
		}
		appErr := registerAssertFailure(t, f, clone, "", apperr.InvalidArgument)
		if appErr.Detail == "" {
			t.Error("detail is empty")
		}
	})
}

// TestRegisterSSHAlias checks that Register resolves an SSH config alias to
// github.com and rejects an alias that resolves elsewhere.
func TestRegisterSSHAlias(t *testing.T) {
	f := newFixture(t)
	originInstallFakeSSH(t, originSSHConfig)
	ctx := context.Background()

	t.Run("alias resolves to github.com", func(t *testing.T) {
		repo := f.Repo("example/work-alias")
		clone := repo.Path()
		registerConfigureAliasRewrite(t, repo, clone, "example/work-alias", "git@work-github:")
		originSetURL(t, repo, clone, "git@work-github:example/work-alias.git")

		got, err := f.M.Register(ctx, clone, "")
		if err != nil {
			t.Fatalf("Register through SSH alias: %v", err)
		}
		if got.Name != "example/work-alias" {
			t.Errorf("name = %q, want example/work-alias", got.Name)
		}
	})

	t.Run("alias resolves elsewhere", func(t *testing.T) {
		repo := f.Repo("example/not-github")
		clone := repo.Path()
		originSetURL(t, repo, clone, "git@gitlab-alias:example/not-github.git")
		appErr := registerAssertFailure(t, f, clone, "", apperr.InvalidArgument)
		if !strings.Contains(appErr.Detail, "host does not match") {
			t.Errorf("detail = %q, want host mismatch", appErr.Detail)
		}
	})
}

// TestRegisterREQOperations008 checks that registration keeps GitHub's casing
// and lookup is case-insensitive.
func TestRegisterREQOperations008(t *testing.T) {
	f := newFixture(t)
	repo := f.Repo("example/app")
	f.GitHub.Rename("example/app", "Example/App")

	project, err := f.M.Register(t.Context(), repo.Path(), "")
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if project.Name != "Example/App" {
		t.Errorf("name = %q, want Example/App", project.Name)
	}
	found, err := f.M.Find(f.DB, "example/app")
	if err != nil {
		t.Fatalf("Find(example/app): %v", err)
	}
	if found.ID != project.ID || found.Name != "Example/App" {
		t.Errorf("Find = %+v, want id %d and name Example/App", found, project.ID)
	}
}

// TestRegisterREQOperations010 checks that re-registering after a GitHub rename
// updates the project name while keeping its ID.
func TestRegisterREQOperations010(t *testing.T) {
	f := newFixture(t)
	repo := f.Repo("example/app")
	first := f.Register("example/app")

	f.GitHub.Rename("example/app", "example/core")
	second, err := f.M.Register(t.Context(), repo.Path(), "")
	if err != nil {
		t.Fatalf("Register after rename: %v", err)
	}
	if second.ID != first.ID {
		t.Errorf("id = %d, want %d", second.ID, first.ID)
	}
	if second.Name != "example/core" {
		t.Errorf("name = %q, want example/core", second.Name)
	}
	if got, err := f.M.Find(f.DB, "example/core"); err != nil || got.ID != first.ID {
		t.Errorf("Find(example/core) = %+v, %v; want id %d", got, err, first.ID)
	}
	if _, err := f.M.Find(f.DB, "example/app"); err == nil {
		t.Error("Find(example/app) succeeded after rename")
	} else {
		registerRequireCode(t, err, apperr.UnknownProject)
	}
}

// TestRegisterREQOperations025 checks default and explicit target branches on
// new projects and their baselines.
func TestRegisterREQOperations025(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	repo := f.Repo("example/app")
	first, err := f.M.Register(ctx, repo.Path(), "")
	if err != nil {
		t.Fatalf("Register default target: %v", err)
	}
	if first.Target != "main" {
		t.Errorf("default target = %q, want main", first.Target)
	}
	if want := repo.RemoteHeads()["main"]; first.Baseline != want {
		t.Errorf("default baseline = %q, want %q", first.Baseline, want)
	}

	releaseRepo := f.Repo("example/release")
	releaseTip := registerCreateBranch(t, releaseRepo, releaseRepo.Path(), "release", map[string]string{"release.txt": "release\n"})
	second, err := f.M.Register(ctx, releaseRepo.Path(), "release")
	if err != nil {
		t.Fatalf("Register release target: %v", err)
	}
	if second.Target != "release" {
		t.Errorf("target = %q, want release", second.Target)
	}
	if second.Baseline != releaseTip {
		t.Errorf("baseline = %q, want %q", second.Baseline, releaseTip)
	}
	got, err := f.M.Get(f.DB, second.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Target != "release" || got.Baseline != releaseTip {
		t.Errorf("stored project = %+v, want target release and baseline %q", got, releaseTip)
	}
}

// TestRegisterREQOperations026 checks that re-registering without a target after
// a rename keeps the original target branch.
func TestRegisterREQOperations026(t *testing.T) {
	f := newFixture(t)
	repo := f.Repo("example/app")
	releaseTip := registerCreateBranch(t, repo, repo.Path(), "release", map[string]string{"release.txt": "release\n"})

	first, err := f.M.Register(t.Context(), repo.Path(), "release")
	if err != nil {
		t.Fatalf("Register with release: %v", err)
	}
	if first.Target != "release" || first.Baseline != releaseTip {
		t.Fatalf("first = %+v, want target release and baseline %q", first, releaseTip)
	}

	f.GitHub.Rename("example/app", "example/core")
	second, err := f.M.Register(t.Context(), repo.Path(), "")
	if err != nil {
		t.Fatalf("Register after rename without target: %v", err)
	}
	if second.ID != first.ID {
		t.Errorf("id = %d, want %d", second.ID, first.ID)
	}
	if second.Name != "example/core" {
		t.Errorf("name = %q, want example/core", second.Name)
	}
	if second.Target != "release" {
		t.Errorf("target = %q, want release", second.Target)
	}
	if second.Baseline != releaseTip {
		t.Errorf("baseline = %q, want unchanged %q", second.Baseline, releaseTip)
	}
}

// TestRegisterValidationFailures checks every rejected input in the Register
// failure table leaves the database unchanged.
func TestRegisterValidationFailures(t *testing.T) {
	t.Run("relative path", func(t *testing.T) {
		f := newFixture(t)
		f.Repo("example/app")
		registerAssertFailure(t, f, "example/app", "", apperr.InvalidArgument)
	})

	t.Run("not a git repository", func(t *testing.T) {
		f := newFixture(t)
		registerAssertFailure(t, f, t.TempDir(), "", apperr.InvalidArgument)
	})

	t.Run("shallow clone", func(t *testing.T) {
		f := newFixture(t)
		shallow := registerShallowClone(t, f, "example/shallow")
		appErr := registerAssertFailure(t, f, shallow, "", apperr.InvalidArgument)
		if !strings.Contains(appErr.Detail, "shallow clone") {
			t.Errorf("detail = %q, want shallow clone reason", appErr.Detail)
		}
	})

	t.Run("origin forms and hosts", func(t *testing.T) {
		f := newFixture(t)
		repo := f.Repo("example/origins")
		clone := repo.Path()
		cases := []struct {
			name string
			raw  string
		}{
			{name: "unsupported scheme", raw: "git://github.com/example/origins.git"},
			{name: "local path", raw: "/tmp/example/origins"},
			{name: "non-GitHub host", raw: "https://gitlab.example.com/example/origins.git"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				originSetURL(t, repo, clone, tc.raw)
				registerAssertFailure(t, f, clone, "", apperr.InvalidArgument)
			})
		}
	})

	t.Run("repository not visible on GitHub", func(t *testing.T) {
		f := newFixture(t)
		repo := f.Env.Repo("example/missing")
		appErr := registerAssertFailure(t, f, repo.Path(), "", apperr.InvalidArgument)
		for _, want := range []string{"may not exist", "permission", "gh"} {
			if !strings.Contains(appErr.Detail, want) {
				t.Errorf("detail = %q, want mention of %q", appErr.Detail, want)
			}
		}
	})

	t.Run("missing explicit branch", func(t *testing.T) {
		f := newFixture(t)
		repo := f.Repo("example/app")
		appErr := registerAssertFailure(t, f, repo.Path(), "release", apperr.InvalidArgument)
		if !strings.Contains(appErr.Detail, "release") {
			t.Errorf("detail = %q, want branch name", appErr.Detail)
		}
	})

	t.Run("invalid branch name sends no branch request", func(t *testing.T) {
		f := newFixture(t)
		repo := f.Repo("example/app")
		before := len(f.GitHub.Requests())
		registerAssertFailure(t, f, repo.Path(), "bad..name", apperr.InvalidArgument)
		requests := f.GitHub.Requests()[before:]
		if len(requests) != 1 {
			t.Fatalf("requests after repo read = %+v, want only the repository request", requests)
		}
		if strings.Contains(requests[0].Path, "bad..name") {
			t.Errorf("request path %q contains the invalid branch", requests[0].Path)
		}
	})

	t.Run("existing target branch gone", func(t *testing.T) {
		f := newFixture(t)
		repo := f.Repo("example/app")
		registerSetHeads(f, "example/app", func() map[string]string {
			return map[string]string{"main": repo.RemoteHeads()["main"], "release": "release-tip"}
		})
		if _, err := f.M.Register(t.Context(), repo.Path(), "release"); err != nil {
			t.Fatalf("Register release: %v", err)
		}
		registerSetHeads(f, "example/app", func() map[string]string { return map[string]string{} })
		appErr := registerAssertFailure(t, f, repo.Path(), "", apperr.InvalidArgument)
		if !strings.Contains(appErr.Detail, "specify a target branch") {
			t.Errorf("detail = %q, want request to specify target", appErr.Detail)
		}
	})

	t.Run("invalid owner or repo characters send no GitHub request", func(t *testing.T) {
		f := newFixture(t)
		repo := f.Repo("example/app")
		clone := repo.Path()
		before := len(f.GitHub.Requests())
		for _, raw := range []string{
			"[git@github.com:22]:o/r",
			"alice:SECRET@github.com:o/r.git",
			"https://github.com/own+er/app.git",
			"https://github.com/example/a@b.git",
		} {
			originSetURL(t, repo, clone, raw)
			registerAssertFailure(t, f, clone, "", apperr.InvalidArgument)
		}
		if got := len(f.GitHub.Requests()); got != before {
			t.Errorf("GitHub requests = %d, want %d", got, before)
		}
	})
}

// TestRegisterErrorHidesOriginCredentials checks that the six credential-bearing
// origin forms never leak passwords or tokens in errors, details, logs or
// GitHub request paths, and that a scp-like password sends no GitHub request.
func TestRegisterErrorHidesOriginCredentials(t *testing.T) {
	f := newFixture(t)
	repo := f.Repo("example/hidden")
	clone := repo.Path()
	cases := []struct {
		name    string
		raw     string
		secrets []string
	}{
		{name: "password with slash", raw: "https://alice:pa/ss@github.com/o/r.git", secrets: []string{"alice", "pa/ss", "ss@"}},
		{name: "password with fragment character", raw: "https://alice:pa#ss@github.com/o/r.git", secrets: []string{"alice", "pa#ss", "ss@"}},
		{name: "password with query character", raw: "https://alice:pa?ss@gitlab.example.com/o/r.git", secrets: []string{"alice", "pa?ss", "ss@"}},
		{name: "query token", raw: "https://github.com/o/r.git?access_token=SECRET", secrets: []string{"access_token", "SECRET"}},
		{name: "scp-like password", raw: "alice:SECRET@github.com:o/r.git", secrets: []string{"alice", "SECRET"}},
		{name: "path segment with credentials", raw: "https://alice:12/SECRET@github.com/example/app.git", secrets: []string{"alice", "12", "SECRET"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			originSetURL(t, repo, clone, tc.raw)
			beforeDump := dbtest.Dump(t, f.DB)
			beforeRequests := len(f.GitHub.Requests())
			ctx, logs := registerCapturedContext()
			_, err := f.M.Register(ctx, clone, "")
			appErr := registerRequireCode(t, err, apperr.InvalidArgument)
			requests := f.GitHub.Requests()[beforeRequests:]
			if tc.name == "scp-like password" && len(requests) != 0 {
				t.Errorf("requests = %+v, want none", requests)
			}
			var requestPaths []string
			for _, req := range requests {
				requestPaths = append(requestPaths, req.Path)
			}
			texts := []string{err.Error(), appErr.Detail, logs.String(), strings.Join(requestPaths, "\n")}
			for _, secret := range tc.secrets {
				for _, text := range texts {
					if strings.Contains(text, secret) {
						t.Errorf("output contains %q: %q", secret, text)
					}
				}
			}
			if after := dbtest.Dump(t, f.DB); after != beforeDump {
				t.Errorf("database changed after failed Register\nbefore:\n%s\nafter:\n%s", beforeDump, after)
			}
		})
	}
}

// TestRegisterNameConflicts checks that an occupied name is resolved by reading
// the occupant by repository ID and renaming occupants together in one write.
func TestRegisterNameConflicts(t *testing.T) {
	t.Run("occupant renamed", func(t *testing.T) {
		f := newFixture(t)
		repo := f.Repo("Example/App")
		mainHead := repo.RemoteHeads()["main"]
		first := f.Register("Example/App")
		firstRepoID := registerRepoID(t, f, first.ID)

		f.GitHub.Rename("Example/App", "Example/Old")
		f.GitHub.SetRepo("Example/App", fakegithub.Repo{
			ID:    firstRepoID + 100,
			Heads: func() map[string]string { return map[string]string{"main": mainHead} },
		})
		second, err := f.M.Register(t.Context(), repo.Path(), "")
		if err != nil {
			t.Fatalf("Register new repository at old name: %v", err)
		}
		if second.ID == first.ID || second.Name != "Example/App" {
			t.Errorf("second = %+v, want new ID and name Example/App", second)
		}
		old, err := f.M.Get(f.DB, first.ID)
		if err != nil {
			t.Fatalf("Get old project: %v", err)
		}
		if old.Name != "Example/Old" {
			t.Errorf("old project name = %q, want Example/Old", old.Name)
		}
		realClone := originRealPath(t, repo.Path())
		registerAssertClones(t, f, second.ID, realClone, []cloneRow{{Path: realClone, ByUser: true}})
		registerAssertClones(t, f, first.ID, "", []cloneRow{})
	})

	t.Run("deleted and recreated same name", func(t *testing.T) {
		f := newFixture(t)
		repo := f.Repo("example/app")
		mainHead := repo.RemoteHeads()["main"]
		first := f.Register("example/app")
		oldRepoID := registerRepoID(t, f, first.ID)

		f.GitHub.SetRepo("example/app", fakegithub.Repo{
			ID:    oldRepoID + 100,
			Heads: func() map[string]string { return map[string]string{"main": mainHead} },
		})
		second, err := f.M.Register(t.Context(), repo.Path(), "")
		if err != nil {
			t.Fatalf("Register recreated repository: %v", err)
		}
		if second.ID == first.ID || second.Name != "example/app" {
			t.Errorf("second = %+v, want new ID and name example/app", second)
		}
		old, err := f.M.Get(f.DB, first.ID)
		if err != nil {
			t.Fatalf("Get deleted project: %v", err)
		}
		wantOld := fmt.Sprintf("example/app@%d", oldRepoID)
		if old.Name != wantOld {
			t.Errorf("old project name = %q, want %q", old.Name, wantOld)
		}
		for _, name := range []string{old.Name, strings.ToUpper(old.Name)} {
			found, findErr := f.M.Find(f.DB, name)
			if findErr != nil {
				t.Fatalf("Find(%q) after rename: %v", name, findErr)
			}
			if found.ID != first.ID || found.Name != old.Name {
				t.Errorf("Find(%q) = %+v, want id %d name %q", name, found, first.ID, old.Name)
			}
		}
		projects, err := f.M.List(f.DB)
		if err != nil {
			t.Fatalf("List after rename: %v", err)
		}
		var listed string
		for _, project := range projects {
			if project.ID == first.ID {
				listed = project.Name
			}
		}
		if listed == "" {
			t.Fatalf("List after rename = %+v, want project id %d", projects, first.ID)
		}
		found, err := f.M.Find(f.DB, listed)
		if err != nil {
			t.Fatalf("Find(%q) from List: %v", listed, err)
		}
		if found.ID != first.ID {
			t.Errorf("Find(%q) from List id = %d, want %d", listed, found.ID, first.ID)
		}
	})

	t.Run("swapped names", func(t *testing.T) {
		f := newFixture(t)
		repoA := f.Repo("o/a")
		f.Repo("o/b")
		firstA := f.Register("o/a")
		firstB := f.Register("o/b")

		f.GitHub.Rename("o/a", "o/swap")
		f.GitHub.Rename("o/b", "o/a")
		f.GitHub.Rename("o/swap", "o/b")
		originSetURL(t, repoA, repoA.Path(), "https://github.com/o/b.git")

		second, err := f.M.Register(t.Context(), repoA.Path(), "")
		if err != nil {
			t.Fatalf("Register after swapping names: %v", err)
		}
		if second.ID != firstA.ID || second.Name != "o/b" {
			t.Errorf("re-registered project = %+v, want id %d name o/b", second, firstA.ID)
		}
		gotA, err := f.M.Get(f.DB, firstA.ID)
		if err != nil {
			t.Fatalf("Get first project: %v", err)
		}
		gotB, err := f.M.Get(f.DB, firstB.ID)
		if err != nil {
			t.Fatalf("Get second project: %v", err)
		}
		if gotA.Name != "o/b" || gotB.Name != "o/a" {
			t.Errorf("names after swap = %q, %q; want o/b, o/a", gotA.Name, gotB.Name)
		}
		projects, err := f.M.List(f.DB)
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(projects) != 2 {
			t.Errorf("List = %+v, want two projects", projects)
		}
	})

	t.Run("occupant lookup failure", func(t *testing.T) {
		f := newFixture(t)
		repo := f.Repo("Example/App")
		mainHead := repo.RemoteHeads()["main"]
		first := f.Register("Example/App")
		firstRepoID := registerRepoID(t, f, first.ID)

		f.GitHub.SetRepo("Example/App", fakegithub.Repo{
			ID:    firstRepoID + 100,
			Heads: func() map[string]string { return map[string]string{"main": mainHead} },
		})
		f.GitHub.Fail(fakegithub.Fault{
			Kind: "server-error",
			Path: fmt.Sprintf("/repositories/%d", firstRepoID),
		})
		registerAssertFailure(t, f, repo.Path(), "", apperr.ExternalUnavailable)
	})
}

// TestRegisterNameConflictUnavailable checks that all three unresolved name
// conflict paths return external-unavailable with the retry hint and leave the
// database unchanged.
func TestRegisterNameConflictUnavailable(t *testing.T) {
	const detail = "GitHub returned inconsistent repository names; try again later"

	t.Run("occupant keeps its name", func(t *testing.T) {
		f := newFixture(t)
		repo := f.Repo("o/same")
		insertTestProject(t, f.DB, Project{
			Name: "o/same", Target: "main", Baseline: "base", RegisteredAt: testModuleNow,
		}, 1, "/old/same")
		target := repositoryInfo{
			ID: 2, FullName: "o/same", DefaultBranch: "main",
			CloneURL: "https://github.com/o/same.git",
		}
		registerCustomGitHub(t, f, target, repo.RemoteHeads()["main"], map[int64]repositoryInfo{
			1: {ID: 1, FullName: "o/same"},
		})
		appErr := registerAssertFailure(t, f, repo.Path(), "", apperr.ExternalUnavailable)
		if appErr.Detail != detail {
			t.Errorf("detail = %q, want %q", appErr.Detail, detail)
		}
	})

	t.Run("names cycle", func(t *testing.T) {
		f := newFixture(t)
		repo := f.Repo("o/a")
		insertTestProject(t, f.DB, Project{
			Name: "o/a", Target: "main", Baseline: "base", RegisteredAt: testModuleNow,
		}, 1, "/old/a")
		insertTestProject(t, f.DB, Project{
			Name: "o/b", Target: "main", Baseline: "base", RegisteredAt: testModuleNow,
		}, 2, "/old/b")
		target := repositoryInfo{
			ID: 3, FullName: "o/a", DefaultBranch: "main",
			CloneURL: "https://github.com/o/a.git",
		}
		registerCustomGitHub(t, f, target, repo.RemoteHeads()["main"], map[int64]repositoryInfo{
			1: {ID: 1, FullName: "o/b"},
			2: {ID: 2, FullName: "o/a"},
		})
		appErr := registerAssertFailure(t, f, repo.Path(), "", apperr.ExternalUnavailable)
		if appErr.Detail != detail {
			t.Errorf("detail = %q, want %q", appErr.Detail, detail)
		}
	})

	t.Run("rounds exhausted", func(t *testing.T) {
		f := newFixture(t)
		repo := f.Repo("o/n1")
		const count = 65
		for i := 1; i <= count; i++ {
			insertTestProject(t, f.DB, Project{
				Name: fmt.Sprintf("o/n%d", i), Target: "main", Baseline: "base", RegisteredAt: testModuleNow,
			}, int64(i), fmt.Sprintf("/old/%d", i))
		}
		byID := make(map[int64]repositoryInfo, count-1)
		for i := 1; i < count; i++ {
			byID[int64(i)] = repositoryInfo{ID: int64(i), FullName: fmt.Sprintf("o/n%d", i+1)}
		}
		target := repositoryInfo{
			ID: 100, FullName: "o/n1", DefaultBranch: "main",
			CloneURL: "https://github.com/o/n1.git",
		}
		registerCustomGitHub(t, f, target, repo.RemoteHeads()["main"], byID)
		appErr := registerAssertFailure(t, f, repo.Path(), "", apperr.ExternalUnavailable)
		if appErr.Detail != detail {
			t.Errorf("detail = %q, want %q", appErr.Detail, detail)
		}
	})
}

// TestGitHubRepositoryByIDValidation checks that reading a repository by ID
// rejects a response whose ID differs from the requested one or whose full
// name is missing or malformed.
func TestGitHubRepositoryByIDValidation(t *testing.T) {
	t.Parallel()

	gh := registerFakeGit(t, "#!/bin/sh\nprintf 'test-token\\n'\n")
	cases := []struct {
		name  string
		body  string
		found bool
	}{
		{name: "valid", body: `{"id":42,"full_name":"Owner/Repo"}`, found: true},
		{name: "different id", body: `{"id":43,"full_name":"Owner/Repo"}`},
		{name: "missing name", body: `{"id":42,"full_name":""}`},
		{name: "invalid name", body: `{"id":42,"full_name":"Owner/Repo@1"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/repositories/42" {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(server.Close)
			clk := testclock.New(testModuleNow)
			client := newTestGitHubCore(t, Options{GitHubAPI: server.URL, GH: gh, Clock: clk})
			if authErr := client.Authenticate(t.Context()); authErr != nil {
				t.Fatalf("Authenticate: %v", authErr)
			}
			m := newModule(Options{Clock: clk}, nil)
			m.gh = client

			info, found, err := m.githubRepositoryByID(t.Context(), 42)
			if tc.found {
				if err != nil || !found {
					t.Fatalf("githubRepositoryByID = %+v, %v, %v; want found", info, found, err)
				}
				if info.ID != 42 || info.FullName != "Owner/Repo" {
					t.Errorf("repository = %+v, want id 42 and Owner/Repo", info)
				}
				return
			}
			if found {
				t.Errorf("found = true with repository %+v, want false", info)
			}
			if code, ok := apperr.CodeOf(err); !ok || code != apperr.ExternalUnavailable {
				t.Errorf("code = %q, %v; want external-unavailable", code, ok)
			}
		})
	}
}

func registerCustomGitHub(t *testing.T, f *fixture, target repositoryInfo, tip string, byID map[int64]repositoryInfo) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if text, ok := strings.CutPrefix(r.URL.Path, "/repositories/"); ok {
			id, err := strconv.ParseInt(text, 10, 64)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			repo, ok := byID[id]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(repo)
			return
		}
		targetPath := "/repos/" + target.FullName
		switch r.URL.Path {
		case targetPath:
			_ = json.NewEncoder(w).Encode(target)
		case targetPath + "/git/ref/heads/main":
			_ = json.NewEncoder(w).Encode(map[string]any{"object": map[string]string{"sha": tip}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	f.M.gh = newTestGitHubCore(t, Options{GitHubAPI: server.URL, GH: f.Env.GH(), Clock: f.Clock})
}

func registerRepoID(t *testing.T, f *fixture, id ProjectID) int64 {
	t.Helper()
	var repoID int64
	if err := f.DB.Raw(`SELECT repo_id FROM projects WHERE id = ?`, id).Row().Scan(&repoID); err != nil {
		t.Fatalf("read repo_id for project %d: %v", id, err)
	}
	return repoID
}

// TestRegisterEmptyRepository checks that registering from a repository with no
// commits explains that a commit must be pushed first.
func TestRegisterEmptyRepository(t *testing.T) {
	f := newFixture(t)
	repo := f.Repo("example/empty")
	registerSetHeads(f, "example/empty", func() map[string]string { return map[string]string{} })
	appErr := registerAssertFailure(t, f, repo.Path(), "", apperr.InvalidArgument)
	for _, want := range []string{"no commits", "push"} {
		if !strings.Contains(appErr.Detail, want) {
			t.Errorf("detail = %q, want mention of %q", appErr.Detail, want)
		}
	}
}

// TestRegisterRegisteredAt checks that RegisteredAt is the first registration
// time on the injected clock and does not change when re-registering.
func TestRegisterRegisteredAt(t *testing.T) {
	f := newFixture(t)
	repo := f.Repo("example/timestamp")
	registerCreateBranch(t, repo, repo.Path(), "release", map[string]string{"release.txt": "release\n"})

	first, err := f.M.Register(t.Context(), repo.Path(), "")
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if !first.RegisteredAt.Equal(fixtureStart) || first.RegisteredAt.Location() != time.UTC {
		t.Fatalf("RegisteredAt = %v, want %v UTC", first.RegisteredAt, fixtureStart)
	}

	f.Clock.Advance(time.Hour)
	f.GitHub.Rename("example/timestamp", "example/timestamp-renamed")
	renamed, err := f.M.Register(t.Context(), repo.Path(), "")
	if err != nil {
		t.Fatalf("Register after rename: %v", err)
	}
	if !renamed.RegisteredAt.Equal(fixtureStart) {
		t.Errorf("RegisteredAt after rename = %v, want %v", renamed.RegisteredAt, fixtureStart)
	}

	f.Clock.Advance(time.Hour)
	retargeted, err := f.M.Register(t.Context(), repo.Path(), "release")
	if err != nil {
		t.Fatalf("Register changed target: %v", err)
	}
	if !retargeted.RegisteredAt.Equal(fixtureStart) {
		t.Errorf("RegisteredAt after target change = %v, want %v", retargeted.RegisteredAt, fixtureStart)
	}
	got, err := f.M.Get(f.DB, first.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !got.RegisteredAt.Equal(fixtureStart) || got.RegisteredAt.Location() != time.UTC {
		t.Errorf("stored RegisteredAt = %v, want %v UTC", got.RegisteredAt, fixtureStart)
	}
}

// TestRegisterBranchSpecialCharacters checks paths and branches are escaped
// segment by segment when reading the branch tip.
func TestRegisterBranchSpecialCharacters(t *testing.T) {
	f := newFixture(t)
	repo := f.Repo("example/special")
	heads := map[string]string{
		"main":            repo.RemoteHeads()["main"],
		"feature/release": "1111111111111111111111111111111111111111",
		"a#b%c":           "2222222222222222222222222222222222222222",
	}
	registerSetHeads(f, "example/special", func() map[string]string { return heads })

	for branch, tip := range heads {
		if branch == "main" {
			continue
		}
		project, err := f.M.Register(t.Context(), repo.Path(), branch)
		if err != nil {
			t.Fatalf("Register target %q: %v", branch, err)
		}
		if project.Target != branch || project.Baseline != tip {
			t.Errorf("target %q = %+v, want baseline %q", branch, project, tip)
		}
	}
}

// TestRegisterAuthenticatesOnce checks that Register obtains credentials once
// through gh auth token before reading GitHub.
func TestRegisterAuthenticatesOnce(t *testing.T) {
	f := newFixture(t)
	repo := f.Repo("example/auth-once")
	countFile := filepath.Join(t.TempDir(), "auth-token-count")
	wrapper := registerFakeGit(t, fmt.Sprintf(`#!/bin/sh
if [ "$1" = "auth" ] && [ "$2" = "token" ]; then
  printf x >> %s
fi
exec %s "$@"
`, originShellQuote(countFile), originShellQuote(f.Env.GH())))
	f.M.gh = newTestGitHubCore(t, Options{GitHubAPI: f.GitHub.URL(), GH: wrapper, Clock: f.Clock})

	if _, err := f.M.Register(t.Context(), repo.Path(), ""); err != nil {
		t.Fatalf("Register: %v", err)
	}
	data, err := os.ReadFile(countFile)
	if err != nil {
		t.Fatalf("read count file: %v", err)
	}
	if len(data) != 1 {
		t.Errorf("gh auth token calls = %d, want 1", len(data))
	}
}

// TestRegisterGitHubFailures checks GitHub read failures return
// external-unavailable without changing the database.
func TestRegisterGitHubFailures(t *testing.T) {
	t.Run("auth per request", func(t *testing.T) {
		f := newFixture(t)
		repo := f.Repo("example/app")
		f.GitHub.Fail(fakegithub.Fault{Kind: "auth"})
		registerAssertFailure(t, f, repo.Path(), "", apperr.ExternalUnavailable)
	})

	t.Run("rate limit", func(t *testing.T) {
		f := newFixture(t)
		repo := f.Repo("example/app")
		f.GitHub.Fail(fakegithub.Fault{Kind: "rate-limit", RetryAfter: time.Minute})
		appErr := registerAssertFailure(t, f, repo.Path(), "", apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, "rate limit") {
			t.Errorf("detail = %q, want rate-limit reason", appErr.Detail)
		}
	})

	t.Run("server error", func(t *testing.T) {
		f := newFixture(t)
		repo := f.Repo("example/app")
		f.GitHub.Fail(fakegithub.Fault{Kind: "server-error"})
		registerAssertFailure(t, f, repo.Path(), "", apperr.ExternalUnavailable)
	})

	t.Run("branch ref failure", func(t *testing.T) {
		f := newFixture(t)
		repo := f.Repo("example/app")
		f.GitHub.Fail(fakegithub.Fault{Kind: "server-error", Path: "/repos/example/app/git/ref"})
		registerAssertFailure(t, f, repo.Path(), "", apperr.ExternalUnavailable)
	})

	t.Run("authenticate", func(t *testing.T) {
		f := newFixture(t)
		repo := f.Repo("example/app")
		f.M.gh = newTestGitHubCore(t, Options{
			GitHubAPI: f.GitHub.URL(),
			GH:        filepath.Join(t.TempDir(), "missing-gh"),
			Clock:     f.Clock,
		})
		registerAssertFailure(t, f, repo.Path(), "", apperr.ExternalUnavailable)
	})

	t.Run("request timeout", func(t *testing.T) {
		f := newFixture(t)
		repo := f.Repo("example/app")
		f.GitHub.Fail(fakegithub.Fault{Kind: "timeout", Times: 1})
		before := dbtest.Dump(t, f.DB)
		result := make(chan error, 1)
		go func() {
			_, err := f.M.Register(context.Background(), repo.Path(), "")
			result <- err
		}()
		originWaitFor(t, "GitHub request", func() bool {
			return len(f.GitHub.Requests()) >= 1
		})
		f.Clock.Advance(registerGitHubTimeout)
		select {
		case err := <-result:
			registerRequireCode(t, err, apperr.ExternalUnavailable)
		case <-time.After(5 * time.Second):
			t.Fatal("Register did not return after GitHub request timeout")
		}
		if after := dbtest.Dump(t, f.DB); after != before {
			t.Errorf("database changed after timeout\nbefore:\n%s\nafter:\n%s", before, after)
		}
	})
}

// TestRegisterRemoteUnavailable checks that a remote the clone cannot reach
// returns external-unavailable and leaves the database unchanged.
func TestRegisterRemoteUnavailable(t *testing.T) {
	f := newFixture(t)
	repo := f.Repo("example/app")
	repo.Break()
	defer repo.Break()

	registerAssertFailure(t, f, repo.Path(), "", apperr.ExternalUnavailable)
}

// TestRegisterLocalGitFailures checks that git failures on an existing clone
// return external-unavailable with git's error.
func TestRegisterLocalGitFailures(t *testing.T) {
	t.Run("git executable missing", func(t *testing.T) {
		f := newFixture(t)
		repo := f.Repo("example/app")
		missing := filepath.Join(t.TempDir(), "no-such-git")
		f.M.git = git.New(git.Options{Git: missing, GH: f.Env.GH()})
		appErr := registerAssertFailure(t, f, repo.Path(), "", apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, "no-such-git") {
			t.Errorf("detail = %q, want git executable error", appErr.Detail)
		}
	})

	t.Run("git fails after clone is found", func(t *testing.T) {
		f := newFixture(t)
		repo := f.Repo("example/app")
		realGit, err := exec.LookPath("git")
		if err != nil {
			t.Fatalf("look up git: %v", err)
		}
		script := registerFakeGit(t, fmt.Sprintf(`#!/bin/sh
case "$*" in
  *"rev-parse --is-shallow-repository"*)
    printf '%%s\n' "fatal: detected dubious ownership in repository at '/tmp/example'" >&2
    exit 128
    ;;
esac
exec %s "$@"
`, originShellQuote(realGit)))
		f.M.git = git.New(git.Options{Git: script, GH: f.Env.GH()})
		appErr := registerAssertFailure(t, f, repo.Path(), "", apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, "dubious ownership") {
			t.Errorf("detail = %q, want git error", appErr.Detail)
		}
	})
}

// TestRegisterCloneKinds checks that registrations from a worktree and a
// subdirectory resolve to the same clone and project.
func TestRegisterCloneKinds(t *testing.T) {
	f := newFixture(t)
	repo := f.Repo("example/app")
	clone := repo.Path()
	wantClone := originRealPath(t, clone)
	repo.Commit(clone, map[string]string{"nested/deep/file.txt": "content\n"})
	subdir := filepath.Join(clone, "nested", "deep")
	worktree := repo.Worktree(clone, "feature/locate")

	first, err := f.M.Register(t.Context(), worktree, "")
	if err != nil {
		t.Fatalf("Register(worktree): %v", err)
	}
	registerAssertClones(t, f, first.ID, wantClone, []cloneRow{{Path: wantClone, ByUser: true}})

	second, err := f.M.Register(t.Context(), subdir, "")
	if err != nil {
		t.Fatalf("Register(subdirectory): %v", err)
	}
	if second.ID != first.ID {
		t.Errorf("id from subdirectory = %d, want %d", second.ID, first.ID)
	}
	registerAssertClones(t, f, second.ID, wantClone, []cloneRow{{Path: wantClone, ByUser: true}})
}

// TestRegisterMovedClone checks that after moving a clone and registering the
// new path, the old user clone disappears while session clones remain.
func TestRegisterMovedClone(t *testing.T) {
	f := newFixture(t)
	repo := f.Repo("example/moved")
	clone := repo.Path()
	wantClone := originRealPath(t, clone)
	project := f.Register("example/moved")
	sessionClone := repo.Clone("session/moved")
	if err := f.M.AddClone(f.DB, project.ID, sessionClone); err != nil {
		t.Fatalf("AddClone session: %v", err)
	}
	goneSession := filepath.Join(t.TempDir(), "gone-session")
	if err := f.M.AddClone(f.DB, project.ID, goneSession); err != nil {
		t.Fatalf("AddClone gone session: %v", err)
	}
	registerAssertClones(t, f, project.ID, wantClone, []cloneRow{
		{Path: wantClone, ByUser: true},
		{Path: sessionClone, ByUser: false},
		{Path: goneSession, ByUser: false},
	})

	moved := filepath.Join(t.TempDir(), "moved-origin")
	if err := os.Rename(clone, moved); err != nil {
		t.Fatalf("move clone: %v", err)
	}
	wantMoved := originRealPath(t, moved)
	updated, err := f.M.Register(t.Context(), moved, "")
	if err != nil {
		t.Fatalf("Register moved clone: %v", err)
	}
	if updated.ID != project.ID {
		t.Errorf("id = %d, want %d", updated.ID, project.ID)
	}
	registerAssertClones(t, f, project.ID, wantMoved, []cloneRow{
		{Path: wantMoved, ByUser: true},
		{Path: sessionClone, ByUser: false},
		{Path: goneSession, ByUser: false},
	})
}

// TestRegisterCloneOwnership checks that registering a directory that was
// another project's clone moves the path to the new project and clears the old
// project's registered clone.
func TestRegisterCloneOwnership(t *testing.T) {
	t.Run("directory replaced", func(t *testing.T) {
		f := newFixture(t)
		repoX := f.Repo("x/app")
		f.Repo("y/app")
		dirA := filepath.Join(t.TempDir(), "A")
		registerCloneAt(t, repoX, "x/app", dirA)
		repoYClone := f.Repo("y/app").Path()

		x, err := f.M.Register(t.Context(), dirA, "")
		if err != nil {
			t.Fatalf("Register X: %v", err)
		}
		y, err := f.M.Register(t.Context(), repoYClone, "")
		if err != nil {
			t.Fatalf("Register Y: %v", err)
		}

		oldA := filepath.Join(t.TempDir(), "A-old")
		if renameErr := os.Rename(dirA, oldA); renameErr != nil {
			t.Fatalf("move X clone aside: %v", renameErr)
		}
		if renameErr := os.Rename(repoYClone, dirA); renameErr != nil {
			t.Fatalf("move Y clone into X path: %v", renameErr)
		}
		moved, err := f.M.Register(t.Context(), dirA, "")
		if err != nil {
			t.Fatalf("Register Y at X clone path: %v", err)
		}
		if moved.ID != y.ID {
			t.Errorf("registered id = %d, want Y id %d", moved.ID, y.ID)
		}
		registerAssertClones(t, f, x.ID, "", []cloneRow{})

		restored, err := f.M.Register(t.Context(), oldA, "")
		if err != nil {
			t.Fatalf("Re-register X from moved clone: %v", err)
		}
		if restored.ID != x.ID {
			t.Errorf("re-registered id = %d, want X id %d", restored.ID, x.ID)
		}
		realOldA := originRealPath(t, oldA)
		registerAssertClones(t, f, x.ID, realOldA, []cloneRow{{Path: realOldA, ByUser: true}})
	})

	t.Run("origin redirected", func(t *testing.T) {
		f := newFixture(t)
		repoX := f.Repo("x/app")
		repoY := f.Repo("y/app")
		dirA := filepath.Join(t.TempDir(), "A")
		registerCloneAt(t, repoX, "x/app", dirA)

		x, err := f.M.Register(t.Context(), dirA, "")
		if err != nil {
			t.Fatalf("Register X: %v", err)
		}
		y, err := f.M.Register(t.Context(), repoY.Path(), "")
		if err != nil {
			t.Fatalf("Register Y: %v", err)
		}
		if _, gitErr := repoX.Git(dirA, "remote", "set-url", "origin", "https://github.com/y/app.git"); gitErr != nil {
			t.Fatalf("redirect clone origin: %v", gitErr)
		}
		moved, err := f.M.Register(t.Context(), dirA, "")
		if err != nil {
			t.Fatalf("Register redirected clone: %v", err)
		}
		if moved.ID != y.ID {
			t.Errorf("registered id = %d, want Y id %d", moved.ID, y.ID)
		}
		registerAssertClones(t, f, x.ID, "", []cloneRow{})

		fresh := originRealPath(t, repoX.Clone("x/fresh"))
		restored, err := f.M.Register(t.Context(), fresh, "")
		if err != nil {
			t.Fatalf("Re-register X from new clone: %v", err)
		}
		if restored.ID != x.ID {
			t.Errorf("re-registered id = %d, want X id %d", restored.ID, x.ID)
		}
		registerAssertClones(t, f, x.ID, fresh, []cloneRow{{Path: fresh, ByUser: true}})
	})
}

// TestRegisterSubmodule checks that a submodule and its subdirectories register
// as the submodule's project with its git directory as the clone, and that git
// reads remote heads and worktrees at that clone.
func TestRegisterSubmodule(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	repo := f.Repo("example/sub")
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
	mainHead := repo.RemoteHeads()["main"]
	for _, dir := range []string{sub, subdir} {
		project, err := f.M.Register(ctx, dir, "")
		if err != nil {
			t.Fatalf("Register(%s): %v", dir, err)
		}
		if project.Name != "example/sub" {
			t.Errorf("Register(%s) name = %q, want example/sub", dir, project.Name)
		}
		registerAssertClones(t, f, project.ID, wantClone, []cloneRow{{Path: wantClone, ByUser: true}})
		heads, err := f.M.git.RemoteHeads(ctx, wantClone)
		if err != nil {
			t.Fatalf("RemoteHeads(%s): %v", wantClone, err)
		}
		found := false
		for _, head := range heads {
			if head.Name == "main" && head.Commit == mainHead {
				found = true
			}
		}
		if !found {
			t.Errorf("RemoteHeads(%s) = %+v, want main at %q", wantClone, heads, mainHead)
		}
		if worktrees, err := f.M.git.Worktrees(ctx, wantClone); err != nil {
			t.Errorf("Worktrees(%s) error = %v", wantClone, err)
		} else if len(worktrees) == 0 {
			t.Errorf("Worktrees(%s) = empty, want at least one", wantClone)
		}
	}
}

func registerCloneAt(t *testing.T, repo *sandbox.Repo, project, dir string) {
	t.Helper()
	if _, err := repo.Git(filepath.Dir(dir), "clone", "-q", "https://github.com/"+project+".git", dir); err != nil {
		t.Fatalf("clone %s to %s: %v", project, dir, err)
	}
}

// TestRegisterStaleUserClones checks that a user clone path that is now a file
// or whose parent is a file is removed, while an unreadable one is kept.
func TestRegisterStaleUserClones(t *testing.T) {
	f := newFixture(t)
	repo := f.Repo("example/stale")
	project := f.Register("example/stale")
	original := originRealPath(t, repo.Path())

	fileClone := filepath.Join(t.TempDir(), "now-a-file")
	if err := os.WriteFile(fileClone, []byte("file\n"), 0o600); err != nil {
		t.Fatalf("write file clone path: %v", err)
	}
	parentDir := t.TempDir()
	parentFile := filepath.Join(parentDir, "parent-file")
	if err := os.WriteFile(parentFile, []byte("file\n"), 0o600); err != nil {
		t.Fatalf("write parent file: %v", err)
	}
	childOfFile := filepath.Join(parentFile, "child")
	insertTestClone(t, f.DB, project.ID, fileClone, true)
	insertTestClone(t, f.DB, project.ID, childOfFile, true)

	kept := []cloneRow{}
	if os.Geteuid() != 0 {
		lockedParent := filepath.Join(t.TempDir(), "locked")
		if err := os.MkdirAll(lockedParent, 0o700); err != nil {
			t.Fatalf("create locked parent: %v", err)
		}
		unreadable := filepath.Join(lockedParent, "child")
		if err := os.Chmod(lockedParent, 0); err != nil {
			t.Fatalf("lock parent: %v", err)
		}
		t.Cleanup(func() {
			_ = os.Chmod(lockedParent, 0o700)
		})
		insertTestClone(t, f.DB, project.ID, unreadable, true)
		kept = append(kept, cloneRow{Path: unreadable, ByUser: true})
	}

	newClone := originRealPath(t, repo.Clone("fresh/new"))
	updated, err := f.M.Register(t.Context(), newClone, "")
	if err != nil {
		t.Fatalf("Register new path: %v", err)
	}
	if updated.ID != project.ID {
		t.Errorf("id = %d, want %d", updated.ID, project.ID)
	}
	want := append([]cloneRow{
		{Path: newClone, ByUser: true},
		{Path: original, ByUser: true},
	}, kept...)
	registerAssertClones(t, f, project.ID, newClone, want)
}

// TestRegisterPromotesSessionClone checks that registering a session clone
// marks it as user-registered.
func TestRegisterPromotesSessionClone(t *testing.T) {
	f := newFixture(t)
	repo := f.Repo("example/app")
	project := f.Register("example/app")
	sessionClone := originRealPath(t, repo.Clone("session/second"))
	if err := f.M.AddClone(f.DB, project.ID, sessionClone); err != nil {
		t.Fatalf("AddClone: %v", err)
	}
	if _, err := f.M.Register(t.Context(), sessionClone, ""); err != nil {
		t.Fatalf("Register second clone: %v", err)
	}
	registerAssertClones(t, f, project.ID, sessionClone, []cloneRow{
		{Path: originRealPath(t, repo.Path()), ByUser: true},
		{Path: sessionClone, ByUser: true},
	})
}

// TestRegisterTargetBaseline checks when baseline changes on a target branch
// change and stays unchanged when the same target moves remotely.
func TestRegisterTargetBaseline(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	repo := f.Repo("example/target")
	clone := repo.Path()
	mainTip := repo.RemoteHeads()["main"]
	releaseTip := registerCreateBranch(t, repo, clone, "release", map[string]string{"release.txt": "release\n"})

	project, err := f.M.Register(ctx, clone, "")
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if project.Target != "main" || project.Baseline != mainTip {
		t.Fatalf("initial = %+v, want target main and baseline %q", project, mainTip)
	}

	repo.Commit(clone, map[string]string{"main.txt": "main\n"})
	repo.Push(clone, "main")
	advancedMain := repo.RemoteHeads()["main"]
	if advancedMain == mainTip {
		t.Fatal("main did not advance")
	}
	again, err := f.M.Register(ctx, clone, "")
	if err != nil {
		t.Fatalf("Register without target: %v", err)
	}
	if again.Target != "main" || again.Baseline != mainTip {
		t.Errorf("unchanged target = %+v, want target main and baseline %q", again, mainTip)
	}
	same, err := f.M.Register(ctx, clone, "main")
	if err != nil {
		t.Fatalf("Register with same target: %v", err)
	}
	if same.Baseline != mainTip {
		t.Errorf("same target baseline = %q, want unchanged %q", same.Baseline, mainTip)
	}

	changed, err := f.M.Register(ctx, clone, "release")
	if err != nil {
		t.Fatalf("Register changed target: %v", err)
	}
	if changed.Target != "release" || changed.Baseline != releaseTip {
		t.Errorf("changed target = %+v, want target release and baseline %q", changed, releaseTip)
	}

	advancedRelease := registerAdvanceBranch(t, repo, clone, "release", map[string]string{"release2.txt": "release2\n"})
	if advancedRelease == releaseTip {
		t.Fatal("release did not advance")
	}
	kept, err := f.M.Register(ctx, clone, "release")
	if err != nil {
		t.Fatalf("Register same release target: %v", err)
	}
	if kept.Baseline != releaseTip {
		t.Errorf("release baseline after remote advance = %q, want unchanged %q", kept.Baseline, releaseTip)
	}
	keptDefault, err := f.M.Register(ctx, clone, "")
	if err != nil {
		t.Fatalf("Register without target after release advance: %v", err)
	}
	if keptDefault.Target != "release" || keptDefault.Baseline != releaseTip {
		t.Errorf("existing target after advance = %+v, want target release and baseline %q", keptDefault, releaseTip)
	}
}

// TestRegisterCIBaseline checks that new projects, re-registrations and target
// changes write and preserve the CI baseline position keys.
func TestRegisterCIBaseline(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	repo := f.Repo("example/ci-baseline")
	clone := repo.Path()
	registerCreateBranch(t, repo, clone, "release", map[string]string{"release.txt": "release\n"})

	f.Clock.Advance(time.Hour + 750*time.Millisecond)
	first, err := f.M.Register(ctx, clone, "")
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	wantBaseline := timeText(first.RegisteredAt)
	wantSince := timeText(first.RegisteredAt.Add(-ciBaselineSpan))
	positions, err := readPositionKeys(f.DB, first.ID)
	if err != nil {
		t.Fatalf("readPositionKeys: %v", err)
	}
	if positions[ciBaselineKey] != wantBaseline {
		t.Errorf("ci.baseline = %q, want %q", positions[ciBaselineKey], wantBaseline)
	}
	if positions[ciSinceKey] != wantSince {
		t.Errorf("ci.since = %q, want %q", positions[ciSinceKey], wantSince)
	}
	if positions[ciRecheckKey] != ciRecheckPending {
		t.Errorf("ci.recheck = %q, want %q", positions[ciRecheckKey], ciRecheckPending)
	}
	if got, ok := positions[ciWindowKey]; ok {
		t.Errorf("ci.window after registration = %q, want absent", got)
	}
	if got, ok := positions[ciJudgedPositionKey]; ok {
		t.Errorf("ci.judged after registration = %q, want absent", got)
	}
	row, err := loadPositionRow(f.DB, first.ID, string(SourceGitHub))
	if err != nil {
		t.Fatalf("loadPositionRow: %v", err)
	}
	if !row.exists {
		t.Fatal("registration did not create the github position row")
	}
	wantCommentsSince := positions[commentsSinceKey]
	wantCommentsBaseline := positions[commentsBaselineKey]
	if wantCommentsSince == "" || wantCommentsBaseline == "" {
		t.Fatalf("comment positions after registration = %q/%q, want set", wantCommentsSince, wantCommentsBaseline)
	}

	if err = f.DB.Exec(
		`INSERT INTO external_issue_comments (project_id, comment_id, issue, created_at, seq)
		 VALUES (?, 77, 7, ?, 1)`, first.ID, timeText(first.RegisteredAt),
	).Error; err != nil {
		t.Fatalf("insert external_issue_comments: %v", err)
	}
	insertCIHistoryRows(t, f.DB, first.ID, first.RegisteredAt)
	positions[ciWindowKey] = timeText(f.Clock.Now())
	positions[ciJudgedPositionKey] = "-"
	positions["issues.since"] = "i"
	encoded, err := encodePositions(positions)
	if err != nil {
		t.Fatalf("encode positions: %v", err)
	}
	if err = f.DB.Exec(
		`UPDATE external_positions SET positions = ? WHERE project_id = ? AND source = ?`,
		encoded, first.ID, string(SourceGitHub),
	).Error; err != nil {
		t.Fatalf("update positions: %v", err)
	}
	beforeRepeat, err := readPositionKeys(f.DB, first.ID)
	if err != nil {
		t.Fatalf("readPositionKeys before repeat: %v", err)
	}
	beforeCounts := countCIHistoryRows(t, f.DB, first.ID)

	f.Clock.Advance(2 * time.Hour)
	same, err := f.M.Register(ctx, clone, "")
	if err != nil {
		t.Fatalf("Register same target: %v", err)
	}
	if same.ID != first.ID {
		t.Errorf("same target id = %d, want %d", same.ID, first.ID)
	}
	f.GitHub.Rename("example/ci-baseline", "example/ci-baseline-renamed")
	renamed, err := f.M.Register(ctx, clone, "")
	if err != nil {
		t.Fatalf("Register renamed: %v", err)
	}
	if renamed.ID != first.ID {
		t.Errorf("renamed id = %d, want %d", renamed.ID, first.ID)
	}

	afterRepeat, err := readPositionKeys(f.DB, first.ID)
	if err != nil {
		t.Fatalf("readPositionKeys after repeat: %v", err)
	}
	if !reflect.DeepEqual(afterRepeat, beforeRepeat) {
		t.Errorf("positions changed after same-target registrations\nbefore: %v\nafter:  %v", beforeRepeat, afterRepeat)
	}
	if got := countCIHistoryRows(t, f.DB, first.ID); !reflect.DeepEqual(got, beforeCounts) {
		t.Errorf("CI history rows changed after same-target registrations: got %v, want %v", got, beforeCounts)
	}

	f.Clock.Advance(3 * time.Hour)
	targetAt := f.Clock.Now().UTC()
	changed, err := f.M.Register(ctx, clone, "release")
	if err != nil {
		t.Fatalf("Register changed target: %v", err)
	}
	if changed.ID != first.ID || changed.Target != "release" {
		t.Errorf("changed project = %+v, want id %d target release", changed, first.ID)
	}
	positions, err = readPositionKeys(f.DB, first.ID)
	if err != nil {
		t.Fatalf("readPositionKeys after target change: %v", err)
	}
	if positions[ciBaselineKey] != timeText(targetAt) {
		t.Errorf("ci.baseline after target change = %q, want %q", positions[ciBaselineKey], timeText(targetAt))
	}
	if positions[ciSinceKey] != timeText(targetAt.Add(-ciBaselineSpan)) {
		t.Errorf("ci.since after target change = %q, want %q", positions[ciSinceKey], timeText(targetAt.Add(-ciBaselineSpan)))
	}
	if positions[ciRecheckKey] != ciRecheckPending {
		t.Errorf("ci.recheck after target change = %q, want %q", positions[ciRecheckKey], ciRecheckPending)
	}
	for _, key := range []string{ciWindowKey, ciJudgedPositionKey} {
		if got, ok := positions[key]; ok {
			t.Errorf("%s after target change = %q, want absent", key, got)
		}
	}
	if positions[commentsSinceKey] != wantCommentsSince || positions[commentsBaselineKey] != wantCommentsBaseline {
		t.Errorf("comment positions after target change = %q/%q, want %q/%q",
			positions[commentsSinceKey], positions[commentsBaselineKey], wantCommentsSince, wantCommentsBaseline)
	}
	if positions["issues.since"] != "i" {
		t.Errorf("issues.since after target change = %q, want i", positions["issues.since"])
	}
	if got := countCIHistoryRows(t, f.DB, first.ID); got["external_ci_attempts"] != 0 || got["external_ci_tracked"] != 0 || got["external_ci_carried"] != 0 {
		t.Errorf("CI history rows after target change = %v, want all zero", got)
	}
	wantComments := []issueCommentRow{{ProjectID: first.ID, CommentID: 77, Issue: 7, CreatedAt: timeText(first.RegisteredAt), Seq: 1}}
	if got := readIssueCommentRows(t, f.DB); !reflect.DeepEqual(got, wantComments) {
		t.Errorf("external_issue_comments after target change = %+v, want %+v", got, wantComments)
	}

	t.Run("same target keeps absent github row", func(t *testing.T) {
		m := openModule(t, Options{Clock: testclock.New(testSnapshotStart)})
		id := addProject(t, m, Project{
			Name: "example/no-github-row", Target: "main", Baseline: "base", RegisteredAt: testSnapshotStart,
		}, "/clone")
		var repoID int64
		if err := m.db.Raw(`SELECT repo_id FROM projects WHERE id = ?`, id).Scan(&repoID).Error; err != nil {
			t.Fatalf("read repo_id: %v", err)
		}
		if _, err := m.saveRegistration(t.Context(), registerJob{
			repoID: repoID, fullName: "example/no-github-row", defaultBranch: "main",
			tip: "tip", clone: "/clone", now: testSnapshotStart.Add(time.Hour),
		}); err != nil {
			t.Fatalf("saveRegistration: %v", err)
		}
		row, err := loadPositionRow(m.db, id, string(SourceGitHub))
		if err != nil {
			t.Fatalf("loadPositionRow: %v", err)
		}
		if row.exists {
			t.Errorf("same-target registration created a github position row: %+v", row)
		}
	})
}

// TestRegisterConcurrent checks that two concurrent registrations of the same
// repository return the same project ID.
func TestRegisterConcurrent(t *testing.T) {
	f := newFixture(t)
	repo := f.Repo("example/concurrent")
	clone := repo.Path()

	type result struct {
		project Project
		err     error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for range 2 {
		go func() {
			<-start
			project, err := f.M.Register(context.Background(), clone, "")
			results <- result{project: project, err: err}
		}()
	}
	close(start)

	var got []result
	for range 2 {
		got = append(got, <-results)
	}
	for i, r := range got {
		if r.err != nil {
			t.Fatalf("goroutine %d error = %v", i, r.err)
		}
		if r.project.ID == 0 {
			t.Errorf("goroutine %d returned zero ID", i)
		}
	}
	if got[0].project.ID != got[1].project.ID {
		t.Errorf("IDs = %d and %d, want the same", got[0].project.ID, got[1].project.ID)
	}
	projects, err := f.M.List(f.DB)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(projects) != 1 {
		t.Errorf("List = %+v, want one project", projects)
	}
}

// TestRegisterConcurrentTarget checks that a registration paused before its
// transaction picks up the target branch and baseline committed meanwhile.
func TestRegisterConcurrentTarget(t *testing.T) {
	for _, existing := range []bool{false, true} {
		name := "new project"
		if existing {
			name = "existing project"
		}
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			repo := f.Repo("example/concurrent-target")
			clone := repo.Path()
			releaseTip := registerCreateBranch(t, repo, clone, "release", map[string]string{"release.txt": "release\n"})
			mainTip := repo.RemoteHeads()["main"]

			var first Project
			if existing {
				var err error
				first, err = f.M.Register(t.Context(), clone, "main")
				if err != nil {
					t.Fatalf("Register initial project: %v", err)
				}
				if first.Baseline != mainTip {
					t.Fatalf("initial baseline = %q, want %q", first.Baseline, mainTip)
				}
			}

			realGit, err := exec.LookPath("git")
			if err != nil {
				t.Fatalf("look up git: %v", err)
			}
			started := filepath.Join(t.TempDir(), "ls-remote-started")
			release := filepath.Join(t.TempDir(), "ls-remote-release")
			script := registerFakeGit(t, fmt.Sprintf(`#!/bin/sh
case "$*" in
  *"ls-remote --heads origin"*)
    if [ ! -f %s ]; then
      printf 'started' > %s
      while [ ! -f %s ]; do sleep 0.02; done
    fi
    ;;
esac
exec %s "$@"
`, originShellQuote(started), originShellQuote(started), originShellQuote(release), originShellQuote(realGit)))
			f.M.git = git.New(git.Options{Git: script, GH: f.Env.GH()})

			type result struct {
				project Project
				err     error
			}
			firstDone := make(chan result, 1)
			go func() {
				project, registerErr := f.M.Register(context.Background(), clone, "")
				firstDone <- result{project: project, err: registerErr}
			}()
			originWaitFor(t, "first Register ls-remote", func() bool {
				_, statErr := os.Stat(started)
				return statErr == nil
			})

			second, err := f.M.Register(t.Context(), clone, "release")
			if err != nil {
				_ = os.WriteFile(release, []byte("go"), 0o600)
				t.Fatalf("Register with release target: %v", err)
			}
			if second.Target != "release" || second.Baseline != releaseTip {
				_ = os.WriteFile(release, []byte("go"), 0o600)
				t.Fatalf("second = %+v, want target release and baseline %q", second, releaseTip)
			}
			if err := os.WriteFile(release, []byte("go"), 0o600); err != nil {
				t.Fatalf("release first Register: %v", err)
			}

			select {
			case res := <-firstDone:
				if res.err != nil {
					t.Fatalf("paused Register error = %v", res.err)
				}
				if res.project.ID != second.ID {
					t.Errorf("paused Register id = %d, want %d", res.project.ID, second.ID)
				}
				if res.project.Target != "release" || res.project.Baseline != releaseTip {
					t.Errorf("paused Register = %+v, want target release and baseline %q", res.project, releaseTip)
				}
				got, err := f.M.Get(f.DB, res.project.ID)
				if err != nil {
					t.Fatalf("Get paused project: %v", err)
				}
				if got.Target != "release" || got.Baseline != releaseTip {
					t.Errorf("stored project = %+v, want target release and baseline %q", got, releaseTip)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("paused Register did not return after release")
			}
		})
	}
}

// TestRegisterCallerCanceled checks that caller cancellation during each
// blocking step is returned unchanged with no error code.
func TestRegisterCallerCanceled(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, f *fixture) (clone string, wait func(*fixture) bool)
	}{
		{
			name: "authenticate",
			setup: func(t *testing.T, f *fixture) (string, func(*fixture) bool) {
				repo := f.Repo("example/cancel-auth")
				marker := filepath.Join(t.TempDir(), "gh-started")
				script := registerFakeGit(t, "#!/bin/sh\nprintf 'started' > "+originShellQuote(marker)+"\nexec sleep 30\n")
				f.M.gh = newTestGitHubCore(t, Options{GitHubAPI: f.GitHub.URL(), GH: script, Clock: f.Clock})
				return repo.Path(), func(*fixture) bool {
					_, err := os.Stat(marker)
					return err == nil
				}
			},
		},
		{
			name: "repository request",
			setup: func(t *testing.T, f *fixture) (string, func(*fixture) bool) {
				repo := f.Repo("example/cancel-repo")
				f.GitHub.Fail(fakegithub.Fault{Kind: "timeout", Times: 1})
				return repo.Path(), func(f *fixture) bool {
					return len(f.GitHub.Requests()) >= 1
				}
			},
		},
		{
			name: "branch request",
			setup: func(t *testing.T, f *fixture) (string, func(*fixture) bool) {
				repo := f.Repo("example/cancel-branch")
				f.GitHub.Fail(fakegithub.Fault{Kind: "timeout", Path: "/repos/example/cancel-branch/git/ref"})
				return repo.Path(), func(f *fixture) bool {
					for _, req := range f.GitHub.Requests() {
						if strings.Contains(req.Path, "/git/ref") {
							return true
						}
					}
					return false
				}
			},
		},
		{
			name: "ls-remote",
			setup: func(t *testing.T, f *fixture) (string, func(*fixture) bool) {
				repo := f.Repo("example/cancel-ls")
				realGit, err := exec.LookPath("git")
				if err != nil {
					t.Fatalf("look up git: %v", err)
				}
				marker := filepath.Join(t.TempDir(), "ls-remote-started")
				script := registerFakeGit(t, fmt.Sprintf(`#!/bin/sh
case "$*" in
  *"ls-remote --heads origin"*)
    printf 'started' > %s
    exec sleep 30
    ;;
esac
exec %s "$@"
`, originShellQuote(marker), originShellQuote(realGit)))
				f.M.git = git.New(git.Options{Git: script, GH: f.Env.GH()})
				return repo.Path(), func(*fixture) bool {
					_, err := os.Stat(marker)
					return err == nil
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			clone, ready := tc.setup(t, f)
			before := dbtest.Dump(t, f.DB)
			cause := errors.New("caller stopped")
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			result := make(chan error, 1)
			go func() {
				_, err := f.M.Register(ctx, clone, "")
				result <- err
			}()
			originWaitFor(t, tc.name+" wait", func() bool { return ready(f) })
			cancel(cause)
			select {
			case err := <-result:
				if !errors.Is(err, cause) {
					t.Errorf("Register error = %v, want cancellation cause %v", err, cause)
				}
				if code, ok := apperr.CodeOf(err); ok {
					t.Errorf("Register error has apperr code %q, want none", code)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("Register did not return after context cancellation")
			}
			if after := dbtest.Dump(t, f.DB); after != before {
				t.Errorf("database changed after cancellation\nbefore:\n%s\nafter:\n%s", before, after)
			}
		})
	}
}

// TestRegisterSaveCanceled checks that cancellation before the write or while
// waiting for the write lock returns the cancellation cause with no error code
// and leaves the database unchanged.
func TestRegisterSaveCanceled(t *testing.T) {
	t.Parallel()

	job := func() registerJob {
		return registerJob{
			repoID:        9001,
			fullName:      "example/canceled-write",
			defaultBranch: "main",
			tip:           "1111111111111111111111111111111111111111",
			clone:         "/clone/example/canceled-write",
			now:           testModuleNow,
		}
	}

	t.Run("already canceled", func(t *testing.T) {
		t.Parallel()
		m := newTestModule(t)
		before := dbtest.Dump(t, m.db)
		cause := errors.New("caller stopped")
		ctx, cancel := context.WithCancelCause(context.Background())
		cancel(cause)

		_, err := m.saveRegistration(ctx, job())
		registerAssertCancelCause(t, err, cause)
		if after := dbtest.Dump(t, m.db); after != before {
			t.Errorf("database changed after cancellation\nbefore:\n%s\nafter:\n%s", before, after)
		}
	})

	t.Run("waiting for write lock", func(t *testing.T) {
		t.Parallel()
		m := newTestModule(t)
		sqlDB, err := m.db.DB()
		if err != nil {
			t.Fatalf("db.DB: %v", err)
		}
		holder, err := sqlDB.Conn(t.Context())
		if err != nil {
			t.Fatalf("sql.DB.Conn: %v", err)
		}
		holderTx, err := holder.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatalf("begin holding transaction: %v", err)
		}
		t.Cleanup(func() {
			_ = holderTx.Rollback()
			_ = holder.Close()
		})
		before := dbtest.Dump(t, m.db)
		cause := errors.New("caller stopped")
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		result := make(chan error, 1)
		go func() {
			_, err := m.saveRegistration(ctx, job())
			result <- err
		}()
		originWaitFor(t, "saveRegistration waiting for write lock", func() bool {
			return registerStackHas("external.(*module).saveRegistration", "BeginTx")
		})
		cancel(cause)
		if err := holderTx.Rollback(); err != nil {
			t.Fatalf("release write lock: %v", err)
		}
		if err := holder.Close(); err != nil {
			t.Fatalf("close holder connection: %v", err)
		}
		select {
		case err := <-result:
			registerAssertCancelCause(t, err, cause)
		case <-time.After(5 * time.Second):
			t.Fatal("saveRegistration did not return after cancellation")
		}
		if after := dbtest.Dump(t, m.db); after != before {
			t.Errorf("database changed after cancellation\nbefore:\n%s\nafter:\n%s", before, after)
		}
	})
}

func registerAssertCancelCause(t *testing.T, err, cause error) {
	t.Helper()
	if !errors.Is(err, cause) {
		t.Errorf("error = %v, want cancellation cause %v", err, cause)
	}
	if code, ok := apperr.CodeOf(err); ok {
		t.Errorf("error has apperr code %q, want none", code)
	}
}

func registerStackHas(needles ...string) bool {
	buf := make([]byte, 1<<20)
	n := runtime.Stack(buf, true)
	for _, block := range bytes.Split(buf[:n], []byte("\n\n")) {
		matched := true
		for _, needle := range needles {
			if !bytes.Contains(block, []byte(needle)) {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

// TestRegisterSSHCanceled checks that canceling during SSH host lookup returns
// the cancellation cause unchanged instead of an origin mismatch.
func TestRegisterSSHCanceled(t *testing.T) {
	f := newFixture(t)
	repo := f.Repo("example/ssh-canceled")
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

	before := dbtest.Dump(t, f.DB)
	cause := errors.New("caller stopped")
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	result := make(chan error, 1)
	go func() {
		_, err := f.M.Register(ctx, clone, "")
		result <- err
	}()
	originWaitFor(t, "ssh start", func() bool {
		_, err := os.Stat(marker)
		return err == nil
	})
	cancel(cause)
	select {
	case err := <-result:
		if !errors.Is(err, cause) {
			t.Errorf("Register error = %v, want cancellation cause %v", err, cause)
		}
		if code, ok := apperr.CodeOf(err); ok {
			t.Errorf("Register error has apperr code %q, want none", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Register did not return after context cancellation")
	}
	if after := dbtest.Dump(t, f.DB); after != before {
		t.Errorf("database changed after cancellation\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// TestRegisterFailEachWrite checks that failing each write of a new project,
// rename, target change or AddClone rolls the database back.
func TestRegisterFailEachWrite(t *testing.T) {
	t.Run("new project", func(t *testing.T) {
		fault := dbtest.NewWriteFault()
		f := newFixture(t, registerWriteFaultModule(fault))
		repo := f.Repo("example/new")
		do := func() error {
			_, err := f.M.Register(t.Context(), repo.Path(), "")
			return err
		}
		dbtest.FailEachWrite(t, f.DB, fault, do)
		projects, err := f.M.List(f.DB)
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(projects) != 1 || projects[0].Name != "example/new" {
			t.Errorf("projects = %+v, want example/new", projects)
		}
	})

	t.Run("rename", func(t *testing.T) {
		fault := dbtest.NewWriteFault()
		f := newFixture(t, registerWriteFaultModule(fault))
		f.Repo("example/old")
		first := f.Register("example/old")
		f.GitHub.Rename("example/old", "example/renamed")
		do := func() error {
			_, err := f.M.Register(t.Context(), f.Env.Repo("example/old").Path(), "")
			return err
		}
		dbtest.FailEachWrite(t, f.DB, fault, do)
		got, err := f.M.Get(f.DB, first.ID)
		if err != nil {
			t.Fatalf("Get after FailEachWrite: %v", err)
		}
		if got.Name != "example/renamed" {
			t.Errorf("name = %q, want example/renamed", got.Name)
		}
	})

	t.Run("target change", func(t *testing.T) {
		fault := dbtest.NewWriteFault()
		f := newFixture(t, registerWriteFaultModule(fault))
		repo := f.Repo("example/target-change")
		mainHead := repo.RemoteHeads()["main"]
		registerSetHeads(f, "example/target-change", func() map[string]string {
			return map[string]string{"main": mainHead, "release": "release-tip"}
		})
		first, err := f.M.Register(t.Context(), repo.Path(), "main")
		if err != nil {
			t.Fatalf("Register initial target: %v", err)
		}
		positions, err := readPositionKeys(f.DB, first.ID)
		if err != nil {
			t.Fatalf("readPositionKeys: %v", err)
		}
		positions[ciWindowKey] = timeText(first.RegisteredAt.Add(time.Hour))
		positions[ciJudgedPositionKey] = ciNoJudgedRoundValue
		positions[ciRecheckKey] = "old-recheck"
		encoded, err := encodePositions(positions)
		if err != nil {
			t.Fatalf("encode positions: %v", err)
		}
		if err = f.DB.Exec(
			`UPDATE external_positions SET positions = ? WHERE project_id = ? AND source = ?`,
			encoded, first.ID, string(SourceGitHub),
		).Error; err != nil {
			t.Fatalf("update positions: %v", err)
		}
		insertCIHistoryRows(t, f.DB, first.ID, first.RegisteredAt)
		if err = f.DB.Exec(
			`INSERT INTO external_issue_comments (project_id, comment_id, issue, created_at, seq)
			 VALUES (?, 601, 7, ?, 3)`,
			first.ID, timeText(first.RegisteredAt),
		).Error; err != nil {
			t.Fatalf("insert external_issue_comments: %v", err)
		}
		targetAt := f.Clock.Now().UTC()
		do := func() error {
			_, registerErr := f.M.Register(t.Context(), repo.Path(), "release")
			return registerErr
		}
		dbtest.FailEachWrite(t, f.DB, fault, do)
		got, err := f.M.Get(f.DB, first.ID)
		if err != nil {
			t.Fatalf("Get after FailEachWrite: %v", err)
		}
		if got.Target != "release" || got.Baseline != "release-tip" {
			t.Errorf("project = %+v, want target release and baseline release-tip", got)
		}
		if counts := countCIHistoryRows(t, f.DB, first.ID); counts["external_ci_attempts"] != 0 ||
			counts["external_ci_tracked"] != 0 || counts["external_ci_carried"] != 0 {
			t.Errorf("CI history rows after target change = %v, want all zero", counts)
		}
		wantComments := []issueCommentRow{{ProjectID: first.ID, CommentID: 601, Issue: 7, CreatedAt: timeText(first.RegisteredAt), Seq: 3}}
		if gotComments := readIssueCommentRows(t, f.DB); !reflect.DeepEqual(gotComments, wantComments) {
			t.Errorf("external_issue_comments after target change = %+v, want %+v", gotComments, wantComments)
		}
		positions, err = readPositionKeys(f.DB, first.ID)
		if err != nil {
			t.Fatalf("readPositionKeys after target change: %v", err)
		}
		if positions[ciBaselineKey] != timeText(targetAt) {
			t.Errorf("ci.baseline after target change = %q, want %q", positions[ciBaselineKey], timeText(targetAt))
		}
		if positions[ciSinceKey] != timeText(targetAt.Add(-ciBaselineSpan)) {
			t.Errorf("ci.since after target change = %q, want %q", positions[ciSinceKey], timeText(targetAt.Add(-ciBaselineSpan)))
		}
		if positions[ciRecheckKey] != ciRecheckPending {
			t.Errorf("ci.recheck after target change = %q, want %q", positions[ciRecheckKey], ciRecheckPending)
		}
		for _, key := range []string{ciWindowKey, ciJudgedPositionKey} {
			if value, ok := positions[key]; ok {
				t.Errorf("%s after target change = %q, want absent", key, value)
			}
		}
	})

	t.Run("AddClone", func(t *testing.T) {
		fault := dbtest.NewWriteFault()
		f := newFixture(t, registerWriteFaultModule(fault))
		project := f.Register("example/app")
		do := func() error {
			return f.M.AddClone(f.DB, project.ID, "/session/extra")
		}
		dbtest.FailEachWrite(t, f.DB, fault, do)
		clone := originRealPath(t, f.Env.Repo("example/app").Path())
		registerAssertClones(t, f, project.ID, clone, []cloneRow{
			{Path: clone, ByUser: true},
			{Path: "/session/extra", ByUser: false},
		})
	})
}

// TestRegisterLsRemoteTimeout checks that git ls-remote stops after 30 seconds
// on the injected clock and returns external-unavailable.
func TestRegisterLsRemoteTimeout(t *testing.T) {
	f := newFixture(t)
	repo := f.Repo("example/slow-remote")
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("look up git: %v", err)
	}
	marker := filepath.Join(t.TempDir(), "ls-remote-started")
	script := registerFakeGit(t, fmt.Sprintf(`#!/bin/sh
case "$*" in
  *"ls-remote --heads origin"*)
    printf 'started' > %s
    exec sleep 30
    ;;
esac
exec %s "$@"
`, originShellQuote(marker), originShellQuote(realGit)))
	f.M.git = git.New(git.Options{Git: script, GH: f.Env.GH()})

	before := dbtest.Dump(t, f.DB)
	result := make(chan error, 1)
	go func() {
		_, err := f.M.Register(context.Background(), repo.Path(), "")
		result <- err
	}()
	originWaitFor(t, "ls-remote start", func() bool {
		_, err := os.Stat(marker)
		return err == nil
	})
	originWaitFor(t, "ls-remote deadline", func() bool {
		return f.Clock.Waiters() > 0
	})
	f.Clock.Advance(29 * time.Second)
	if got := f.Clock.Waiters(); got != 1 {
		t.Fatalf("Waiters() after 29s = %d, want 1", got)
	}
	select {
	case err := <-result:
		t.Fatalf("Register returned before the 30s ls-remote deadline: %v", err)
	default:
	}
	f.Clock.Advance(time.Second)
	if got := f.Clock.Waiters(); got != 0 {
		t.Errorf("Waiters() after 30s = %d, want 0", got)
	}

	select {
	case err := <-result:
		appErr := registerRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.HasSuffix(appErr.Detail, "timed out (30 seconds)") {
			t.Errorf("detail = %q, want suffix %q", appErr.Detail, "timed out (30 seconds)")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Register did not return after ls-remote deadline")
	}
	if after := dbtest.Dump(t, f.DB); after != before {
		t.Errorf("database changed after timeout\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// TestRegisterCredentialsNotLeaked checks that the sandbox token never appears
// in the database, logs or errors.
func TestRegisterCredentialsNotLeaked(t *testing.T) {
	f := newFixture(t)
	ctx, logs := registerCapturedContext()
	repo := f.Repo("example/secret")

	if _, err := f.M.Register(ctx, repo.Path(), ""); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if strings.Contains(dbtest.Dump(t, f.DB), sandbox.Token) {
		t.Error("database dump contains the token")
	}
	if strings.Contains(logs.String(), sandbox.Token) {
		t.Error("logs contain the token")
	}

	f.GitHub.Fail(fakegithub.Fault{Kind: "auth"})
	_, err := f.M.Register(ctx, repo.Path(), "")
	appErr := registerRequireCode(t, err, apperr.ExternalUnavailable)
	for _, text := range []string{err.Error(), appErr.Detail, logs.String(), dbtest.Dump(t, f.DB)} {
		if strings.Contains(text, sandbox.Token) {
			t.Error("output contains the token")
		}
	}
}

// TestRegisterBranchValidation checks the branch-name rules before any request
// is sent.
func TestRegisterBranchValidation(t *testing.T) {
	t.Parallel()

	valid := []string{"main", "feature/x", "release-1.2", "@", "a#b", "a%2Fb", "café"}
	invalid := []string{
		"", "HEAD", "-bad", "bad..name", "bad name", "bad~1", "bad^1", "bad:1",
		"bad?1", "bad*1", "bad[1", `bad\1`, ".hidden", "dir/.hidden", "dir/.lock",
		"foo.lock", "foo.", "a@{b", "a//b", "/a", "a/", ".",
	}
	for _, name := range valid {
		if !validBranchName(name) {
			t.Errorf("validBranchName(%q) = false, want true", name)
		}
	}
	for _, name := range invalid {
		if validBranchName(name) {
			t.Errorf("validBranchName(%q) = true, want false", name)
		}
	}
}

func registerConfigureAliasRewrite(t *testing.T, repo *sandbox.Repo, clone, project, alias string) {
	t.Helper()
	fileURL, err := repo.Git(clone, "ls-remote", "--get-url", "origin")
	if err != nil {
		t.Fatalf("read rewritten remote URL: %v", err)
	}
	base := strings.TrimSuffix(strings.TrimSpace(fileURL), project+".git")
	if !strings.HasSuffix(base, "/") {
		base += "/"
	}
	if _, err := repo.Git(clone, "config", "url."+base+".insteadOf", alias); err != nil {
		t.Fatalf("configure alias URL rewrite: %v", err)
	}
}

func registerFakeGit(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-git")
	if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
		t.Fatalf("write fake git: %v", err)
	}
	return path
}

func registerShallowClone(t *testing.T, f *fixture, project string) string {
	t.Helper()
	f.Repo(project)
	dir := filepath.Join(t.TempDir(), "shallow")
	cmd := exec.Command("git", "-c", "maintenance.auto=false", "-c", "gc.auto=0", "clone", "-q", "--depth", "1", "https://github.com/"+project+".git", dir)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("create shallow clone: %v\n%s", err, out)
	}
	return dir
}

// TestRegisterReadMissingPredicate checks that repository reads treat HTTP 409
// as a missing repository while HTTP 422 non-fast-forward Conflict stays a read
// failure.
func TestRegisterReadMissingPredicate(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		status     int
		body       string
		want       apperr.Code
		wantDetail string
	}{
		{
			name:       "409 treated as missing repository",
			status:     http.StatusConflict,
			body:       `{"message":"Git Repository is empty."}`,
			want:       apperr.InvalidArgument,
			wantDetail: "repository example/app is not visible on GitHub",
		},
		{
			name:       "422 non-fast-forward conflict is read failure",
			status:     http.StatusUnprocessableEntity,
			body:       `{"message":"Validation Failed","errors":[{"resource":"PullRequest","code":"custom","message":"not fast forward"}]}`,
			want:       apperr.ExternalUnavailable,
			wantDetail: "422",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			transport := issueRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				return issueJSONResponse(req, tc.status, tc.body), nil
			})
			core := newTestGitHubCore(t, Options{
				GitHubAPI: "http://127.0.0.1:1",
				GH:        testdataGH(t),
				Clock:     testclock.New(fixtureStart),
			}, func(cfg *github.CoreConfig) {
				cfg.HTTPClient = &http.Client{Transport: transport}
			})
			m := &module{gh: core}
			_, err := m.githubRepository(t.Context(), "example/app")
			appErr := registerRequireCode(t, err, tc.want)
			if !strings.Contains(appErr.Detail, tc.wantDetail) {
				t.Errorf("detail = %q, want mention of %q", appErr.Detail, tc.wantDetail)
			}
		})
	}
}

// TestRegisterTargetBaselineComments checks that a new project writes both
// comment positions at registration time, and that re-registration and target
// changes preserve them along with processed comments.
func TestRegisterTargetBaselineComments(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	repo := f.Repo("example/comment-baseline")
	clone := repo.Path()
	registerCreateBranch(t, repo, clone, "release", map[string]string{"release.txt": "release\n"})

	f.Clock.Advance(time.Hour + 750*time.Millisecond)
	first, err := f.M.Register(ctx, clone, "")
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	want := first.RegisteredAt.UTC().Truncate(time.Second).Format(time.RFC3339)
	positions, err := readPositionKeys(f.DB, first.ID)
	if err != nil {
		t.Fatalf("readPositionKeys: %v", err)
	}
	if positions[commentsSinceKey] != want || positions[commentsBaselineKey] != want {
		t.Errorf("comment positions = since %q baseline %q, want both %q",
			positions[commentsSinceKey], positions[commentsBaselineKey], want)
	}
	if got, ok := positions[commentsCursorKey]; ok {
		t.Errorf("comment cursor after registration = %q, want absent", got)
	}
	cursor := `{"since":"2026-06-01T10:00:00Z","page":3}`
	positions[commentsCursorKey] = cursor
	encoded, err := encodePositions(positions)
	if err != nil {
		t.Fatalf("encode positions with cursor: %v", err)
	}
	if err = f.DB.Exec(
		`UPDATE external_positions SET positions = ? WHERE project_id = ? AND source = ?`,
		encoded, first.ID, string(SourceGitHub),
	).Error; err != nil {
		t.Fatalf("insert comment cursor: %v", err)
	}
	if err = f.DB.Exec(
		`INSERT INTO external_issue_comments (project_id, comment_id, issue, created_at, seq) VALUES (?, ?, ?, ?, ?)`,
		first.ID, 77, 7, timeText(first.RegisteredAt), 1,
	).Error; err != nil {
		t.Fatalf("insert external_issue_comments: %v", err)
	}
	wantRows := []issueCommentRow{
		{ProjectID: first.ID, CommentID: 77, Issue: 7, CreatedAt: timeText(first.RegisteredAt), Seq: 1},
	}

	check := func(label string) {
		t.Helper()
		positions, readErr := readPositionKeys(f.DB, first.ID)
		if readErr != nil {
			t.Fatalf("%s readPositionKeys: %v", label, readErr)
		}
		if positions[commentsSinceKey] != want || positions[commentsBaselineKey] != want {
			t.Errorf("%s comment positions = since %q baseline %q, want both %q",
				label, positions[commentsSinceKey], positions[commentsBaselineKey], want)
		}
		if got := positions[commentsCursorKey]; got != cursor {
			t.Errorf("%s comment cursor = %q, want preserved %q", label, got, cursor)
		}
		if got := readIssueCommentRows(t, f.DB); !reflect.DeepEqual(got, wantRows) {
			t.Errorf("%s external_issue_comments = %+v, want %+v", label, got, wantRows)
		}
	}

	f.Clock.Advance(2 * time.Hour)
	again, err := f.M.Register(ctx, clone, "")
	if err != nil {
		t.Fatalf("Register same target: %v", err)
	}
	if again.ID != first.ID {
		t.Errorf("id after re-register = %d, want %d", again.ID, first.ID)
	}
	check("same target")

	f.Clock.Advance(2 * time.Hour)
	changed, err := f.M.Register(ctx, clone, "release")
	if err != nil {
		t.Fatalf("Register changed target: %v", err)
	}
	if changed.ID != first.ID || changed.Target != "release" {
		t.Errorf("project after target change = %+v, want id %d target release", changed, first.ID)
	}
	check("changed target")
}
