package testkit

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/sandbox"
)

type bridgeRefResponse struct {
	Ref    string `json:"ref"`
	Object struct {
		SHA  string `json:"sha"`
		Type string `json:"type"`
	} `json:"object"`
}

type bridgeCompareResponse struct {
	Status       string `json:"status"`
	AheadBy      int    `json:"ahead_by"`
	BehindBy     int    `json:"behind_by"`
	TotalCommits int    `json:"total_commits"`
	BaseCommit   struct {
		SHA string `json:"sha"`
	} `json:"base_commit"`
	HeadCommit struct {
		SHA string `json:"sha"`
	} `json:"head_commit"`
}

func decodeBridgeJSON[T any](t *testing.T, body []byte) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode JSON %q: %v", body, err)
	}
	return out
}

func patchRefRequest(t *testing.T, baseURL, branch, sha string) (int, []byte) {
	t.Helper()
	return writableRequest(t, http.MethodPatch, baseURL+"/git/refs/heads/"+branch, `{"sha":"`+sha+`"}`)
}

// TestBridgeFakeGitHubRefsAndCompare checks ref updates, push restrictions, deletions and compare relations through the sandbox remote bridge.
func TestBridgeFakeGitHubRefsAndCompare(t *testing.T) {
	h := NewHarness(t, WithWritableProjects("acme/widget"))
	repo := h.Repo("acme/widget")
	details, ok := h.GitHub().RepoDetails("acme/widget")
	if !ok || !details.WriteEnabled || details.Remote != repo {
		t.Fatalf("RepoDetails(acme/widget) = %+v, ok=%v", details, ok)
	}
	if _, ok := details.Remote.(fakegithub.RemoteComparer); !ok {
		t.Fatalf("RepoDetails Remote %T does not implement RemoteComparer", details.Remote)
	}
	baseURL := h.GitHub().URL() + "/repos/acme/widget"
	clone := repo.Path()
	initial := repo.RemoteHeads()["main"]
	if initial == "" {
		t.Fatalf("initial remote main is empty")
	}

	if _, err := repo.Git(clone, "checkout", "-q", "-b", "feature"); err != nil {
		t.Fatalf("checkout feature: %v", err)
	}
	feature := repo.Commit(clone, map[string]string{"feature.txt": "feature\n"})
	repo.Push(clone, "feature")
	status, body := patchRefRequest(t, baseURL, "main", feature)
	if status != http.StatusOK {
		t.Fatalf("fast-forward PATCH status=%d body=%s", status, body)
	}
	updated := decodeBridgeJSON[bridgeRefResponse](t, body)
	if updated.Ref != "refs/heads/main" || updated.Object.SHA != feature || updated.Object.Type != "commit" {
		t.Errorf("fast-forward PATCH body = %+v, want refs/heads/main at %s", updated, feature)
	}
	if got, ok := repo.RemoteHead("main"); !ok || got != feature {
		t.Errorf("RemoteHead(main) = %q, %v, want %s, true", got, ok, feature)
	}

	localOnly := repo.Commit(clone, map[string]string{"local.txt": "local\n"})
	if repo.RemoteCommitExists(localOnly) {
		t.Fatalf("local-only commit already exists on the remote before PATCH")
	}
	status, body = patchRefRequest(t, baseURL, "main", localOnly)
	if status != http.StatusOK {
		t.Fatalf("local commit PATCH status=%d body=%s", status, body)
	}
	if got, ok := repo.RemoteHead("main"); !ok || got != localOnly {
		t.Errorf("RemoteHead(main) after local commit PATCH = %q, %v, want %s, true", got, ok, localOnly)
	}
	if !repo.RemoteCommitExists(localOnly) {
		t.Errorf("local-only commit missing from bare remote after PATCH")
	}

	if _, err := repo.Git(clone, "checkout", "-q", "-b", "divergent", initial); err != nil {
		t.Fatalf("checkout divergent: %v", err)
	}
	divergent := repo.Commit(clone, map[string]string{"divergent.txt": "divergent\n"})
	repo.Push(clone, "divergent")
	status, body = patchRefRequest(t, baseURL, "main", divergent)
	if status != http.StatusUnprocessableEntity || !strings.Contains(string(body), "Update is not a fast forward") {
		t.Errorf("non-fast-forward PATCH status=%d body=%s", status, body)
	}
	if got, ok := repo.RemoteHead("main"); !ok || got != localOnly {
		t.Errorf("RemoteHead(main) after rejected PATCH = %q, %v, want %s, true", got, ok, localOnly)
	}

	if _, err := repo.Git(clone, "checkout", "-q", "feature"); err != nil {
		t.Fatalf("checkout feature: %v", err)
	}
	next := repo.Commit(clone, map[string]string{"next.txt": "next\n"})
	h.GitHub().SetPushRestriction("acme/widget", "main", "protected-main")
	status, body = patchRefRequest(t, baseURL, "main", next)
	if status != http.StatusUnprocessableEntity || !strings.Contains(string(body), `"ProtectedBranch"`) || !strings.Contains(string(body), "protected-main") {
		t.Errorf("push restriction PATCH status=%d body=%s", status, body)
	}
	if got, ok := repo.RemoteHead("main"); !ok || got != localOnly {
		t.Errorf("RemoteHead(main) after restricted PATCH = %q, %v, want %s, true", got, ok, localOnly)
	}
	h.GitHub().SetPushRestriction("acme/widget", "main", "")
	repo.Push(clone, "feature")

	if _, err := repo.Git(clone, "checkout", "-q", "-b", "topic", initial); err != nil {
		t.Fatalf("checkout topic: %v", err)
	}
	topic := repo.Commit(clone, map[string]string{"topic.txt": "topic\n"})
	repo.Push(clone, "topic")

	if _, err := repo.Git(clone, "checkout", "-q", "-b", "train/main/1", localOnly); err != nil {
		t.Fatalf("checkout slash branch: %v", err)
	}
	slash := repo.Commit(clone, map[string]string{"slash.txt": "slash\n"})
	repo.Push(clone, "train/main/1")
	if got, ok := repo.RemoteHead("train/main/1"); !ok || got != slash {
		t.Errorf("RemoteHead(train/main/1) = %q, %v, want %s, true", got, ok, slash)
	}

	for _, tc := range []struct {
		query                     string
		status                    string
		ahead, behind, totalCount int
	}{
		{"main...main", "identical", 0, 0, 0},
		{"main...feature", "ahead", 1, 0, 1},
		{"feature...main", "behind", 0, 1, 0},
		{"main...topic", "diverged", 1, 1, 1},
	} {
		compareStatus, compareBody := writableRequest(t, http.MethodGet, baseURL+"/compare/"+tc.query, "")
		got := decodeBridgeJSON[bridgeCompareResponse](t, compareBody)
		if compareStatus != http.StatusOK || got.Status != tc.status || got.AheadBy != tc.ahead || got.BehindBy != tc.behind ||
			got.TotalCommits != tc.totalCount || got.BaseCommit.SHA == "" || got.HeadCommit.SHA == "" {
			t.Errorf("compare %s status=%d got=%+v body=%s", tc.query, compareStatus, got, compareBody)
		}
	}
	for _, query := range []string{
		"main...missing", "missing...main", "main..." + strings.Repeat("0", 40),
		"main~1...main", "main...feature~1", "main%5E%7Btree%7D...main",
	} {
		compareStatus, compareBody := writableRequest(t, http.MethodGet, baseURL+"/compare/"+query, "")
		if compareStatus != http.StatusNotFound {
			t.Errorf("compare %s status=%d body=%s, want 404", query, compareStatus, compareBody)
		}
	}
	for _, ref := range []string{"main~1", "main%5E%7Btree%7D", "feature~1", "refs%2Fheads%2Fmain~1"} {
		refStatus, refBody := writableRequest(t, http.MethodGet, baseURL+"/git/ref/heads/"+ref, "")
		if refStatus != http.StatusNotFound {
			t.Errorf("GET revision ref %s status=%d body=%s, want 404", ref, refStatus, refBody)
		}
	}

	status, body = writableRequest(t, http.MethodDelete, baseURL+"/git/refs/heads/feature", "")
	if status != http.StatusNoContent {
		t.Errorf("DELETE feature status=%d body=%s, want 204", status, body)
	}
	if got, ok := repo.RemoteHead("feature"); ok || got != "" {
		t.Errorf("RemoteHead(feature) after DELETE = %q, %v, want empty, false", got, ok)
	}
	status, body = writableRequest(t, http.MethodDelete, baseURL+"/git/refs/heads/feature", "")
	if status != http.StatusNotFound {
		t.Errorf("DELETE missing feature status=%d body=%s, want 404", status, body)
	}
	status, body = writableRequest(t, http.MethodDelete, baseURL+"/git/refs/heads/train%2Fmain%2F1", "")
	if status != http.StatusNoContent {
		t.Errorf("DELETE slash branch status=%d body=%s, want 204", status, body)
	}
	if got, ok := repo.RemoteHead("train/main/1"); ok || got != "" {
		t.Errorf("RemoteHead(train/main/1) after DELETE = %q, %v, want empty, false", got, ok)
	}
	heads := repo.RemoteHeads()
	if want := map[string]string{"main": localOnly, "topic": topic, "divergent": divergent}; !maps.Equal(heads, want) {
		t.Errorf("RemoteHeads = %v, want %v", heads, want)
	}

	for _, req := range h.GitHub().Requests() {
		if req.Method == http.MethodPatch && req.Path == "/repos/acme/widget/git/refs/heads/main" && req.Status == http.StatusOK {
			if !req.Modelled || req.Route != "/repos/acme/widget/git/refs/heads/{branch}" || len(req.Body) == 0 {
				t.Errorf("PATCH request record = %+v", req)
			}
			break
		}
	}
}

