package sandbox

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"
)

type fixtureMetadata struct {
	Description   string            `json:"description"`
	DefaultBranch string            `json:"default_branch"`
	ExpectedHeads map[string]string `json:"expected_heads"`
}

func fixtureTestdataDir(t testing.TB) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatalf("runtime.Caller failed")
	}
	return filepath.Join(filepath.Dir(file), "testdata")
}

func fixtureReadMetadata(t testing.TB, name string) fixtureMetadata {
	t.Helper()
	path := filepath.Join(fixtureTestdataDir(t), "repos", name, "commits.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fixture metadata %s: %v", path, err)
	}
	var meta fixtureMetadata
	if err := json.Unmarshal(data, &meta); err != nil {
		t.Fatalf("decode fixture metadata %s: %v", path, err)
	}
	return meta
}

func fixtureSnapshotTree(t testing.TB, root string) map[string][]byte {
	t.Helper()
	snap := make(map[string][]byte)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == ".git" {
				t.Errorf("tree %s contains forbidden .git directory: %s", root, filepath.ToSlash(rel))
			}
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		snap[filepath.ToSlash(rel)] = data
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", root, err)
	}
	return snap
}

func fixtureAssertTreesEqual(t testing.TB, what string, before, after map[string][]byte) {
	t.Helper()
	for name, want := range before {
		got, ok := after[name]
		if !ok {
			t.Errorf("%s: %s disappeared", what, name)
			continue
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s: %s changed", what, name)
		}
	}
	for name := range after {
		if _, ok := before[name]; !ok {
			t.Errorf("%s: %s appeared", what, name)
		}
	}
}

func fixtureGitFails(t testing.TB, dir string, args ...string) bool {
	t.Helper()
	_, stderr, err := repoRawGit(t, dir, args...)
	if err == nil {
		return false
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, strings.TrimSpace(stderr))
	}
	return true
}

