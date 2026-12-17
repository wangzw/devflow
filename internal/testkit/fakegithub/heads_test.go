package fakegithub

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
)

// TestBranchHeadRead checks branch head responses for existing branches, slashed and escaped names, both lookup forms and the exact GitHub ref fields.
func TestBranchHeadRead(t *testing.T) {
	t.Parallel()

	const (
		mainSHA    = "1111111111111111111111111111111111111111"
		featureSHA = "2222222222222222222222222222222222222222"
	)
	headsCalled := 0
	s := New(t, nil)
	s.SetRepo("Acme/Repo", Repo{
		ID: 7,
		Heads: func() map[string]string {
			headsCalled++
			return map[string]string{
				"main":          mainSHA,
				"feature/login": featureSHA,
			}
		},
	})

	cases := []struct {
		name   string
		path   string
		branch string
		sha    string
	}{
		{name: "main", path: "/repos/acme/repo/git/ref/heads/main", branch: "main", sha: mainSHA},
		{name: "slashed", path: "/repos/Acme/Repo/git/ref/heads/feature/login", branch: "feature/login", sha: featureSHA},
		{name: "escaped slash", path: "/repos/acme/repo/git/ref/heads/feature%2Flogin", branch: "feature/login", sha: featureSHA},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := request(t, nil, http.MethodGet, s.URL()+tc.path, nil)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status = %d, want 200 (body %s)", resp.StatusCode, body)
			}
			if !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
				t.Errorf("Content-Type = %q, want JSON", resp.Header.Get("Content-Type"))
			}
			if resp.Header.Get("ETag") == "" {
				t.Error("branch ref response has no ETag")
			}
			var got map[string]any
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatalf("decode ref response: %v (body %s)", err, body)
			}
			if len(got) != 2 {
				t.Errorf("top-level fields = %v, want exactly ref and object", got)
			}
			if got["ref"] != "refs/heads/"+tc.branch {
				t.Errorf("ref = %v, want refs/heads/%s", got["ref"], tc.branch)
			}
			obj, ok := got["object"].(map[string]any)
			if !ok {
				t.Fatalf("object = %v, want JSON object", got["object"])
			}
			if len(obj) != 2 || obj["sha"] != tc.sha || obj["type"] != "commit" {
				t.Errorf("object = %v, want sha %s and type commit only", obj, tc.sha)
			}
		})
	}

	_, mainBody := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/git/ref/heads/main", nil)
	_, byIDBody := request(t, nil, http.MethodGet, s.URL()+"/repositories/7/git/ref/heads/main", nil)
	if !bytes.Equal(byIDBody, mainBody) {
		t.Errorf("branch ref by ID differs:\n%s\nvs\n%s", byIDBody, mainBody)
	}
	if headsCalled < 4 {
		t.Errorf("Heads called %d times for branch reads, want at least 4", headsCalled)
	}
}