// TestBridgeFakeGitHubScriptedStateAndChecks checks pull and check state scripted through setters alongside bridge-backed ref updates.
func TestBridgeFakeGitHubScriptedStateAndChecks(t *testing.T) {
	h := NewHarness(t, WithWritableProjects("acme/widget"))
	repo := h.Repo("acme/widget")
	clone := repo.Path()
	baseURL := h.GitHub().URL() + "/repos/acme/widget"

	if _, err := repo.Git(clone, "checkout", "-q", "-b", "feature"); err != nil {
		t.Fatalf("checkout feature: %v", err)
	}
	feature := repo.Commit(clone, map[string]string{"feature.txt": "feature\n"})
	repo.Push(clone, "feature")

	for _, payload := range []string{
		`{"title":"revision head","head":"main~1","base":"main"}`,
		`{"title":"tree head","head":"feature^{tree}","base":"main"}`,
		`{"title":"revision base","head":"feature","base":"main~1"}`,
	} {
		badStatus, badBody := writableRequest(t, http.MethodPost, baseURL+"/pulls", payload)
		if badStatus != http.StatusUnprocessableEntity || !strings.Contains(string(badBody), "does not exist") {
			t.Errorf("POST pull with revision payload %s status=%d body=%s, want 422", payload, badStatus, badBody)
		}
	}
	status, body := writableRequest(t, http.MethodPost, baseURL+"/pulls", `{"title":"feature pull","body":"desc","head":"feature","base":"main"}`)
	if status != http.StatusCreated {
		t.Fatalf("POST pull status=%d body=%s", status, body)
	}
	created := decodeBridgeJSON[struct {
		Number int                              `json:"number"`
		State  string                           `json:"state"`
		Title  string                           `json:"title"`
		Head   struct{ Ref, SHA, Label string } `json:"head"`
		Base   struct{ Ref string }             `json:"base"`
	}](t, body)
	if created.State != "open" || created.Title != "feature pull" || created.Head.Ref != "feature" || created.Head.SHA != feature ||
		created.Head.Label != "acme:feature" || created.Base.Ref != "main" {
		t.Errorf("POST pull body = %s", body)
	}
	h.GitHub().SetPullRequest("acme/widget", fakegithub.PullRequest{
		Number: created.Number + 40, Title: "scripted pull", State: "open", Head: "feature", HeadSHA: feature, Base: "main",
	})
	status, body = writableRequest(t, http.MethodGet, baseURL+"/pulls?head=acme:feature&state=open", "")
	var pulls []struct {
		Number int    `json:"number"`
		Title  string `json:"title"`
	}
	if err := json.Unmarshal(body, &pulls); err != nil || status != http.StatusOK || len(pulls) != 2 {
		t.Fatalf("GET pulls status=%d body=%s err=%v", status, body, err)
	}
	if pulls[0].Title != "feature pull" && pulls[1].Title != "feature pull" {
		t.Errorf("GET pulls did not include bridge-created pull: %+v", pulls)
	}
	if pulls[0].Title != "scripted pull" && pulls[1].Title != "scripted pull" {
		t.Errorf("GET pulls did not include scripted pull: %+v", pulls)
	}
	status, body = writableRequest(t, http.MethodPatch, baseURL+"/pulls/"+strconv.Itoa(created.Number), `{"state":"closed"}`)
	if status != http.StatusOK || !strings.Contains(string(body), `"state":"closed"`) {
		t.Errorf("PATCH pull close status=%d body=%s", status, body)
	}

	h.GitHub().SetProtection("acme/widget", "main", fakegithub.RequiredCheck{Context: "unit"})
	h.GitHub().SetRuleset("acme/widget", "main", fakegithub.RequiredCheck{Context: "lint"})
	status, body = patchRefRequest(t, baseURL, "main", feature)
	if status != http.StatusUnprocessableEntity || !strings.Contains(string(body), "Required status checks must pass") {
		t.Errorf("unmet required checks status=%d body=%s", status, body)
	}
	h.GitHub().SetChecks("acme/widget", feature, fakegithub.CheckRun{ID: 7, Name: "unit", Status: "in_progress"})
	h.GitHub().SetCommitStatuses("acme/widget", feature, fakegithub.Status{Context: "lint", State: "success"})
	status, body = patchRefRequest(t, baseURL, "main", feature)
	if status != http.StatusUnprocessableEntity || !strings.Contains(string(body), `Required status check \"unit\" is queued.`) {
		t.Errorf("queued required check status=%d body=%s", status, body)
	}
	h.GitHub().CompleteCheck("acme/widget", feature, 7, "success")
	status, body = patchRefRequest(t, baseURL, "main", feature)
	if status != http.StatusOK {
		t.Fatalf("PATCH after completing check status=%d body=%s", status, body)
	}
	if got, ok := repo.RemoteHead("main"); !ok || got != feature {
		t.Errorf("RemoteHead(main) = %q, %v, want %s, true", got, ok, feature)
	}

	status, body = writableRequest(t, http.MethodGet, baseURL+"/commits/main/check-runs?filter=latest", "")
	checkRuns := decodeBridgeJSON[struct {
		TotalCount int `json:"total_count"`
		CheckRuns  []struct {
			Name       string  `json:"name"`
			Status     string  `json:"status"`
			Conclusion *string `json:"conclusion"`
		} `json:"check_runs"`
	}](t, body)
	if status != http.StatusOK || checkRuns.TotalCount != 1 || len(checkRuns.CheckRuns) != 1 ||
		checkRuns.CheckRuns[0].Name != "unit" || checkRuns.CheckRuns[0].Status != "completed" ||
		checkRuns.CheckRuns[0].Conclusion == nil || *checkRuns.CheckRuns[0].Conclusion != "success" {
		t.Errorf("GET check-runs status=%d body=%s", status, body)
	}
	status, body = writableRequest(t, http.MethodGet, baseURL+"/commits/main/status", "")
	combined := decodeBridgeJSON[struct {
		State      string `json:"state"`
		TotalCount int    `json:"total_count"`
		Statuses   []struct {
			Context string `json:"context"`
			State   string `json:"state"`
		} `json:"statuses"`
	}](t, body)
	if status != http.StatusOK || combined.State != "success" || combined.TotalCount != 1 || len(combined.Statuses) != 1 ||
		combined.Statuses[0].Context != "lint" || combined.Statuses[0].State != "success" {
		t.Errorf("GET combined status status=%d body=%s", status, body)
	}
}