// TestLoadRepoFixtureGraphs checks each fixture's heads, remote refs and commit graph shape.
func TestLoadRepoFixtureGraphs(t *testing.T) {
	for _, name := range []string{"linear", "divergent", "with-merge"} {
		t.Run(name, func(t *testing.T) {
			meta := fixtureReadMetadata(t, name)
			r := LoadRepoFixture(t, name)
			clone := r.Path()
			if got := repoLocalHead(t, clone, "HEAD"); got != meta.ExpectedHeads["main"] {
				t.Errorf("HEAD = %s, want main head %s", got, meta.ExpectedHeads["main"])
			}
			for branch, want := range meta.ExpectedHeads {
				if got := repoLocalHead(t, clone, "refs/heads/"+branch); got != want {
					t.Errorf("local branch %s = %s, want %s", branch, got, want)
				}
				if got, ok := r.RemoteHead(branch); !ok || got != want {
					t.Errorf("RemoteHead(%s) = %s, %v, want %s, true", branch, got, ok, want)
				}
				if got, ok := r.RemoteHead("refs/heads/" + branch); !ok || got != want {
					t.Errorf("RemoteHead(refs/heads/%s) = %s, %v, want %s, true", branch, got, ok, want)
				}
				if !r.RemoteCommitExists(want) {
					t.Errorf("RemoteCommitExists(%s) = false", want)
				}
			}
			if heads := r.RemoteHeads(); !maps.Equal(heads, meta.ExpectedHeads) {
				t.Errorf("RemoteHeads = %v, want %v", heads, meta.ExpectedHeads)
			}
			if got := repoOriginMain(t, clone); got != meta.ExpectedHeads["main"] {
				t.Errorf("origin/main = %s, want %s", got, meta.ExpectedHeads["main"])
			}

			switch name {
			case "linear":
				if got := repoMustRawGit(t, clone, "rev-list", "--merges", "HEAD"); got != "" {
					t.Errorf("linear history contains merge commits: %s", got)
				}
				commits := strings.Fields(repoMustRawGit(t, clone, "rev-list", "HEAD"))
				if len(commits) != 3 {
					t.Fatalf("linear history has %d commits, want initial commit plus two fixture commits", len(commits))
				}
				main := meta.ExpectedHeads["main"]
				repoAssertCommit(t, clone, main, "commit 3", repoStartUnix+2)
				repoAssertCommit(t, clone, commits[1], "commit 2", repoStartUnix+1)
				repoAssertCommit(t, clone, commits[2], "commit 1", repoStartUnix)
				if got := repoMustRawGit(t, clone, "show", "main:src/app.txt"); got != "v2" {
					t.Errorf("linear src/app.txt = %q, want v2", got)
				}
				if got := repoMustRawGit(t, clone, "show", "main:docs/notes.txt"); got != "linear history" {
					t.Errorf("linear docs/notes.txt = %q, want linear history", got)
				}
				for _, want := range []struct {
					base, head, relation string
				}{
					{commits[2], main, "ahead"},
					{main, commits[2], "behind"},
					{main, main, "identical"},
				} {
					rel, found, err := r.CompareRemoteCommits(want.base, want.head)
					if err != nil || !found || rel != want.relation {
						t.Errorf("CompareRemoteCommits(%s, %s) = %q, %v, %v, want %q, true, nil", want.base, want.head, rel, found, err, want.relation)
					}
				}
			case "divergent":
				main := meta.ExpectedHeads["main"]
				feature := meta.ExpectedHeads["feature"]
				if main == feature {
					t.Fatalf("divergent heads are equal: %s", main)
				}
				if !fixtureGitFails(t, clone, "merge-base", "--is-ancestor", main, feature) {
					t.Errorf("main %s is unexpectedly an ancestor of feature %s", main, feature)
				}
				if !fixtureGitFails(t, clone, "merge-base", "--is-ancestor", feature, main) {
					t.Errorf("feature %s is unexpectedly an ancestor of main %s", feature, main)
				}
				shared := repoMustRawGit(t, clone, "merge-base", "main", "feature")
				if shared == main || shared == feature {
					t.Errorf("merge-base = %s, want common ancestor distinct from both heads", shared)
				}
				if got := repoMustRawGit(t, clone, "rev-parse", "main^"); got != shared {
					t.Errorf("main^ = %s, want merge-base %s", got, shared)
				}
				if got := repoMustRawGit(t, clone, "rev-parse", "feature^"); got != shared {
					t.Errorf("feature^ = %s, want merge-base %s", got, shared)
				}
				repoAssertCommit(t, clone, main, "commit 5", repoStartUnix+4)
				repoAssertCommit(t, clone, feature, "commit 4", repoStartUnix+3)
				for _, tc := range []struct {
					ref, file, content string
				}{
					{"main", "src/app.txt", "shared"},
					{"main", "main.txt", "main branch"},
					{"feature", "src/app.txt", "shared"},
					{"feature", "feature.txt", "feature branch"},
				} {
					if got := repoMustRawGit(t, clone, "show", tc.ref+":"+tc.file); got != tc.content {
						t.Errorf("%s:%s = %q, want %q", tc.ref, tc.file, got, tc.content)
					}
				}
				if !fixtureGitFails(t, clone, "cat-file", "-e", "main:feature.txt") {
					t.Errorf("main unexpectedly contains feature.txt")
				}
				if !fixtureGitFails(t, clone, "cat-file", "-e", "feature:main.txt") {
					t.Errorf("feature unexpectedly contains main.txt")
				}
				rel, found, err := r.CompareRemoteCommits(main, feature)
				if err != nil || !found || rel != "diverged" {
					t.Errorf("CompareRemoteCommits(main, feature) = %q, %v, %v, want diverged, true, nil", rel, found, err)
				}
				rel, found, err = r.CompareRemoteCommits(feature, main)
				if err != nil || !found || rel != "diverged" {
					t.Errorf("CompareRemoteCommits(feature, main) = %q, %v, %v, want diverged, true, nil", rel, found, err)
				}
				rel, found, err = r.CompareRemoteCommits(shared, main)
				if err != nil || !found || rel != "ahead" {
					t.Errorf("CompareRemoteCommits(shared, main) = %q, %v, %v, want ahead, true, nil", rel, found, err)
				}
			case "with-merge":
				main := meta.ExpectedHeads["main"]
				feature := meta.ExpectedHeads["feature"]
				line := repoMustRawGit(t, clone, "rev-list", "--parents", "-n", "1", "HEAD")
				fields := strings.Fields(line)
				if len(fields) != 3 {
					t.Fatalf("with-merge HEAD = %q, want a merge commit with two parents", line)
				}
				if fields[0] != main {
					t.Errorf("with-merge HEAD = %s, want main head %s", fields[0], main)
				}
				if fields[2] != feature {
					t.Errorf("with-merge second parent = %s, want feature head %s", fields[2], feature)
				}
				repoAssertCommit(t, clone, main, "fixture merge feature into main", repoStartUnix+3)
				repoAssertCommit(t, clone, fields[1], "commit 4", repoStartUnix+3)
				repoAssertCommit(t, clone, feature, "commit 3", repoStartUnix+2)
				for _, tc := range []struct {
					ref, file, content string
				}{
					{"main", "src/app.txt", "v2"},
					{"main", "feature.txt", "feature change"},
					{"feature", "src/app.txt", "v1"},
					{"feature", "feature.txt", "feature change"},
				} {
					if got := repoMustRawGit(t, clone, "show", tc.ref+":"+tc.file); got != tc.content {
						t.Errorf("%s:%s = %q, want %q", tc.ref, tc.file, got, tc.content)
					}
				}
				for _, want := range []struct {
					base, head, relation string
				}{
					{feature, main, "ahead"},
					{main, feature, "behind"},
					{feature, feature, "identical"},
				} {
					rel, found, err := r.CompareRemoteCommits(want.base, want.head)
					if err != nil || !found || rel != want.relation {
						t.Errorf("CompareRemoteCommits(%s, %s) = %q, %v, %v, want %q, true, nil", want.base, want.head, rel, found, err, want.relation)
					}
				}
			}
		})
	}
}

