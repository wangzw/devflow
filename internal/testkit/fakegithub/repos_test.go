package fakegithub

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// TestRepoInfo checks repository info fields, casing, URLs, ID lookup and that Heads is not called.
func TestRepoInfo(t *testing.T) {
	t.Parallel()

	headsCalled := 0
	s := New(t, nil)
	s.SetRepo("Owner/Repo", Repo{
		ID:            42,
		DefaultBranch: "develop",
		Private:       false,
		Heads: func() map[string]string {
			headsCalled++
			return map[string]string{"main": "abc"}
		},
	})

	resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/owner/repo", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		t.Errorf("Content-Type = %q, want JSON", resp.Header.Get("Content-Type"))
	}
	if resp.Header.Get("ETag") == "" {
		t.Error("repo response has no ETag")
	}

	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("decode repo response: %v (body %s)", err, body)
	}
	wantKeys := []string{
		"id", "name", "full_name", "owner", "private",
		"default_branch", "html_url", "clone_url", "ssh_url",
	}
	if len(got) != len(wantKeys) {
		t.Errorf("top-level fields = %v, want exactly %v", got, wantKeys)
	}
	for _, key := range wantKeys {
		if _, ok := got[key]; !ok {
			t.Errorf("missing field %q", key)
		}
	}
	if got["id"] != float64(42) {
		t.Errorf("id = %v, want 42", got["id"])
	}
	if got["name"] != "Repo" || got["full_name"] != "Owner/Repo" {
		t.Errorf("name/full_name = %v/%v, want Repo/Owner/Repo", got["name"], got["full_name"])
	}
	if got["private"] != false || got["default_branch"] != "develop" {
		t.Errorf("private/default_branch = %v/%v", got["private"], got["default_branch"])
	}
	owner, ok := got["owner"].(map[string]any)
	if !ok || len(owner) != 1 || owner["login"] != "Owner" {
		t.Errorf("owner = %v, want only login Owner", got["owner"])
	}
	wantURLs := map[string]string{
		"html_url":  "https://github.com/Owner/Repo",
		"clone_url": "https://github.com/Owner/Repo.git",
		"ssh_url":   "git@github.com:Owner/Repo.git",
	}
	for key, want := range wantURLs {
		if got[key] != want {
			t.Errorf("%s = %v, want %s", key, got[key], want)
		}
	}

	respByID, bodyByID := request(t, nil, http.MethodGet, s.URL()+"/repositories/42", nil)
	if respByID.StatusCode != http.StatusOK {
		t.Fatalf("status by id = %d, want 200", respByID.StatusCode)
	}
	if !bytes.Equal(bodyByID, body) {
		t.Errorf("repository response by id differs:\n%s\nvs\n%s", bodyByID, body)
	}

	base, err := url.Parse(s.URL())
	if err != nil {
		t.Fatalf("parse server URL: %v", err)
	}
	if base.Hostname() != "127.0.0.1" || base.Port() == "" || base.Scheme != "http" {
		t.Errorf("server URL = %q, want http://127.0.0.1:<port>", s.URL())
	}
	if strings.HasSuffix(s.URL(), "/") {
		t.Errorf("server URL %q has a trailing slash", s.URL())
	}
	if headsCalled != 0 {
		t.Errorf("Heads called %d times while reading repository info", headsCalled)
	}
}

// TestRepoNotFoundAndPrivate checks 404 responses for missing and private repositories and credential hiding.
func TestRepoNotFoundAndPrivate(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/public", Repo{ID: 1})
	s.SetRepo("acme/secret", Repo{ID: 2, Private: true})

	resp, _ := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/public", nil)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("public repo without credentials: status %d, want 200", resp.StatusCode)
	}

	for _, path := range []string{"/repos/acme/missing", "/repositories/999"} {
		notFoundResp, body := request(t, nil, http.MethodGet, s.URL()+path, nil)
		if notFoundResp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404", path, notFoundResp.StatusCode)
		}
		var got struct {
			Message string `json:"message"`
		}
		if err := json.Unmarshal(body, &got); err != nil || got.Message == "" {
			t.Errorf("%s: body %s is not a GitHub-style message", path, body)
		}
	}

	resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/secret", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("private repo without credentials: status %d, want 404", resp.StatusCode)
	}
	var got struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &got); err != nil || got.Message == "" {
		t.Errorf("private repo 404 body %s is not a GitHub-style message", body)
	}

	token := "secret-token-value"
	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/secret", map[string]string{
		"Authorization": "Bearer " + token,
	})
	if resp.StatusCode != http.StatusOK {
		t.Errorf("private repo with credentials: status %d, want 200 (body %s)", resp.StatusCode, body)
	}
	if !bytes.Contains(body, []byte(`"id":2`)) {
		t.Errorf("private repo response body = %s, want repository 2", body)
	}
	if dump := fmt.Sprintf("%+v", s.Requests()); strings.Contains(dump, token) {
		t.Errorf("credential appears in recorded requests: %s", dump)
	}

	reqs := s.Requests()
	if len(reqs) == 0 {
		t.Fatal("no requests recorded")
	}
	for _, req := range reqs {
		if !req.Modelled {
			t.Errorf("registered read recorded as unmodelled: %+v", req)
		}
		if req.Status == 0 {
			t.Errorf("completed request has status 0: %+v", req)
		}
	}
}

// TestRenamedPrivateRepoNeedsCredentials checks that an old name of a private repository answers 404 without credentials.
func TestRenamedPrivateRepoNeedsCredentials(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/old", Repo{ID: 9, Private: true})
	s.Rename("acme/old", "acme/new")
	noFollow := noRedirectClient()

	resp, body := request(t, noFollow, http.MethodGet, s.URL()+"/repos/acme/old", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("old private name without credentials: status = %d, want 404 (body %s)", resp.StatusCode, body)
	}
	var got struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &got); err != nil || got.Message == "" {
		t.Errorf("old private name 404 body = %s, want GitHub-style message", body)
	}

	resp, _ = request(t, noFollow, http.MethodGet, s.URL()+"/repos/acme/old", map[string]string{
		"Authorization": "Bearer test",
	})
	if resp.StatusCode != http.StatusMovedPermanently {
		t.Errorf("old private name with credentials: status = %d, want 301", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); loc != s.URL()+"/repositories/9" {
		t.Errorf("old private name Location = %q, want %q", loc, s.URL()+"/repositories/9")
	}
}