// TestBridgeFakeGitHubReadOnlyDefault checks that a default read-only project still answers writes with 501 and reports them as unmodelled.
func TestBridgeFakeGitHubReadOnlyDefault(t *testing.T) {
	rec := newHarnessTB(t)
	var h *Harness
	runInHarnessGoroutine(func() {
		h = NewHarness(rec, WithWritableProjects("acme/widget"))
	})
	var plain *SandboxRepo
	runInHarnessGoroutine(func() {
		plain = h.Repo("acme/plain")
		_ = h.Repo("acme/widget")
	})
	if h.GitHub().WritesEnabled("acme/plain") {
		t.Fatalf("read-only project reports writes enabled")
	}
	baseURL := h.GitHub().URL() + "/repos/acme/plain"
	initial := plain.RemoteHeads()["main"]
	status, body := writableRequest(t, http.MethodGet, baseURL+"/git/ref/heads/main", "")
	if status != http.StatusOK || !strings.Contains(string(body), initial) {
		t.Errorf("GET ref on read-only project status=%d body=%s", status, body)
	}

	for _, tc := range []struct {
		method, path, reqBody string
	}{
		{http.MethodPatch, "/git/refs/heads/main", `{"sha":"` + initial + `"}`},
		{http.MethodDelete, "/git/refs/heads/main", ""},
		{http.MethodPost, "/pulls", `{"title":"pull","head":"main","base":"main"}`},
	} {
		writeStatus, writeBody := writableRequest(t, tc.method, baseURL+tc.path, tc.reqBody)
		if writeStatus != http.StatusNotImplemented || !strings.Contains(string(writeBody), "Not Implemented") {
			t.Errorf("%s %s status=%d body=%s, want 501", tc.method, tc.path, writeStatus, writeBody)
		}
	}
	for _, req := range h.GitHub().Requests() {
		if req.Method != http.MethodGet && (req.Path == "/repos/acme/plain/git/refs/heads/main" || req.Path == "/repos/acme/plain/pulls") {
			if req.Modelled || req.Route != "" || req.Status != http.StatusNotImplemented {
				t.Errorf("unmodelled request record = %+v", req)
			}
		}
	}
	if rec.didFail() {
		t.Fatalf("unexpected failure before cleanup: %v", rec.failureMessages())
	}
	runInHarnessGoroutine(func() { rec.runCleanups() })
	if !rec.didFail() {
		t.Fatalf("cleanup did not report unmodelled writes")
	}
	joined := strings.Join(rec.failureMessages(), "\n")
	for _, want := range []string{
		"PATCH /repos/acme/plain/git/refs/heads/main",
		"DELETE /repos/acme/plain/git/refs/heads/main",
		"POST /repos/acme/plain/pulls",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("cleanup report %q does not contain %q", joined, want)
		}
	}
}