// TestLoadRepoFixtureDeterministicAndIndependent checks repeated loads produce equal hashes in independent repositories.
func TestLoadRepoFixtureDeterministicAndIndependent(t *testing.T) {
	for _, name := range []string{"linear", "divergent", "with-merge"} {
		t.Run(name, func(t *testing.T) {
			meta := fixtureReadMetadata(t, name)
			first := LoadRepoFixture(t, name)
			second := LoadRepoFixture(t, name)
			if first.Path() == second.Path() {
				t.Fatalf("repeated loads share clone path %s", first.Path())
			}
			if first.barePath == second.barePath {
				t.Fatalf("repeated loads share bare path %s", first.barePath)
			}
			for branch, want := range meta.ExpectedHeads {
				for label, r := range map[string]*Repo{"first": first, "second": second} {
					if got := repoLocalHead(t, r.Path(), "refs/heads/"+branch); got != want {
						t.Errorf("%s local branch %s = %s, want %s", label, branch, got, want)
					}
					if got, ok := r.RemoteHead(branch); !ok || got != want {
						t.Errorf("%s RemoteHead(%s) = %s, %v, want %s, true", label, branch, got, ok, want)
					}
				}
			}

			if _, err := first.Git(first.Path(), "checkout", "-q", "-b", "only-first"); err != nil {
				t.Fatalf("create branch on first fixture: %v", err)
			}
			extra := first.Commit(first.Path(), map[string]string{"only-first.txt": "only first\n"})
			if !isFixtureHexSHA(extra) {
				t.Fatalf("Commit returned invalid hash %q", extra)
			}
			first.Push(first.Path(), "only-first")
			if got := first.RemoteHeads()["only-first"]; got != extra {
				t.Errorf("first RemoteHeads[only-first] = %q, want %q", got, extra)
			}
			if _, ok := second.RemoteHead("only-first"); ok {
				t.Errorf("second RemoteHead(only-first) exists after modifying first")
			}
			if heads := second.RemoteHeads(); !maps.Equal(heads, meta.ExpectedHeads) {
				t.Errorf("second RemoteHeads = %v, want %v", heads, meta.ExpectedHeads)
			}
		})
	}
}

// TestLoadRepoFixtureTestdataUnchanged checks fixture loading leaves testdata files untouched and matches embedded data.
func TestLoadRepoFixtureTestdataUnchanged(t *testing.T) {
	testdata := fixtureTestdataDir(t)
	before := fixtureSnapshotTree(t, testdata)
	for _, name := range []string{"linear", "divergent", "with-merge"} {
		LoadRepoFixture(t, name)
	}
	after := fixtureSnapshotTree(t, testdata)
	fixtureAssertTreesEqual(t, "testdata", before, after)
	for rel, data := range after {
		if !strings.HasPrefix(rel, "repos/") {
			continue
		}
		embedded, err := fs.ReadFile(repoFixturesFS, "testdata/"+rel)
		if err != nil {
			t.Errorf("embedded fixture %s: %v", rel, err)
			continue
		}
		if !bytes.Equal(embedded, data) {
			t.Errorf("embedded fixture %s differs from testdata file", rel)
		}
	}
}

