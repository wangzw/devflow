package sandbox

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
)

//go:embed testdata/repos
var repoFixturesFS embed.FS

const (
	repoFixturesDir = "testdata/repos"
	fixtureDescPath = "commits.json"
)

// RepoOption configures LoadRepoFixture.
type RepoOption func(*fixtureOptions)

type fixtureOptions struct {
	project string
}

// withFixtureProject sets the sandbox project name used for the loaded fixture
// repository. Without it each load uses a unique project under fixtures/<name>.
func withFixtureProject(project string) RepoOption {
	return func(o *fixtureOptions) {
		o.project = project
	}
}

type repoFixture struct {
	Description   string            `json:"description"`
	DefaultBranch string            `json:"default_branch"`
	Operations    []repoFixtureOp   `json:"operations"`
	ExpectedHeads map[string]string `json:"expected_heads"`
}

type repoFixtureOp struct {
	Kind   string            `json:"kind"`
	Branch string            `json:"branch"`
	Into   string            `json:"into"`
	Files  map[string]string `json:"files"`
}

type fixtureEnvKey struct {
	name string
	tb   uintptr
}

var (
	fixtureEnvMu sync.Mutex
	fixtureEnvs  = make(map[fixtureEnvKey]*Env)
)

// LoadRepoFixture builds the repository described by
// testdata/repos/<name>/commits.json in a fresh sandbox repository, pushes
// every expected branch and fails t when a branch head differs from
// expected_heads or when the fixture is unknown. Supported fixture names are
// linear, divergent and with-merge. The JSON file has description, optional
// default_branch (main when set), operations (commit with branch and files;
// merge with branch and into) and expected_heads.
//
// Commit hashes are deterministic for the sandbox git environment: commits
// start from the initial sandbox commit and use the fixed author and committer
// "Devflow Sandbox <sandbox@devflow.invalid>", commit messages "commit N", and
// timestamps starting at 2026-01-01T00:00:00Z and advancing one second per
// commit; merge commits use "fixture merge <branch> into <into>" and the
// current sequence timestamp. expected_heads are therefore pinned to that
// baseline and differ from fixtures built with another identity.
//
// The first call sets up the sandbox environment for t; callers must not call
// Setup for the same test. Repeated calls in one test share the environment
// and create independent repositories. LoadRepoFixture cannot be used in a
// parallel test.
func LoadRepoFixture(t testing.TB, name string, opts ...RepoOption) *Repo {
	t.Helper()
	return loadRepoFixtureFS(t, repoFixturesFS, name, opts...)
}

func loadRepoFixtureFS(t testing.TB, fsys fs.FS, name string, opts ...RepoOption) *Repo {
	t.Helper()
	var o fixtureOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	if err := validateFixtureName(name); err != nil {
		t.Fatalf("sandbox.LoadRepoFixture: invalid fixture name %q: %v", name, err)
		return nil
	}
	file := path.Join(repoFixturesDir, name, fixtureDescPath)
	data, err := fs.ReadFile(fsys, file)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("sandbox.LoadRepoFixture: unknown fixture %q", name)
			return nil
		}
		t.Fatalf("sandbox.LoadRepoFixture: read fixture %q: %v", name, err)
		return nil
	}
	var fixture repoFixture
	if err = json.Unmarshal(data, &fixture); err != nil {
		t.Fatalf("sandbox.LoadRepoFixture: decode fixture %q: %v", name, err)
		return nil
	}
	branches, err := validateRepoFixture(name, &fixture)
	if err != nil {
		t.Fatalf("sandbox.LoadRepoFixture: %v", err)
		return nil
	}
	if o.project != "" {
		if err := validateFixtureProject(o.project); err != nil {
			t.Fatalf("sandbox.LoadRepoFixture: fixture %q: %v", name, err)
			return nil
		}
	}

	env := fixtureEnv(t)
	project := o.project
	if project == "" {
		project = nextFixtureProject(env, name)
	} else {
		if fixtureProjectExists(env, project) {
			t.Fatalf("sandbox.LoadRepoFixture: fixture %q: project %q is already loaded in this sandbox", name, project)
			return nil
		}
	}
	r := env.Repo(project)
	buildRepoFixture(t, r, name, &fixture, branches)
	return r
}

func validateFixtureName(name string) error {
	if name == "" {
		return errors.New("empty name")
	}
	if !fs.ValidPath(name) {
		return errors.New("name must be a slash-separated relative path without . or .. elements")
	}
	return nil
}

func validateFixtureProject(project string) error {
	if project == "" {
		return errors.New("project name is empty")
	}
	if strings.HasPrefix(project, "/") || strings.Contains(project, "\\") {
		return fmt.Errorf("project name %q must be a relative slash-separated path", project)
	}
	for _, part := range strings.Split(project, "/") {
		if part == "" || part == "." || part == ".." {
			return fmt.Errorf("project name %q has an invalid path element", project)
		}
	}
	return nil
}