// TestBridgeFakeGitHubWritableCleanup checks that bridge updates and expected fetches pass writable cleanup while forbidden clone changes fail.
func TestBridgeFakeGitHubWritableCleanup(t *testing.T) {
	t.Run("bridge update and service fetch pass", func(t *testing.T) {
		rec := newHarnessTB(t)
		var h *Harness
		runInHarnessGoroutine(func() {
			h = NewHarness(rec, WithWritableProjects("acme/widget"))
		})
		var repo *SandboxRepo
		runInHarnessGoroutine(func() { repo = h.Repo("acme/widget") })
		clone := repo.Path()
		var serviceClone string
		runInHarnessGoroutine(func() { serviceClone = repo.Clone("service") })
		var segment string
		runInHarnessGoroutine(func() {
			if _, err := repo.Git(clone, "checkout", "-q", "-b", "segment"); err != nil {
				rec.Fatalf("checkout segment: %v", err)
				return
			}
			segment = repo.Commit(clone, map[string]string{"segment.txt": "segment\n"})
			repo.Push(clone, "segment")
		})
		if rec.didFail() {
			t.Fatalf("setup failed: %v", rec.failureMessages())
		}
		status, body := patchRefRequest(t, h.GitHub().URL()+"/repos/acme/widget", "main", segment)
		if status != http.StatusOK {
			t.Fatalf("PATCH main status=%d body=%s", status, body)
		}
		writableRawGit(t, serviceClone, "fetch", "-q", "--no-tags", "--no-write-fetch-head",
			"origin", "+refs/heads/*:refs/remotes/origin/*")
		runInHarnessGoroutine(func() { rec.runCleanups() })
		if rec.didFail() {
			t.Fatalf("writable cleanup failed after bridge update: %v", rec.failureMessages())
		}
	})

	t.Run("forbidden clone change fails", func(t *testing.T) {
		rec := newHarnessTB(t)
		var h *Harness
		runInHarnessGoroutine(func() {
			h = NewHarness(rec, WithWritableProjects("acme/widget"))
		})
		var repo *SandboxRepo
		runInHarnessGoroutine(func() { repo = h.Repo("acme/widget") })
		clone := repo.Path()
		var segment string
		runInHarnessGoroutine(func() {
			if _, err := repo.Git(clone, "checkout", "-q", "-b", "segment"); err != nil {
				rec.Fatalf("checkout segment: %v", err)
				return
			}
			segment = repo.Commit(clone, map[string]string{"segment.txt": "segment\n"})
			repo.Push(clone, "segment")
		})
		if rec.didFail() {
			t.Fatalf("setup failed: %v", rec.failureMessages())
		}
		status, body := patchRefRequest(t, h.GitHub().URL()+"/repos/acme/widget", "main", segment)
		if status != http.StatusOK {
			t.Fatalf("PATCH main status=%d body=%s", status, body)
		}
		if err := os.WriteFile(filepath.Join(clone, "README.md"), []byte("changed\n"), 0o600); err != nil {
			t.Fatalf("modify clone file: %v", err)
		}
		runInHarnessGoroutine(func() { rec.runCleanups() })
		if !rec.didFail() {
			t.Fatalf("writable cleanup accepted a worktree change after bridge update")
		}
		if joined := strings.Join(rec.failureMessages(), "\n"); !strings.Contains(joined, "README.md") {
			t.Errorf("cleanup report %q does not mention README.md", joined)
		}
	})
}