// TestLoadRepoFixtureUnknownAndInvalid checks unknown and malformed fixtures fail with clear messages.
func TestLoadRepoFixtureUnknownAndInvalid(t *testing.T) {
	t.Run("unknown", func(t *testing.T) {
		obs := &repoRecordedTB{TB: t}
		var r *Repo
		repoRun(func() { r = loadRepoFixtureFS(obs, repoFixturesFS, "missing") })
		if r != nil || !obs.didFail() {
			t.Fatalf("LoadRepoFixture(unknown) = %v, failed = %v, want failure", r, obs.didFail())
		}
		joined := strings.Join(obs.failureMessages(), "\n")
		if !strings.Contains(joined, "unknown fixture") || !strings.Contains(joined, "missing") {
			t.Errorf("failure %q does not report unknown fixture name", joined)
		}
	})

	validHead := strings.Repeat("a", 40)
	cases := []struct {
		name       string
		fixture    string
		fixtureArg string
		want       string
	}{
		{
			name:       "invalid name",
			fixture:    "",
			fixtureArg: "../linear",
			want:       "invalid fixture name",
		},
		{
			name:       "malformed json",
			fixture:    "{",
			fixtureArg: "case",
			want:       "decode fixture",
		},
		{
			name:       "empty expected heads",
			fixture:    `{"expected_heads":{}}`,
			fixtureArg: "case",
			want:       "empty expected_heads",
		},
		{
			name:       "invalid head sha",
			fixture:    `{"expected_heads":{"main":"abc"}}`,
			fixtureArg: "case",
			want:       "40-character hex SHA",
		},
		{
			name:       "empty branch",
			fixture:    `{"expected_heads":{"":"` + validHead + `"}}`,
			fixtureArg: "case",
			want:       "invalid branch name",
		},
		{
			name:       "unsupported default branch",
			fixture:    `{"default_branch":"trunk","expected_heads":{"main":"` + validHead + `"}}`,
			fixtureArg: "case",
			want:       "unsupported default branch",
		},
		{
			name:       "unknown operation",
			fixture:    `{"expected_heads":{"main":"` + validHead + `"},"operations":[{"kind":"rebase"}]}`,
			fixtureArg: "case",
			want:       "unknown kind",
		},
		{
			name:       "commit empty branch",
			fixture:    `{"expected_heads":{"main":"` + validHead + `"},"operations":[{"kind":"commit","files":{"a.txt":"a\n"}}]}`,
			fixtureArg: "case",
			want:       "commit branch is empty",
		},
		{
			name:       "merge missing into",
			fixture:    `{"expected_heads":{"main":"` + validHead + `"},"operations":[{"kind":"merge","branch":"feature"}]}`,
			fixtureArg: "case",
			want:       "merge branch and into are required",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var fsys fs.FS
			if tc.fixtureArg == "case" {
				fsys = fstest.MapFS{
					"testdata/repos/case/commits.json": &fstest.MapFile{Data: []byte(tc.fixture)},
				}
			} else {
				fsys = fstest.MapFS{}
			}
			obs := &repoRecordedTB{TB: t}
			var r *Repo
			repoRun(func() { r = loadRepoFixtureFS(obs, fsys, tc.fixtureArg) })
			if r != nil || !obs.didFail() {
				t.Fatalf("LoadRepoFixture = %v, failed = %v, want failure", r, obs.didFail())
			}
			joined := strings.Join(obs.failureMessages(), "\n")
			if !strings.Contains(joined, tc.want) {
				t.Errorf("failure %q does not contain %q", joined, tc.want)
			}
		})
	}
}

// TestLoadRepoFixtureExpectedHeadsMismatch checks a fixture with a mismatched expected head fails the test.
func TestLoadRepoFixtureExpectedHeadsMismatch(t *testing.T) {
	fixtureJSON := []byte(`{
  "default_branch": "main",
  "operations": [{"kind": "commit", "branch": "main", "files": {"a.txt": "a\n"}}],
  "expected_heads": {"main": "0000000000000000000000000000000000000000"}
}`)
	fsys := fstest.MapFS{
		"testdata/repos/mismatch/commits.json": &fstest.MapFile{Data: fixtureJSON},
	}
	obs := &repoRecordedTB{TB: t}
	var r *Repo
	repoRun(func() { r = loadRepoFixtureFS(obs, fsys, "mismatch") })
	if r != nil || !obs.didFail() {
		t.Fatalf("LoadRepoFixture(mismatch) = %v, failed = %v, want failure", r, obs.didFail())
	}
	joined := strings.Join(obs.failureMessages(), "\n")
	if !strings.Contains(joined, "expected_heads") || !strings.Contains(joined, "mismatch") {
		t.Errorf("failure %q does not report expected_heads mismatch", joined)
	}
	before := len(obs.failureMessages())
	obs.runCleanups()
	if after := len(obs.failureMessages()); after != before {
		t.Errorf("cleanup reported %d additional failure(s): %v", after-before, obs.failureMessages()[before:])
	}
}

