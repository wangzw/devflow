package testkit

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vislake/speed/pkg/core"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/sandbox"
)

var (
	_ fakegithub.RemoteBridge     = (*sandbox.Repo)(nil)
	_ fakegithub.RemoteComparer   = (*sandbox.Repo)(nil)
	_ fakegithub.RefUpdateFailure = (*sandbox.RefUpdateError)(nil)
)

func writableRequest(t *testing.T, method, url, body string) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatalf("new %s %s: %v", method, url, err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("User-Agent", "testkit-writable-test")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s %s response: %v", method, url, err)
	}
	return resp.StatusCode, data
}

func writableRawGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = os.Environ()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, strings.TrimSpace(string(out)))
	}
}

func TestHarnessEnableWritesByOption(t *testing.T) {
	h := NewHarness(t, WithWritableProjects("acme/widget"), WithWritableProjects("acme/second"))
	repo := h.Repo("acme/widget")
	second := h.Repo("acme/second")
	plain := h.Repo("acme/plain")

	for _, tc := range []struct {
		project string
		repo    *SandboxRepo
		want    bool
	}{
		{"acme/widget", repo, true},
		{"acme/second", second, true},
		{"acme/plain", plain, false},
	} {
		if got := h.GitHub().WritesEnabled(tc.project); got != tc.want {
			t.Errorf("WritesEnabled(%q) = %v, want %v", tc.project, got, tc.want)
		}
		details, ok := h.GitHub().RepoDetails(tc.project)
		if !ok {
			t.Fatalf("RepoDetails(%q) missing", tc.project)
		}
		if details.WriteEnabled != tc.want {
			t.Errorf("RepoDetails(%q).WriteEnabled = %v, want %v", tc.project, details.WriteEnabled, tc.want)
		}
		if tc.want && details.Remote != tc.repo {
			t.Errorf("RepoDetails(%q).Remote = %T, want sandbox repo", tc.project, details.Remote)
		}
		if !tc.want && details.Remote != nil {
			t.Errorf("RepoDetails(%q).Remote = %T, want nil", tc.project, details.Remote)
		}
	}
}