// TestBridgeFakeGitHubBrokenRemote checks that bridge failures while the remote is broken map to 500 without changing remote state.
func TestBridgeFakeGitHubBrokenRemote(t *testing.T) {
	rec := newHarnessTB(t)
	var h *Harness
	runInHarnessGoroutine(func() {
		h = NewHarness(rec, WithWritableProjects("acme/widget"))
	})
	var repo *SandboxRepo
	runInHarnessGoroutine(func() { repo = h.Repo("acme/widget") })
	baseURL := h.GitHub().URL() + "/repos/acme/widget"
	initial := repo.RemoteHeads()["main"]
	runInHarnessGoroutine(func() { repo.Break() })

	status, body := patchRefRequest(t, baseURL, "main", initial)
	if status != http.StatusInternalServerError || !strings.Contains(string(body), "unavailable") {
		t.Errorf("broken remote PATCH status=%d body=%s", status, body)
	}
	status, body = writableRequest(t, http.MethodDelete, baseURL+"/git/refs/heads/main", "")
	if status != http.StatusInternalServerError || !strings.Contains(string(body), "unavailable") {
		t.Errorf("broken remote DELETE status=%d body=%s", status, body)
	}
	status, body = writableRequest(t, http.MethodGet, baseURL+"/compare/main...main", "")
	if status != http.StatusInternalServerError || !strings.Contains(string(body), "unavailable") {
		t.Errorf("broken remote compare status=%d body=%s", status, body)
	}

	runInHarnessGoroutine(func() { repo.Break() })
	if got, ok := repo.RemoteHead("main"); !ok || got != initial {
		t.Errorf("RemoteHead(main) after restore = %q, %v, want %s, true", got, ok, initial)
	}
	if rec.didFail() {
		t.Fatalf("unexpected failure before cleanup: %v", rec.failureMessages())
	}
	runInHarnessGoroutine(func() { rec.runCleanups() })
	if !rec.didFail() {
		t.Fatalf("cleanup did not report bridge failures")
	}
	joined := strings.Join(rec.failureMessages(), "\n")
	for _, want := range []string{"PATCH ref refs/heads/main", "DELETE ref refs/heads/main", "compare main...main"} {
		if !strings.Contains(joined, want) {
			t.Errorf("cleanup report %q does not contain %q", joined, want)
		}
	}
}