// TestLoadRepoFixtureProjectOption checks explicit fixture project selection and duplicate rejection.
func TestLoadRepoFixtureProjectOption(t *testing.T) {
	t.Run("explicit project", func(t *testing.T) {
		r := LoadRepoFixture(t, "linear", WithFixtureProject("example/fixture"))
		if r.project != "example/fixture" {
			t.Errorf("project = %q, want example/fixture", r.project)
		}
		if want := filepath.Join(r.env.bareDir, "example", "fixture.git"); r.barePath != want {
			t.Errorf("barePath = %q, want %q", r.barePath, want)
		}
		meta := fixtureReadMetadata(t, "linear")
		if got, ok := r.RemoteHead("main"); !ok || got != meta.ExpectedHeads["main"] {
			t.Errorf("RemoteHead(main) = %q, %v, want %s, true", got, ok, meta.ExpectedHeads["main"])
		}
	})
	t.Run("invalid projects", func(t *testing.T) {
		for _, project := range []string{"/abs", "a/../b", "a/", "a//b", `a\b`} {
			obs := &repoRecordedTB{TB: t}
			var r *Repo
			repoRun(func() {
				r = loadRepoFixtureFS(obs, repoFixturesFS, "linear", WithFixtureProject(project))
			})
			if r != nil || !obs.didFail() {
				t.Errorf("project %q: LoadRepoFixture = %v, failed = %v, want failure", project, r, obs.didFail())
				continue
			}
			if joined := strings.Join(obs.failureMessages(), "\n"); !strings.Contains(joined, "project name") {
				t.Errorf("project %q: failure %q does not report invalid project", project, joined)
			}
		}
	})
	t.Run("duplicate project", func(t *testing.T) {
		obs := &repoRecordedTB{TB: t}
		var first, second *Repo
		repoRun(func() {
			first = loadRepoFixtureFS(obs, repoFixturesFS, "linear", WithFixtureProject("dup/app"))
		})
		if first == nil || obs.didFail() {
			t.Fatalf("first load failed: %v", obs.failureMessages())
		}
		repoRun(func() {
			second = loadRepoFixtureFS(obs, repoFixturesFS, "linear", WithFixtureProject("dup/app"))
		})
		if second != nil || !obs.didFail() {
			t.Fatalf("duplicate project load = %v, failed = %v, want failure", second, obs.didFail())
		}
		if joined := strings.Join(obs.failureMessages(), "\n"); !strings.Contains(joined, "already loaded") {
			t.Errorf("failure %q does not report duplicate project", joined)
		}
		obs.runCleanups()
	})
}

// TestFixtureIsolatedGitEnvironment checks fixtures run with isolated git config and fixed commit metadata.
func TestFixtureIsolatedGitEnvironment(t *testing.T) {
	t.Setenv("GIT_AUTHOR_NAME", "Injected Author")
	t.Setenv("GIT_COMMITTER_EMAIL", "injected@example.invalid")
	t.Setenv("GIT_AUTHOR_DATE", "2030-01-01T00:00:00Z")
	r := LoadRepoFixture(t, "linear")
	env := r.env
	if !filepath.IsAbs(env.gitPath) {
		t.Errorf("gitPath = %q, want absolute", env.gitPath)
	}
	if got := os.Getenv("GIT_CONFIG_GLOBAL"); got == "" || !strings.HasPrefix(got, env.root+string(os.PathSeparator)) {
		t.Errorf("GIT_CONFIG_GLOBAL = %q, want file under sandbox root %s", got, env.root)
	}
	if got := os.Getenv("GIT_CONFIG_NOSYSTEM"); got != "1" {
		t.Errorf("GIT_CONFIG_NOSYSTEM = %q, want 1", got)
	}
	if got := os.Getenv("GIT_ALLOW_PROTOCOL"); got != "file" {
		t.Errorf("GIT_ALLOW_PROTOCOL = %q, want file", got)
	}
	if got := os.Getenv("GIT_CEILING_DIRECTORIES"); got == "" {
		t.Errorf("GIT_CEILING_DIRECTORIES is empty")
	}
	meta := fixtureReadMetadata(t, "linear")
	repoAssertCommit(t, r.Path(), meta.ExpectedHeads["main"], "commit 3", repoStartUnix+2)
	for _, dir := range []string{r.barePath, filepath.Join(r.Path(), ".git")} {
		data, err := os.ReadFile(filepath.Join(dir, "config"))
		if err != nil {
			t.Fatalf("read config in %s: %v", dir, err)
		}
		text := string(data)
		if !strings.Contains(text, "[maintenance]") || !strings.Contains(text, "auto = false") ||
			!strings.Contains(text, "[gc]") || !strings.Contains(text, "auto = 0") {
			t.Errorf("config in %s does not disable auto maintenance:\n%s", dir, text)
		}
	}
}