func validateRepoFixture(name string, fixture *repoFixture) ([]string, error) {
	if fixture.DefaultBranch != "" && fixture.DefaultBranch != repoMainBranch {
		return nil, fmt.Errorf("fixture %q uses unsupported default branch %q; sandbox repositories use %q", name, fixture.DefaultBranch, repoMainBranch)
	}
	if len(fixture.ExpectedHeads) == 0 {
		return nil, fmt.Errorf("fixture %q has empty expected_heads", name)
	}
	branches := make([]string, 0, len(fixture.ExpectedHeads))
	for branch, sha := range fixture.ExpectedHeads {
		if branch == "" || strings.TrimSpace(branch) != branch {
			return nil, fmt.Errorf("fixture %q has invalid branch name %q in expected_heads", name, branch)
		}
		if !isFixtureHexSHA(sha) {
			return nil, fmt.Errorf("fixture %q expected_heads[%q] = %q is not a 40-character hex SHA", name, branch, sha)
		}
		branches = append(branches, branch)
	}
	sort.Strings(branches)
	for i, op := range fixture.Operations {
		switch op.Kind {
		case "commit":
			if op.Branch == "" {
				return nil, fmt.Errorf("fixture %q operation %d: commit branch is empty", name, i)
			}
		case "merge":
			if op.Branch == "" || op.Into == "" {
				return nil, fmt.Errorf("fixture %q operation %d: merge branch and into are required", name, i)
			}
		default:
			return nil, fmt.Errorf("fixture %q operation %d: unknown kind %q", name, i, op.Kind)
		}
	}
	return branches, nil
}

func isFixtureHexSHA(value string) bool {
	if len(value) != 40 {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

func fixtureEnv(t testing.TB) *Env {
	t.Helper()
	key := fixtureEnvKeyFor(t)
	fixtureEnvMu.Lock()
	defer fixtureEnvMu.Unlock()
	if env, ok := fixtureEnvs[key]; ok {
		return env
	}
	env := Setup(t)
	fixtureEnvs[key] = env
	t.Cleanup(func() {
		fixtureEnvMu.Lock()
		delete(fixtureEnvs, key)
		fixtureEnvMu.Unlock()
	})
	return env
}

func fixtureEnvKeyFor(t testing.TB) fixtureEnvKey {
	key := fixtureEnvKey{name: t.Name()}
	v := reflect.ValueOf(t)
	if v.IsValid() && v.Kind() == reflect.Pointer {
		key.tb = v.Pointer()
	}
	return key
}

func nextFixtureProject(env *Env, name string) string {
	base := path.Join("fixtures", name)
	env.repoStore.mu.Lock()
	defer env.repoStore.mu.Unlock()
	candidate := base
	for i := 2; ; i++ {
		if _, ok := env.repoStore.repos[candidate]; !ok {
			return candidate
		}
		candidate = fmt.Sprintf("%s-%d", base, i)
	}
}

func fixtureProjectExists(env *Env, project string) bool {
	env.repoStore.mu.Lock()
	defer env.repoStore.mu.Unlock()
	_, ok := env.repoStore.repos[project]
	return ok
}

func buildRepoFixture(t testing.TB, r *Repo, name string, fixture *repoFixture, branches []string) {
	t.Helper()
	clone := r.Path()
	for i, op := range fixture.Operations {
		switch op.Kind {
		case "commit":
			fixtureCheckout(t, r, clone, name, op.Branch)
			if sha := r.Commit(clone, op.Files); !isFixtureHexSHA(sha) {
				t.Fatalf("sandbox.LoadRepoFixture: fixture %q operation %d: commit returned invalid hash %q", name, i, sha)
			}
		case "merge":
			fixtureCheckout(t, r, clone, name, op.Into)
			message := fmt.Sprintf("fixture merge %s into %s", op.Branch, op.Into)
			if _, err := r.Git(clone, "merge", "--no-ff", "-m", message, op.Branch); err != nil {
				t.Fatalf("sandbox.LoadRepoFixture: fixture %q operation %d: %v", name, i, err)
			}
		}
	}
	for _, branch := range branches {
		want := fixture.ExpectedHeads[branch]
		out, err := r.Git(clone, "rev-parse", "--verify", "refs/heads/"+branch)
		if err != nil {
			t.Fatalf("sandbox.LoadRepoFixture: fixture %q branch %q: %v", name, branch, err)
		}
		if got := strings.TrimSpace(out); got != want {
			t.Fatalf("sandbox.LoadRepoFixture: fixture %q branch %q local head = %s, expected_heads = %s", name, branch, got, want)
		}
		r.Push(clone, branch)
		remote, ok := r.RemoteHead(branch)
		if !ok {
			t.Fatalf("sandbox.LoadRepoFixture: fixture %q branch %q missing on remote after push", name, branch)
		}
		if remote != want {
			t.Fatalf("sandbox.LoadRepoFixture: fixture %q branch %q remote head = %s, expected_heads = %s", name, branch, remote, want)
		}
	}
	if heads := r.RemoteHeads(); len(heads) != len(fixture.ExpectedHeads) {
		t.Fatalf("sandbox.LoadRepoFixture: fixture %q remote heads = %v, want %v", name, heads, fixture.ExpectedHeads)
	}
}

func fixtureCheckout(t testing.TB, r *Repo, clone, name, branch string) {
	t.Helper()
	date := fixtureDate(r)
	exists, err := r.refExists(clone, date, "refs/heads/"+branch)
	if err != nil {
		t.Fatalf("sandbox.LoadRepoFixture: fixture %q branch %q: %v", name, branch, err)
	}
	if exists {
		if _, err := r.Git(clone, "checkout", "-q", branch); err != nil {
			t.Fatalf("sandbox.LoadRepoFixture: fixture %q checkout %q: %v", name, branch, err)
		}
		return
	}
	if _, err := r.Git(clone, "checkout", "-q", "-b", branch); err != nil {
		t.Fatalf("sandbox.LoadRepoFixture: fixture %q create branch %q: %v", name, branch, err)
	}
}

func fixtureDate(r *Repo) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return repoDate(r.seq)
}