// TestBridgeFakeGitHubStructuralAdapters checks that the sandbox repository and RefUpdateError satisfy the fakegithub bridge interfaces.
func TestBridgeFakeGitHubStructuralAdapters(t *testing.T) {
	h := NewHarness(t, WithWritableProjects("acme/widget"))
	repo := h.Repo("acme/widget")
	details, ok := h.GitHub().RepoDetails("acme/widget")
	if !ok || !details.WriteEnabled {
		t.Fatalf("RepoDetails(acme/widget) = %+v, ok=%v", details, ok)
	}
	bridge := details.Remote
	if bridge == nil || bridge != repo {
		t.Fatalf("RepoDetails Remote = %T, want sandbox repo", details.Remote)
	}
	comparer, ok := details.Remote.(fakegithub.RemoteComparer)
	if !ok || comparer != repo {
		t.Fatalf("RepoDetails Remote %T does not implement RemoteComparer as sandbox repo", details.Remote)
	}
	if relation, found, err := comparer.CompareRemoteCommits("main", "main"); err != nil || !found || relation != "identical" {
		t.Errorf("CompareRemoteCommits(main, main) = %q, %v, %v, want identical, true, nil", relation, found, err)
	}
	clone := repo.Path()
	initial := repo.RemoteHeads()["main"]
	if _, err := repo.Git(clone, "checkout", "-q", "-b", "feature"); err != nil {
		t.Fatalf("checkout feature: %v", err)
	}
	feature := repo.Commit(clone, map[string]string{"feature.txt": "feature\n"})
	repo.Push(clone, "feature")
	if err := bridge.UpdateRemoteRef("main", feature); err != nil {
		t.Fatalf("UpdateRemoteRef main: %v", err)
	}

	var failure fakegithub.RefUpdateFailure
	if err := bridge.UpdateRemoteRef("main", initial); !errors.As(err, &failure) || !failure.IsNotFastForward() || failure.IsRefNotFound() {
		t.Errorf("non-fast-forward UpdateRemoteRef error = %v", err)
	}
	failure = nil
	if err := bridge.UpdateRemoteRef("missing", feature); !errors.As(err, &failure) || !failure.IsRefNotFound() || failure.IsNotFastForward() {
		t.Errorf("missing branch UpdateRemoteRef error = %v", err)
	}
	failure = nil
	if err := bridge.DeleteRemoteRef("missing"); !errors.As(err, &failure) || !failure.IsRefNotFound() || failure.IsNotFastForward() {
		t.Errorf("missing branch DeleteRemoteRef error = %v", err)
	}
}