// TestFixtureReadOperationsLeaveRemoteAndCloneUnchanged checks read bridge calls leave bare and clone state intact.
func TestFixtureReadOperationsLeaveRemoteAndCloneUnchanged(t *testing.T) {
	r := LoadRepoFixture(t, "with-merge")
	meta := fixtureReadMetadata(t, "with-merge")
	clone := r.Path()
	bareBefore := fixtureSnapshotTree(t, r.barePath)
	cloneBefore := remoteSnapshot(t, r.env, clone)

	for _, ref := range []string{"main", "refs/heads/main", "feature", "refs/heads/feature", "missing", "", "refs/heads/", "--all", "-n", "-h", "--"} {
		sha, ok := r.RemoteHead(ref)
		if ref == "main" || ref == "refs/heads/main" {
			if !ok || sha != meta.ExpectedHeads["main"] {
				t.Errorf("RemoteHead(%q) = %q, %v, want %s, true", ref, sha, ok, meta.ExpectedHeads["main"])
			}
			continue
		}
		if ref == "feature" || ref == "refs/heads/feature" {
			if !ok || sha != meta.ExpectedHeads["feature"] {
				t.Errorf("RemoteHead(%q) = %q, %v, want %s, true", ref, sha, ok, meta.ExpectedHeads["feature"])
			}
			continue
		}
		if ok || sha != "" {
			t.Errorf("RemoteHead(%q) = %q, %v, want \"\", false", ref, sha, ok)
		}
	}
	for _, rev := range []string{meta.ExpectedHeads["main"], meta.ExpectedHeads["feature"], "--all", "--bogus", "-n", "-h", "--", "--quiet", "", strings.Repeat("0", 40)} {
		want := rev == meta.ExpectedHeads["main"] || rev == meta.ExpectedHeads["feature"]
		if got := r.RemoteCommitExists(rev); got != want {
			t.Errorf("RemoteCommitExists(%q) = %v, want %v", rev, got, want)
		}
	}
	for _, tc := range []struct {
		base, head, want string
		found            bool
	}{
		{"--all", "main", "", false},
		{"main", "--bogus", "", false},
		{"-n", "main", "", false},
		{"-h", "main", "", false},
		{"--", "main", "", false},
		{"main", "--quiet", "", false},
		{"", "main", "", false},
		{"main", "", "", false},
		{" main ", "main", "identical", true},
	} {
		rel, found, err := r.CompareRemoteCommits(tc.base, tc.head)
		if err != nil {
			t.Errorf("CompareRemoteCommits(%q, %q) error: %v", tc.base, tc.head, err)
			continue
		}
		if rel != tc.want || found != tc.found {
			t.Errorf("CompareRemoteCommits(%q, %q) = %q, %v, want %q, %v", tc.base, tc.head, rel, found, tc.want, tc.found)
		}
	}
	if heads := r.RemoteHeads(); !maps.Equal(heads, meta.ExpectedHeads) {
		t.Errorf("RemoteHeads = %v, want %v", heads, meta.ExpectedHeads)
	}
	fixtureAssertTreesEqual(t, "bare remote", bareBefore, fixtureSnapshotTree(t, r.barePath))
	remoteAssertUnchanged(t, cloneBefore, remoteSnapshot(t, r.env, clone))
}

// TestFixtureSegmentPushLandAndDelete checks segment branch push, fast-forward landing and remote branch deletion.
func TestFixtureSegmentPushLandAndDelete(t *testing.T) {
	r := LoadRepoFixture(t, "linear")
	meta := fixtureReadMetadata(t, "linear")
	oldMain := meta.ExpectedHeads["main"]
	clone := r.Path()

	if _, err := r.Git(clone, "checkout", "-q", "-b", "segment-1"); err != nil {
		t.Fatalf("checkout segment-1: %v", err)
	}
	segment := r.Commit(clone, map[string]string{"segment.txt": "segment\n"})
	r.Push(clone, "segment-1")
	heads := r.RemoteHeads()
	if heads["main"] != oldMain || heads["segment-1"] != segment {
		t.Errorf("RemoteHeads after segment push = %v, want main %s and segment-1 %s", heads, oldMain, segment)
	}
	if rel, found, err := r.CompareRemoteCommits(oldMain, segment); err != nil || !found || rel != "ahead" {
		t.Errorf("CompareRemoteCommits(main, segment) = %q, %v, %v, want ahead, true, nil", rel, found, err)
	}

	r.Land("segment-1")
	if got, ok := r.RemoteHead("main"); !ok || got != segment {
		t.Errorf("RemoteHead(main) after Land = %q, %v, want %s, true", got, ok, segment)
	}
	if got := repoLocalHead(t, clone, "refs/heads/main"); got != oldMain {
		t.Errorf("first clone local main = %s after Land, want %s", got, oldMain)
	}

	if _, err := r.Git(clone, "checkout", "-q", "main"); err != nil {
		t.Fatalf("checkout main: %v", err)
	}
	if _, err := r.Git(clone, "push", "-q", "origin", "--delete", "refs/heads/segment-1"); err != nil {
		t.Fatalf("delete remote segment-1: %v", err)
	}
	if got, ok := r.RemoteHead("segment-1"); ok || got != "" {
		t.Errorf("RemoteHead(segment-1) after delete = %q, %v, want \"\", false", got, ok)
	}
	if heads := r.RemoteHeads(); !maps.Equal(heads, map[string]string{"main": segment}) {
		t.Errorf("RemoteHeads after delete = %v, want main at %s", heads, segment)
	}
}