// TestBranchHeadNotFound checks 404 responses for missing branches, branch name prefixes, empty heads and inaccessible repositories.
func TestBranchHeadNotFound(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/public", Repo{
		ID: 1,
		Heads: func() map[string]string {
			return map[string]string{"feature/login": "abc"}
		},
	})
	s.SetRepo("acme/no-branches", Repo{ID: 2})
	s.SetRepo("acme/secret", Repo{
		ID:      3,
		Private: true,
		Heads: func() map[string]string {
			return map[string]string{"main": "abc"}
		},
	})

	paths := []string{
		"/repos/acme/public/git/ref/heads/missing",
		"/repos/acme/public/git/ref/heads/feature",
		"/repos/acme/no-branches/git/ref/heads/main",
		"/repos/acme/missing/git/ref/heads/main",
		"/repos/acme/secret/git/ref/heads/main",
	}
	for _, path := range paths {
		resp, body := request(t, nil, http.MethodGet, s.URL()+path, nil)
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404 (body %s)", path, resp.StatusCode, body)
			continue
		}
		var got struct {
			Message string `json:"message"`
		}
		if err := json.Unmarshal(body, &got); err != nil || got.Message == "" {
			t.Errorf("%s: body %s is not a GitHub-style message", path, body)
		}
	}

	resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/secret/git/ref/heads/main", map[string]string{
		"Authorization": "Bearer test",
	})
	if resp.StatusCode != http.StatusOK {
		t.Errorf("private repo with credentials: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
}

// TestBranchHeadRenamed checks reading a branch after the repository is renamed and after the branch is renamed.
func TestBranchHeadRenamed(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	heads := map[string]string{"main": "abc"}
	headsCopy := func() map[string]string {
		mu.Lock()
		defer mu.Unlock()
		out := make(map[string]string, len(heads))
		for branch, sha := range heads {
			out[branch] = sha
		}
		return out
	}
	setHeads := func(next map[string]string) {
		mu.Lock()
		heads = next
		mu.Unlock()
	}

	s := New(t, nil)
	s.SetRepo("acme/old", Repo{ID: 9, Heads: headsCopy})
	s.Rename("acme/old", "acme/new")

	noFollow := noRedirectClient()
	resp, _ := request(t, noFollow, http.MethodGet, s.URL()+"/repos/acme/old/git/ref/heads/main", nil)
	if resp.StatusCode != http.StatusMovedPermanently {
		t.Fatalf("old repo name without redirects: status = %d, want 301", resp.StatusCode)
	}
	if loc, want := resp.Header.Get("Location"), s.URL()+"/repositories/9/git/ref/heads/main"; loc != want {
		t.Errorf("old repo name Location = %q, want %q", loc, want)
	}

	resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/old/git/ref/heads/main", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("old repo name following redirect: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	if !bytes.Contains(body, []byte(`"ref":"refs/heads/main"`)) {
		t.Errorf("old repo name body = %s, want main ref", body)
	}

	setHeads(map[string]string{"trunk": "def"})
	resp, _ = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/new/git/ref/heads/main", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("old branch name after branch rename: status = %d, want 404", resp.StatusCode)
	}
	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/new/git/ref/heads/trunk", nil)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(`"sha":"def"`)) {
		t.Errorf("new branch name: status = %d body = %s, want 200 with sha def", resp.StatusCode, body)
	}
}

// TestBranchHeadETagChanges checks that the ETag changes when Heads returns a different head and conditional requests follow it.
func TestBranchHeadETagChanges(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	sha := "sha-one"
	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{
		Heads: func() map[string]string {
			mu.Lock()
			defer mu.Unlock()
			return map[string]string{"main": sha}
		},
	})

	firstResp, firstBody := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/git/ref/heads/main", nil)
	if firstResp.StatusCode != http.StatusOK {
		t.Fatalf("first read: status = %d, want 200 (body %s)", firstResp.StatusCode, firstBody)
	}
	etag1 := firstResp.Header.Get("ETag")
	if etag1 == "" {
		t.Fatal("first read has no ETag")
	}

	notModified, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/git/ref/heads/main", map[string]string{"If-None-Match": etag1})
	if notModified.StatusCode != http.StatusNotModified || len(body) != 0 {
		t.Errorf("conditional read: status = %d body = %s, want 304 with no body", notModified.StatusCode, body)
	}

	mu.Lock()
	sha = "sha-two"
	mu.Unlock()

	changed, changedBody := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/git/ref/heads/main", map[string]string{"If-None-Match": etag1})
	if changed.StatusCode != http.StatusOK {
		t.Fatalf("read after head change: status = %d, want 200 (body %s)", changed.StatusCode, changedBody)
	}
	etag2 := changed.Header.Get("ETag")
	if etag2 == "" || etag2 == etag1 {
		t.Errorf("ETag after head change = %q, want a different non-empty value", etag2)
	}
	if !bytes.Contains(changedBody, []byte(`"sha":"sha-two"`)) {
		t.Errorf("body after head change = %s, want sha-two", changedBody)
	}
}

// TestBranchHeadEncodedName checks that a branch containing a percent-encoded character is read by its decoded name.
func TestBranchHeadEncodedName(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{
		Heads: func() map[string]string {
			return map[string]string{"release 1": "abc", "topic/with space": "def"}
		},
	})
	for _, branch := range []string{"release 1", "topic/with space"} {
		path := "/repos/acme/repo/git/ref/heads/" + strings.ReplaceAll(url.PathEscape(branch), "%2F", "/")
		resp, body := request(t, nil, http.MethodGet, s.URL()+path, nil)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s: status = %d, want 200 (body %s)", path, resp.StatusCode, body)
			continue
		}
		if !bytes.Contains(body, []byte(`"ref":"refs/heads/`+branch+`"`)) {
			t.Errorf("%s: body = %s, want ref refs/heads/%s", path, body, branch)
		}
	}
}