func TestHarnessEnableWritesAfterRepoPreservesState(t *testing.T) {
	h := NewHarness(t)
	repo := h.Repo("acme/widget")
	if h.GitHub().WritesEnabled("acme/widget") {
		t.Fatalf("Repo enabled writes without WithWritableProjects or EnableWrites")
	}
	clone := repo.Path()
	initial := repo.RemoteHeads()["main"]
	if initial == "" {
		t.Fatalf("initial remote main head is empty")
	}
	h.GitHub().SetIssue("acme/widget", fakegithub.Issue{Number: 1, Title: "kept issue"})
	h.GitHub().SetPullRequest("acme/widget", fakegithub.PullRequest{
		Number: 2, Title: "kept pull", Head: "feature", HeadSHA: initial, Base: "main",
	})
	h.GitHub().SetRun("acme/widget", fakegithub.WorkflowRun{
		ID: 7, Name: "ci", HeadSHA: initial, Status: "completed", Conclusion: "success",
	})

	h.EnableWrites("acme/widget")
	h.EnableWrites("acme/widget")

	details, ok := h.GitHub().RepoDetails("acme/widget")
	if !ok || !details.WriteEnabled || details.Remote != repo {
		t.Fatalf("RepoDetails after EnableWrites = %+v, ok=%v", details, ok)
	}
	issues := h.GitHub().Issues("acme/widget")
	if len(issues) != 1 || issues[0].Title != "kept issue" {
		t.Errorf("issues after EnableWrites = %+v", issues)
	}
	pulls := h.GitHub().PullRequests("acme/widget")
	if len(pulls) != 1 || pulls[0].Title != "kept pull" {
		t.Errorf("pull requests after EnableWrites = %+v", pulls)
	}
	status, body := writableRequest(t, http.MethodGet, h.GitHub().URL()+"/repos/acme/widget/actions/runs/7", "")
	if status != http.StatusOK || !strings.Contains(string(body), `"ci"`) {
		t.Errorf("GET run status = %d body = %s", status, body)
	}

	next := repo.Commit(clone, map[string]string{"change.txt": "change\n"})
	status, body = writableRequest(t, http.MethodPatch,
		h.GitHub().URL()+"/repos/acme/widget/git/refs/heads/main", `{"sha":"`+next+`"}`)
	if status != http.StatusOK {
		t.Fatalf("PATCH ref status = %d body = %s", status, body)
	}
	var updated struct {
		Ref    string `json:"ref"`
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := json.Unmarshal(body, &updated); err != nil {
		t.Fatalf("decode PATCH ref response %q: %v", body, err)
	}
	if updated.Ref != "refs/heads/main" || updated.Object.SHA != next {
		t.Errorf("PATCH ref response = %+v, want refs/heads/main at %s", updated, next)
	}
	status, body = writableRequest(t, http.MethodGet,
		h.GitHub().URL()+"/repos/acme/widget/git/ref/heads/main", "")
	if status != http.StatusOK {
		t.Fatalf("GET ref status = %d body = %s", status, body)
	}
	var head struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := json.Unmarshal(body, &head); err != nil {
		t.Fatalf("decode GET ref response %q: %v", body, err)
	}
	if head.Object.SHA != next {
		t.Errorf("GET branch head = %s, want %s", head.Object.SHA, next)
	}
	if got := repo.RemoteHeads()["main"]; got != next {
		t.Errorf("RemoteHeads main = %s, want %s", got, next)
	}
}

func TestHarnessEnableWritesBeforeRepo(t *testing.T) {
	h := NewHarness(t)
	h.EnableWrites("acme/widget")
	h.EnableWrites("acme/widget")
	repo := h.Repo("acme/widget")
	other := h.Repo("acme/other")
	if !h.GitHub().WritesEnabled("acme/widget") {
		t.Errorf("EnableWrites before Repo did not enable writes")
	}
	details, ok := h.GitHub().RepoDetails("acme/widget")
	if !ok || details.Remote != repo || !details.WriteEnabled {
		t.Errorf("RepoDetails(acme/widget) = %+v, ok=%v", details, ok)
	}
	otherDetails, ok := h.GitHub().RepoDetails("acme/other")
	if !ok || otherDetails.Remote != nil || otherDetails.WriteEnabled {
		t.Errorf("RepoDetails(acme/other) = %+v, ok=%v", otherDetails, ok)
	}
	_ = other
}

func TestHarnessEnableWritesAfterRegister(t *testing.T) {
	stub := &scenarioStub{}
	migrations := harnessMigrations(t)
	factory := newProbeFactory("harness-writable-probe", 0, nil)
	opt := withTestModules(
		staticModules(migrations),
		func(_ host.Config, clk clock.Clock) []core.Module {
			return []core.Module{factory.module(clk), scenarioModule(stub)}
		},
	)
	h := NewHarness(t, opt)
	h.Start()
	h.Register("acme/widget")
	repo := h.Repo("acme/widget")
	if h.GitHub().WritesEnabled("acme/widget") {
		t.Fatalf("Register enabled writes without EnableWrites")
	}
	h.EnableWrites("acme/widget")
	details, ok := h.GitHub().RepoDetails("acme/widget")
	if !ok || !details.WriteEnabled || details.Remote != repo {
		t.Errorf("RepoDetails after EnableWrites post Register = %+v, ok=%v", details, ok)
	}
	h.Stop()
}

func TestHarnessEnableWritesInvalidProject(t *testing.T) {
	t.Run("option", func(t *testing.T) {
		rec := newHarnessTB(t)
		runInHarnessGoroutine(func() { _ = NewHarness(rec, WithWritableProjects("")) })
		if !rec.didFail() {
			t.Fatalf("WithWritableProjects with an empty project did not fail the test")
		}
		if joined := strings.Join(rec.failureMessages(), "\n"); !strings.Contains(joined, "non-empty project") {
			t.Errorf("failure %q does not describe the invalid project", joined)
		}
		rec.runCleanups()
	})

	t.Run("method", func(t *testing.T) {
		rec := newHarnessTB(t)
		var h *Harness
		runInHarnessGoroutine(func() { h = NewHarness(rec) })
		runInHarnessGoroutine(func() { h.EnableWrites("") })
		if !rec.didFail() {
			t.Fatalf("EnableWrites with an empty project did not fail the test")
		}
		if joined := strings.Join(rec.failureMessages(), "\n"); !strings.Contains(joined, "non-empty project") {
			t.Errorf("failure %q does not describe the invalid project", joined)
		}
		rec.runCleanups()
	})
}

func TestHarnessEnableWritesViaRestartOption(t *testing.T) {
	rec := newHarnessTB(t)
	var h *Harness
	runInHarnessGoroutine(func() { h = NewHarness(rec, withTestModules(staticModules())) })
	runInHarnessGoroutine(func() { h.Start() })
	var repo *SandboxRepo
	runInHarnessGoroutine(func() { repo = h.Repo("acme/widget") })
	if h.GitHub().WritesEnabled("acme/widget") {
		t.Fatalf("Repo enabled writes before Restart")
	}
	h.GitHub().SetIssue("acme/widget", fakegithub.Issue{Number: 1, Title: "kept issue"})
	runInHarnessGoroutine(func() { h.Restart(WithWritableProjects("acme/widget")) })
	if !h.GitHub().WritesEnabled("acme/widget") {
		t.Errorf("Restart(WithWritableProjects) did not enable writes")
	}
	details, ok := h.GitHub().RepoDetails("acme/widget")
	if !ok || details.Remote != repo || !details.WriteEnabled {
		t.Errorf("RepoDetails after Restart = %+v, ok=%v", details, ok)
	}
	if issues := h.GitHub().Issues("acme/widget"); len(issues) != 1 || issues[0].Title != "kept issue" {
		t.Errorf("issues after Restart = %+v", issues)
	}
	runInHarnessGoroutine(func() { h.Stop() })
	runInHarnessGoroutine(func() { rec.runCleanups() })
	if rec.didFail() {
		t.Fatalf("cleanup failed: %v", rec.failureMessages())
	}
}

func TestHarnessWriteCleanupAllowsServiceFetch(t *testing.T) {
	rec := newHarnessTB(t)
	var h *Harness
	runInHarnessGoroutine(func() { h = NewHarness(rec, WithWritableProjects("acme/widget")) })
	var repo *SandboxRepo
	runInHarnessGoroutine(func() { repo = h.Repo("acme/widget") })
	clone := repo.Path()
	var serviceClone string
	runInHarnessGoroutine(func() { serviceClone = repo.Clone("service") })
	runInHarnessGoroutine(func() {
		if _, err := repo.Git(clone, "checkout", "-q", "-b", "segment"); err != nil {
			rec.Fatalf("checkout segment: %v", err)
			return
		}
		repo.Commit(clone, map[string]string{"segment.txt": "segment\n"})
		repo.Push(clone, "segment")
		repo.Land("segment")
	})
	if rec.didFail() {
		t.Fatalf("setting up segment failed: %v", rec.failureMessages())
	}
	writableRawGit(t, serviceClone, "fetch", "-q", "--no-tags", "--no-write-fetch-head",
		"origin", "+refs/heads/*:refs/remotes/origin/*")
	runInHarnessGoroutine(func() { rec.runCleanups() })
	if rec.didFail() {
		t.Fatalf("writable project cleanup failed after service fetch: %v", rec.failureMessages())
	}
}

func TestHarnessWriteCleanupRejectsViolations(t *testing.T) {
	cases := []struct {
		name   string
		want   string
		change func(t *testing.T, h *Harness, repo *SandboxRepo)
	}{
		{
			name: "worktree file",
			want: "README.md",
			change: func(t *testing.T, _ *Harness, repo *SandboxRepo) {
				if err := os.WriteFile(filepath.Join(repo.Path(), "README.md"), []byte("changed\n"), 0o600); err != nil {
					t.Fatalf("modify clone file: %v", err)
				}
			},
		},
		{
			name: "local branch",
			want: "refs/heads/extra",
			change: func(t *testing.T, _ *Harness, repo *SandboxRepo) {
				writableRawGit(t, repo.Path(), "branch", "extra")
			},
		},
		{
			name: "FETCH_HEAD",
			want: "FETCH_HEAD",
			change: func(t *testing.T, _ *Harness, repo *SandboxRepo) {
				writableRawGit(t, repo.Path(), "fetch", "-q", "--no-tags", "origin", "main")
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := newHarnessTB(t)
			var h *Harness
			runInHarnessGoroutine(func() {
				h = NewHarness(rec, WithWritableProjects("acme/widget"), WithWritableProjects("acme/plain"))
			})
			var repo *SandboxRepo
			runInHarnessGoroutine(func() {
				repo = h.Repo("acme/widget")
				_ = h.Repo("acme/plain")
			})
			tc.change(t, h, repo)
			if rec.didFail() {
				t.Fatalf("unexpected failure before cleanup: %v", rec.failureMessages())
			}
			runInHarnessGoroutine(func() { rec.runCleanups() })
			if !rec.didFail() {
				t.Fatalf("writable cleanup did not report %s", tc.name)
			}
			if joined := strings.Join(rec.failureMessages(), "\n"); !strings.Contains(joined, tc.want) {
				t.Errorf("cleanup report %q does not contain %q", joined, tc.want)
			}
		})
	}

	t.Run("non-writable project", func(t *testing.T) {
		rec := newHarnessTB(t)
		var h *Harness
		runInHarnessGoroutine(func() {
			h = NewHarness(rec, WithWritableProjects("acme/widget"))
		})
		var plain *SandboxRepo
		runInHarnessGoroutine(func() {
			_ = h.Repo("acme/widget")
			plain = h.Repo("acme/plain")
		})
		if err := os.WriteFile(filepath.Join(plain.Path(), "README.md"), []byte("changed\n"), 0o600); err != nil {
			t.Fatalf("modify clone file: %v", err)
		}
		runInHarnessGoroutine(func() { rec.runCleanups() })
		if !rec.didFail() {
			t.Fatalf("non-writable project cleanup accepted a worktree change")
		}
		if joined := strings.Join(rec.failureMessages(), "\n"); !strings.Contains(joined, "README.md") {
			t.Errorf("cleanup report %q does not mention README.md", joined)
		}
	})
}