// TestFixtureTargetResetAndForcePush checks forcing the target with ResetTarget and force-push round trips.
func TestFixtureTargetResetAndForcePush(t *testing.T) {
	r := LoadRepoFixture(t, "divergent")
	meta := fixtureReadMetadata(t, "divergent")
	mainHead := meta.ExpectedHeads["main"]
	featureHead := meta.ExpectedHeads["feature"]
	clone := r.Path()
	second := r.Clone("second")

	r.ResetTarget(featureHead)
	if got, ok := r.RemoteHead("main"); !ok || got != featureHead {
		t.Errorf("RemoteHead(main) after ResetTarget = %q, %v, want %s, true", got, ok, featureHead)
	}
	if !r.RemoteCommitExists(mainHead) {
		t.Errorf("old main %s missing from bare remote after ResetTarget", mainHead)
	}
	if rel, found, err := r.CompareRemoteCommits(mainHead, featureHead); err != nil || !found || rel != "diverged" {
		t.Errorf("CompareRemoteCommits(old main, feature) = %q, %v, %v, want diverged, true, nil", rel, found, err)
	}
	for _, dir := range []string{clone, second} {
		if got := repoLocalHead(t, dir, "refs/heads/main"); got != mainHead {
			t.Errorf("clone %s local main = %s after ResetTarget, want %s", dir, got, mainHead)
		}
	}

	if _, err := r.Git(second, "push", "origin", "refs/heads/main:refs/heads/main"); err == nil {
		t.Fatalf("non-force push of diverged main unexpectedly succeeded")
	}
	if got, ok := r.RemoteHead("main"); !ok || got != featureHead {
		t.Errorf("rejected push changed RemoteHead(main) to %q, %v, want %s, true", got, ok, featureHead)
	}
	if _, err := r.Git(second, "push", "--force", "origin", "refs/heads/main:refs/heads/main"); err != nil {
		t.Fatalf("force push main: %v", err)
	}
	if got, ok := r.RemoteHead("main"); !ok || got != mainHead {
		t.Errorf("RemoteHead(main) after force push = %q, %v, want %s, true", got, ok, mainHead)
	}
	if heads := r.RemoteHeads(); !maps.Equal(heads, meta.ExpectedHeads) {
		t.Errorf("RemoteHeads after force push = %v, want %v", heads, meta.ExpectedHeads)
	}
}

// TestFixtureWorktreeRoundTrip checks worktrees on existing and new branches commit and push back to the fixture remote.
func TestFixtureWorktreeRoundTrip(t *testing.T) {
	r := LoadRepoFixture(t, "with-merge")
	meta := fixtureReadMetadata(t, "with-merge")
	clone := r.Path()

	existing := r.Worktree(clone, "feature")
	if got := repoMustRawGit(t, existing, "symbolic-ref", "--short", "HEAD"); got != "feature" {
		t.Errorf("existing worktree branch = %q, want feature", got)
	}
	if got := repoLocalHead(t, existing, "HEAD"); got != meta.ExpectedHeads["feature"] {
		t.Errorf("existing worktree head = %s, want %s", got, meta.ExpectedHeads["feature"])
	}
	updated := r.Commit(existing, map[string]string{"feature-extra.txt": "extra\n"})
	r.Push(existing, "feature")
	if got, ok := r.RemoteHead("feature"); !ok || got != updated {
		t.Errorf("RemoteHead(feature) after worktree push = %q, %v, want %s, true", got, ok, updated)
	}

	fresh := r.Worktree(clone, "segment-wt")
	if got := repoMustRawGit(t, fresh, "symbolic-ref", "--short", "HEAD"); got != "segment-wt" {
		t.Errorf("new worktree branch = %q, want segment-wt", got)
	}
	if got := repoLocalHead(t, fresh, "HEAD"); got != meta.ExpectedHeads["main"] {
		t.Errorf("new worktree head = %s, want origin/main %s", got, meta.ExpectedHeads["main"])
	}
	segment := r.Commit(fresh, map[string]string{"segment-wt.txt": "segment\n"})
	r.Push(fresh, "segment-wt")
	if got, ok := r.RemoteHead("segment-wt"); !ok || got != segment {
		t.Errorf("RemoteHead(segment-wt) after worktree push = %q, %v, want %s, true", got, ok, segment)
	}
	worktrees := repoMustRawGit(t, clone, "worktree", "list", "--porcelain")
	for _, path := range []string{existing, fresh} {
		if !strings.Contains(worktrees, "worktree "+path) {
			t.Errorf("worktree list does not include %s:\n%s", path, worktrees)
		}
	}
}