// TestBridgeFakeGitHubFixtureRoundTrip checks a deterministic sandbox fixture through the fake GitHub ref, compare and delete endpoints.
func TestBridgeFakeGitHubFixtureRoundTrip(t *testing.T) {
	repo := sandbox.LoadRepoFixture(t, "divergent")
	initial := repo.RemoteHeads()
	mainHead := initial["main"]
	featureHead := initial["feature"]
	if mainHead == "" || featureHead == "" {
		t.Fatalf("fixture heads = %v", initial)
	}
	gh := fakegithub.New(t, nil)
	gh.SetRepo("acme/fixture", fakegithub.Repo{ID: 1, WriteEnabled: true, Remote: repo})
	details, ok := gh.RepoDetails("acme/fixture")
	if !ok || !details.WriteEnabled || details.Remote != repo {
		t.Fatalf("RepoDetails(acme/fixture) = %+v, ok=%v", details, ok)
	}
	if _, ok := details.Remote.(fakegithub.RemoteComparer); !ok {
		t.Fatalf("RepoDetails Remote %T does not implement RemoteComparer", details.Remote)
	}
	baseURL := gh.URL() + "/repos/acme/fixture"

	for _, tc := range []struct{ branch, want string }{{"main", mainHead}, {"feature", featureHead}} {
		status, body := writableRequest(t, http.MethodGet, baseURL+"/git/ref/heads/"+tc.branch, "")
		ref := decodeBridgeJSON[bridgeRefResponse](t, body)
		if status != http.StatusOK || ref.Ref != "refs/heads/"+tc.branch || ref.Object.SHA != tc.want {
			t.Errorf("GET ref %s status=%d ref=%+v body=%s", tc.branch, status, ref, body)
		}
	}
	status, body := writableRequest(t, http.MethodGet, baseURL+"/compare/main...feature", "")
	diverged := decodeBridgeJSON[bridgeCompareResponse](t, body)
	if status != http.StatusOK || diverged.Status != "diverged" {
		t.Errorf("compare main...feature status=%d body=%s", status, body)
	}
	status, body = patchRefRequest(t, baseURL, "main", featureHead)
	if status != http.StatusUnprocessableEntity || !strings.Contains(string(body), "Update is not a fast forward") {
		t.Errorf("diverged PATCH status=%d body=%s", status, body)
	}
	if got, ok := repo.RemoteHead("main"); !ok || got != mainHead {
		t.Errorf("RemoteHead(main) after rejected PATCH = %q, %v, want %s, true", got, ok, mainHead)
	}

	clone := repo.Path()
	if _, err := repo.Git(clone, "checkout", "-q", "-b", "segment"); err != nil {
		t.Fatalf("checkout segment: %v", err)
	}
	segment := repo.Commit(clone, map[string]string{"segment.txt": "segment\n"})
	repo.Push(clone, "segment")
	status, body = patchRefRequest(t, baseURL, "main", segment)
	if status != http.StatusOK {
		t.Fatalf("segment PATCH status=%d body=%s", status, body)
	}
	if got, ok := repo.RemoteHead("main"); !ok || got != segment {
		t.Errorf("RemoteHead(main) after segment PATCH = %q, %v, want %s, true", got, ok, segment)
	}
	status, body = writableRequest(t, http.MethodGet, baseURL+"/compare/main...segment", "")
	identical := decodeBridgeJSON[bridgeCompareResponse](t, body)
	if status != http.StatusOK || identical.Status != "identical" {
		t.Errorf("compare main...segment status=%d body=%s", status, body)
	}
	status, body = writableRequest(t, http.MethodGet, baseURL+"/compare/"+mainHead+"...main", "")
	ahead := decodeBridgeJSON[bridgeCompareResponse](t, body)
	if status != http.StatusOK || ahead.Status != "ahead" || ahead.AheadBy != 1 || ahead.BehindBy != 0 {
		t.Errorf("compare %s...main status=%d body=%s", mainHead, status, body)
	}
	status, body = writableRequest(t, http.MethodDelete, baseURL+"/git/refs/heads/segment", "")
	if status != http.StatusNoContent {
		t.Errorf("DELETE segment status=%d body=%s, want 204", status, body)
	}
	status, body = writableRequest(t, http.MethodGet, baseURL+"/git/ref/heads/segment", "")
	if status != http.StatusNotFound {
		t.Errorf("GET deleted ref status=%d body=%s, want 404", status, body)
	}
	status, body = writableRequest(t, http.MethodDelete, baseURL+"/git/refs/heads/segment", "")
	if status != http.StatusNotFound {
		t.Errorf("DELETE missing segment status=%d body=%s, want 404", status, body)
	}
	if got, ok := repo.RemoteHead("segment"); ok || got != "" {
		t.Errorf("RemoteHead(segment) after DELETE = %q, %v, want empty, false", got, ok)
	}
}