// TestFixtureExternalChangeAndBrokenRemote checks external pushes, broken remote caching and restore.
func TestFixtureExternalChangeAndBrokenRemote(t *testing.T) {
	r := LoadRepoFixture(t, "linear")
	meta := fixtureReadMetadata(t, "linear")
	oldMain := meta.ExpectedHeads["main"]
	clone := r.Path()
	other := r.Clone("external")

	external := r.Commit(other, map[string]string{"external.txt": "external\n"})
	r.Push(other, "main")
	if got, ok := r.RemoteHead("main"); !ok || got != external {
		t.Errorf("RemoteHead(main) after external push = %q, %v, want %s, true", got, ok, external)
	}
	if got := repoLocalHead(t, clone, "refs/heads/main"); got != oldMain {
		t.Errorf("first clone local main = %s after external push, want %s", got, oldMain)
	}
	if got := repoOriginMain(t, clone); got != oldMain {
		t.Errorf("first clone origin/main = %s after external push, want %s", got, oldMain)
	}
	if rel, found, err := r.CompareRemoteCommits(oldMain, external); err != nil || !found || rel != "ahead" {
		t.Errorf("CompareRemoteCommits(old main, external) = %q, %v, %v, want ahead, true, nil", rel, found, err)
	}

	heads := r.RemoteHeads()
	r.Break()
	if got := r.RemoteHeads(); !maps.Equal(got, heads) {
		t.Errorf("RemoteHeads while broken = %v, want cached %v", got, heads)
	}
	mutated := r.RemoteHeads()
	mutated["main"] = "changed"
	if got := r.RemoteHeads()["main"]; got != external {
		t.Errorf("mutating RemoteHeads result changed cache to %q", got)
	}
	if got, ok := r.RemoteHead("main"); !ok || got != external {
		t.Errorf("RemoteHead(main) while broken = %q, %v, want %s, true", got, ok, external)
	}
	if got, ok := r.RemoteHead("missing"); ok || got != "" {
		t.Errorf("RemoteHead(missing) while broken = %q, %v, want \"\", false", got, ok)
	}
	if r.RemoteCommitExists(external) {
		t.Errorf("RemoteCommitExists while broken = true, want false")
	}
	if rel, found, err := r.CompareRemoteCommits(oldMain, external); !errors.Is(err, errRemoteUnavailable) || found || rel != "" {
		t.Errorf("CompareRemoteCommits while broken = %q, %v, %v, want \"\", false, unavailable", rel, found, err)
	}
	r.Break()
	if got := r.RemoteHeads(); !maps.Equal(got, heads) {
		t.Errorf("RemoteHeads after restore = %v, want %v", got, heads)
	}
	if got, ok := r.RemoteHead("main"); !ok || got != external {
		t.Errorf("RemoteHead(main) after restore = %q, %v, want %s, true", got, ok, external)
	}
	if rel, found, err := r.CompareRemoteCommits(oldMain, external); err != nil || !found || rel != "ahead" {
		t.Errorf("CompareRemoteCommits after restore = %q, %v, %v, want ahead, true, nil", rel, found, err)
	}
}

// TestFixtureRoundTripRestoresSnapshot checks fixture helpers leave the first clone at its recorded baseline.
func TestFixtureRoundTripRestoresSnapshot(t *testing.T) {
	r := LoadRepoFixture(t, "with-merge")
	meta := fixtureReadMetadata(t, "with-merge")
	clone := r.Path()
	if got := repoLocalHead(t, clone, "refs/heads/main"); got != meta.ExpectedHeads["main"] {
		t.Fatalf("main = %s, want %s", got, meta.ExpectedHeads["main"])
	}
	before := remoteSnapshot(t, r.env, clone)
	if _, err := r.Git(clone, "status", "--porcelain"); err != nil {
		t.Fatalf("git status: %v", err)
	}
	if got := r.RemoteHeads(); !maps.Equal(got, meta.ExpectedHeads) {
		t.Errorf("RemoteHeads = %v, want %v", got, meta.ExpectedHeads)
	}
	after := remoteSnapshot(t, r.env, clone)
	if !reflect.DeepEqual(before, after) {
		remoteAssertUnchanged(t, before, after)
	}
}
