package fakegithub

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

type refTestUpdate struct {
	ref string
	sha string
}

type refTestBridge struct {
	mu         sync.Mutex
	heads      map[string]string
	compare    map[string]string
	compareErr error
	updateErr  error
	deleteErr  error
	updates    []refTestUpdate
	deletes    []string
}

func newRefTestBridge(heads map[string]string) *refTestBridge {
	return &refTestBridge{heads: heads, compare: map[string]string{}}
}

func (b *refTestBridge) RemoteHead(ref string) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	sha, ok := b.heads[ref]
	return sha, ok
}

func (b *refTestBridge) UpdateRemoteRef(ref, sha string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.updates = append(b.updates, refTestUpdate{ref: ref, sha: sha})
	if b.updateErr != nil {
		return b.updateErr
	}
	if b.heads == nil {
		b.heads = map[string]string{}
	}
	b.heads[ref] = sha
	return nil
}

func (b *refTestBridge) DeleteRemoteRef(ref string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.deletes = append(b.deletes, ref)
	if b.deleteErr != nil {
		return b.deleteErr
	}
	if _, ok := b.heads[ref]; !ok {
		return testRefUpdateFailure{refNotFound: true}
	}
	delete(b.heads, ref)
	return nil
}

func (b *refTestBridge) CompareRemoteCommits(base, head string) (string, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.compareErr != nil {
		return "", false, b.compareErr
	}
	relation, ok := b.compare[base+"..."+head]
	if !ok {
		return "", false, nil
	}
	return relation, true, nil
}

func (b *refTestBridge) head(ref string) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	sha, ok := b.heads[ref]
	return sha, ok
}

func (b *refTestBridge) updateSnapshot() []refTestUpdate {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]refTestUpdate(nil), b.updates...)
}

func (b *refTestBridge) deleteSnapshot() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.deletes...)
}

func (b *refTestBridge) setField(change func(*refTestBridge)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	change(b)
}

type refTestErrorBody struct {
	Message string `json:"message"`
	Errors  []struct {
		Resource string `json:"resource"`
		Code     string `json:"code"`
		Field    string `json:"field"`
		Message  string `json:"message"`
	} `json:"errors"`
}

func decodeRefTestJSON(t *testing.T, body []byte, out any) {
	t.Helper()
	if err := json.Unmarshal(body, out); err != nil {
		t.Fatalf("decode JSON %q: %v", body, err)
	}
}

func decodeRefTestError(t *testing.T, body []byte) refTestErrorBody {
	t.Helper()
	var out refTestErrorBody
	decodeRefTestJSON(t, body, &out)
	if out.Message == "" {
		t.Fatalf("error body %s has empty message", body)
	}
	return out
}

func requireRefTestError(t *testing.T, body []byte, resource, code string) refTestErrorBody {
	t.Helper()
	out := decodeRefTestError(t, body)
	for _, item := range out.Errors {
		if item.Resource == resource && item.Code == code {
			return out
		}
	}
	t.Fatalf("error body %s lacks resource=%q code=%q", body, resource, code)
	return out
}

type refTestRef struct {
	Ref    string `json:"ref"`
	Object struct {
		SHA  string `json:"sha"`
		Type string `json:"type"`
	} `json:"object"`
}

func TestWritableRefGetFromRemoteAndHeads(t *testing.T) {
	t.Parallel()

	bridge := newRefTestBridge(map[string]string{
		"main":          "main-sha",
		"feature/login": "feature-sha",
	})
	headsCalled := 0
	s := New(t, nil)
	s.SetRepo("Acme/Repo", Repo{
		ID:     7,
		Remote: bridge,
		Heads: func() map[string]string {
			headsCalled++
			return map[string]string{"main": "heads-sha"}
		},
	})
	s.SetRepo("acme/fallback", Repo{
		ID: 8,
		Heads: func() map[string]string {
			return map[string]string{"main": "fallback-sha"}
		},
	})

	cases := []struct {
		name   string
		path   string
		branch string
		sha    string
	}{
		{name: "remote main", path: "/repos/acme/repo/git/ref/heads/main", branch: "main", sha: "main-sha"},
		{name: "remote slash", path: "/repos/acme/repo/git/ref/heads/feature/login", branch: "feature/login", sha: "feature-sha"},
		{name: "remote encoded slash", path: "/repos/acme/repo/git/ref/heads/feature%2Flogin", branch: "feature/login", sha: "feature-sha"},
		{name: "remote by id", path: "/repositories/7/git/ref/heads/main", branch: "main", sha: "main-sha"},
		{name: "heads fallback", path: "/repos/acme/fallback/git/ref/heads/main", branch: "main", sha: "fallback-sha"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := request(t, nil, http.MethodGet, s.URL()+tc.path, nil)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status = %d, want 200 (body %s)", resp.StatusCode, body)
			}
			var got refTestRef
			decodeRefTestJSON(t, body, &got)
			if got.Ref != "refs/heads/"+tc.branch || got.Object.SHA != tc.sha || got.Object.Type != "commit" {
				t.Errorf("ref = %+v, want refs/heads/%s at %s", got, tc.branch, tc.sha)
			}
			if resp.Header.Get("ETag") == "" {
				t.Error("response has no ETag")
			}
		})
	}

	resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/git/ref/heads/missing", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing remote ref status = %d, want 404 (body %s)", resp.StatusCode, body)
	}
	decodeRefTestError(t, body)
	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/fallback/git/ref/heads/missing", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing fallback ref status = %d, want 404 (body %s)", resp.StatusCode, body)
	}
	decodeRefTestError(t, body)

	if headsCalled != 0 {
		t.Errorf("Heads called %d times for remote-backed repo, want 0", headsCalled)
	}
	reqs := s.Requests()
	if len(reqs) < 3 {
		t.Fatalf("recorded %d requests, want at least 3", len(reqs))
	}
	for i, req := range reqs[:3] {
		if req.Method != http.MethodGet || !req.Modelled || req.Status != http.StatusOK ||
			req.Route != "/repos/Acme/Repo/git/ref/heads/{ref}" {
			t.Errorf("request %d = %+v, want modelled GET ref route", i, req)
		}
	}
}

func TestWritableRefUpdateLifecycle(t *testing.T) {
	t.Parallel()

	t0 := time.Date(2026, 10, 20, 8, 9, 10, 0, time.UTC)
	clk := newTestClock(t0)
	bridge := newRefTestBridge(map[string]string{
		"main":         "base-sha",
		"train/main/x": "slash-base",
	})
	s := New(t, clk.Now)
	s.SetRepo("Acme/Repo", Repo{ID: 7, WriteEnabled: true, Remote: bridge})

	mainBody := []byte(`{"sha":"next-sha","force":false}`)
	resp, body := doBodyRequest(t, nil, http.MethodPatch, s.URL()+"/repos/acme/repo/git/refs/heads/main", mainBody, map[string]string{
		"Authorization": "Bearer secret-token",
		"Content-Type":  "application/json",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH main status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	var got refTestRef
	decodeRefTestJSON(t, body, &got)
	if got.Ref != "refs/heads/main" || got.Object.SHA != "next-sha" || got.Object.Type != "commit" {
		t.Errorf("PATCH main body = %+v, want refs/heads/main at next-sha", got)
	}
	if head, ok := bridge.head("main"); !ok || head != "next-sha" {
		t.Errorf("remote main = %q,%v, want next-sha", head, ok)
	}

	slashBody := []byte(`{"sha":"slash-next","force":false}`)
	resp, body = doBodyRequest(t, nil, http.MethodPatch, s.URL()+"/repos/acme/repo/git/refs/heads/train/main/x", slashBody, map[string]string{
		"Content-Type": "application/json",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH slash status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	got = refTestRef{}
	decodeRefTestJSON(t, body, &got)
	if got.Ref != "refs/heads/train/main/x" || got.Object.SHA != "slash-next" {
		t.Errorf("PATCH slash body = %+v, want refs/heads/train/main/x at slash-next", got)
	}
	if head, ok := bridge.head("train/main/x"); !ok || head != "slash-next" {
		t.Errorf("remote slash = %q,%v, want slash-next", head, ok)
	}

	resp, body = doBodyRequest(t, nil, http.MethodPatch, s.URL()+"/repos/acme/repo/git/refs/heads/train%2Fmain%2Fx", []byte(`{"sha":"slash-encoded","force":false}`), map[string]string{
		"Content-Type": "application/json",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH encoded slash status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	if head, ok := bridge.head("train/main/x"); !ok || head != "slash-encoded" {
		t.Errorf("remote slash after encoded PATCH = %q,%v, want slash-encoded", head, ok)
	}

	updates := bridge.updateSnapshot()
	if len(updates) != 3 {
		t.Fatalf("remote updates = %+v, want 3", updates)
	}
	if updates[0] != (refTestUpdate{ref: "main", sha: "next-sha"}) {
		t.Errorf("first update = %+v", updates[0])
	}

	reqs := s.Requests()
	if len(reqs) != 3 {
		t.Fatalf("recorded %d requests, want 3", len(reqs))
	}
	first := reqs[0]
	if first.Method != http.MethodPatch || first.Path != "/repos/acme/repo/git/refs/heads/main" ||
		first.Status != http.StatusOK || !first.Modelled ||
		first.Route != "/repos/Acme/Repo/git/refs/heads/{branch}" ||
		!bytes.Equal(first.Body, mainBody) || first.Seq != 1 || !first.At.Equal(t0) {
		t.Errorf("PATCH main record = %+v, want canonical route and body", first)
	}
	if first.Header.Get("Authorization") != "" ||
		strings.Contains(strings.Join([]string{first.Header.Get("Authorization")}, ""), "secret-token") {
		t.Errorf("PATCH main recorded credentials: %v", first.Header)
	}
	if got := reqs[1]; got.Route != "/repos/Acme/Repo/git/refs/heads/{branch}" || got.Status != http.StatusOK ||
		!bytes.Equal(got.Body, slashBody) {
		t.Errorf("PATCH slash record = %+v", got)
	}
	if got := reqs[2]; got.Route != "/repos/Acme/Repo/git/refs/heads/{branch}" || got.Status != http.StatusOK {
		t.Errorf("PATCH encoded slash record = %+v", got)
	}
}

func TestWritableRefUpdateRejections(t *testing.T) {
	t.Parallel()

	bridge := newRefTestBridge(map[string]string{"main": "base-sha", "other": "other-sha"})
	s := New(t, nil)
	s.SetRepo("Acme/Repo", Repo{ID: 1, WriteEnabled: true, Remote: bridge})
	s.SetRepo("acme/no-remote", Repo{ID: 2, WriteEnabled: true})
	patchPath := s.URL() + "/repos/acme/repo/git/refs/heads/main"
	headers := map[string]string{"Content-Type": "application/json"}

	cases := []struct {
		name       string
		body       string
		wantStatus int
		wantError  string
	}{
		{name: "force", body: `{"sha":"next","force":true}`, wantStatus: http.StatusUnprocessableEntity, wantError: "Force updates are not allowed"},
		{name: "invalid json", body: `{`, wantStatus: http.StatusUnprocessableEntity, wantError: "Validation Failed"},
		{name: "blank sha", body: `{"sha":"   ","force":false}`, wantStatus: http.StatusUnprocessableEntity, wantError: "Validation Failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := doBodyRequest(t, nil, http.MethodPatch, patchPath, []byte(tc.body), headers)
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body %s)", resp.StatusCode, tc.wantStatus, body)
			}
			errBody := decodeRefTestError(t, body)
			if !strings.Contains(errBody.Message, tc.wantError) && !strings.Contains(string(body), tc.wantError) {
				t.Errorf("error body %s does not mention %q", body, tc.wantError)
			}
		})
	}
	if updates := bridge.updateSnapshot(); len(updates) != 0 {
		t.Fatalf("rejected updates reached remote: %+v", updates)
	}
	if head, ok := bridge.head("main"); !ok || head != "base-sha" {
		t.Errorf("remote main changed to %q,%v, want base-sha", head, ok)
	}

	resp, body := doBodyRequest(t, nil, http.MethodPatch, s.URL()+"/repos/acme/no-remote/git/refs/heads/main", []byte(`{"sha":"next","force":false}`), headers)
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("PATCH without remote status = %d, want 500 (body %s)", resp.StatusCode, body)
	}
	if errBody := decodeRefTestError(t, body); !strings.Contains(errBody.Message, "remote repository is not configured") {
		t.Errorf("PATCH without remote message = %q", errBody.Message)
	}

	t.Run("not fast forward", func(t *testing.T) {
		bridge.setField(func(b *refTestBridge) { b.updateErr = testRefUpdateFailure{notFastForward: true} })
		defer bridge.setField(func(b *refTestBridge) { b.updateErr = nil })
		resp, body := doBodyRequest(t, nil, http.MethodPatch, patchPath, []byte(`{"sha":"diverged","force":false}`), headers)
		if resp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("status = %d, want 422 (body %s)", resp.StatusCode, body)
		}
		if errBody := decodeRefTestError(t, body); errBody.Message != "Update is not a fast forward" {
			t.Errorf("message = %q, want Update is not a fast forward", errBody.Message)
		}
	})

	t.Run("ref not found", func(t *testing.T) {
		bridge.setField(func(b *refTestBridge) { b.updateErr = testRefUpdateFailure{refNotFound: true} })
		defer bridge.setField(func(b *refTestBridge) { b.updateErr = nil })
		resp, body := doBodyRequest(t, nil, http.MethodPatch, s.URL()+"/repos/acme/repo/git/refs/heads/missing", []byte(`{"sha":"next","force":false}`), headers)
		if resp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("status = %d, want 422 (body %s)", resp.StatusCode, body)
		}
		if errBody := decodeRefTestError(t, body); errBody.Message != "ref update failed" {
			t.Errorf("message = %q, want ref update failed", errBody.Message)
		}
	})

	t.Run("other error recorded", func(t *testing.T) {
		tb := newRecordingTB(t)
		rb := newRefTestBridge(map[string]string{"main": "base-sha"})
		rb.updateErr = errors.New("remote offline")
		rs := New(tb, nil)
		rs.SetRepo("acme/repo", Repo{ID: 1, WriteEnabled: true, Remote: rb})
		resp, body := doBodyRequest(t, nil, http.MethodPatch, rs.URL()+"/repos/acme/repo/git/refs/heads/main", []byte(`{"sha":"next","force":false}`), headers)
		if resp.StatusCode != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500 (body %s)", resp.StatusCode, body)
		}
		if errBody := decodeRefTestError(t, body); !strings.Contains(errBody.Message, "remote offline") {
			t.Errorf("message = %q, want remote offline", errBody.Message)
		}
		if tb.hasFailed() {
			t.Fatalf("test failed before cleanup: %v", tb.messagesCopy())
		}
		tb.runCleanups()
		if !tb.hasFailed() {
			t.Fatal("cleanup did not report remote update error")
		}
		if joined := strings.Join(tb.messagesCopy(), "\n"); !strings.Contains(joined, "remote offline") {
			t.Errorf("cleanup messages %q lack remote error", joined)
		}
	})
}

func TestWritableRefPushRestriction(t *testing.T) {
	t.Parallel()

	bridge := newRefTestBridge(map[string]string{"main": "base-sha", "other": "other-sha"})
	s := New(t, nil)
	s.SetRepo("Acme/Repo", Repo{ID: 1, WriteEnabled: true, Remote: bridge})
	headers := map[string]string{"Content-Type": "application/json"}
	patchPath := s.URL() + "/repos/acme/repo/git/refs/heads/main"

	s.setPushRestriction("Acme/Repo", "main", "protected-main")
	resp, body := doBodyRequest(t, nil, http.MethodPatch, patchPath, []byte(`{"sha":"next","force":false}`), headers)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("restricted PATCH status = %d, want 422 (body %s)", resp.StatusCode, body)
	}
	errBody := requireRefTestError(t, body, "ProtectedBranch", "protected")
	if errBody.Message != "Cannot update protected ref" {
		t.Errorf("protected message = %q", errBody.Message)
	}
	if !strings.Contains(string(body), "protected-main") {
		t.Errorf("protected body %s does not name rule", body)
	}
	if updates := bridge.updateSnapshot(); len(updates) != 0 {
		t.Fatalf("restricted PATCH reached remote: %+v", updates)
	}

	// Restriction is checked before body validation and force rejection.
	resp, body = doBodyRequest(t, nil, http.MethodPatch, patchPath, []byte(`not-json`), headers)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("restricted invalid JSON status = %d, want 422 (body %s)", resp.StatusCode, body)
	}
	requireRefTestError(t, body, "ProtectedBranch", "protected")

	resp, body = doBodyRequest(t, nil, http.MethodPatch, s.URL()+"/repos/acme/repo/git/refs/heads/other", []byte(`{"sha":"other-next","force":false}`), headers)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("unrestricted branch status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	if head, ok := bridge.head("other"); !ok || head != "other-next" {
		t.Errorf("unrestricted branch head = %q,%v, want other-next", head, ok)
	}

	s.setPushRestriction("Acme/Repo", "main", "")
	resp, body = doBodyRequest(t, nil, http.MethodPatch, patchPath, []byte(`{"sha":"next","force":false}`), headers)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH after clearing restriction status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	if head, ok := bridge.head("main"); !ok || head != "next" {
		t.Errorf("main head after clearing restriction = %q,%v, want next", head, ok)
	}
}

func TestWritableRefDeleteLifecycle(t *testing.T) {
	t.Parallel()

	bridge := newRefTestBridge(map[string]string{
		"main":         "main-sha",
		"train/main/x": "slash-sha",
	})
	s := New(t, nil)
	s.SetRepo("Acme/Repo", Repo{ID: 1, WriteEnabled: true, Remote: bridge})
	s.SetRepo("acme/no-remote", Repo{ID: 2, WriteEnabled: true})

	resp, body := doBodyRequest(t, nil, http.MethodDelete, s.URL()+"/repos/acme/repo/git/refs/heads/main", nil, nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE main status = %d, want 204 (body %s)", resp.StatusCode, body)
	}
	if len(body) != 0 {
		t.Errorf("DELETE main body = %q, want empty", body)
	}
	if _, ok := bridge.head("main"); ok {
		t.Error("remote main still exists after DELETE")
	}

	resp, body = doBodyRequest(t, nil, http.MethodDelete, s.URL()+"/repos/acme/repo/git/refs/heads/train/main/x", nil, nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE slash status = %d, want 204 (body %s)", resp.StatusCode, body)
	}
	if _, ok := bridge.head("train/main/x"); ok {
		t.Error("remote slash branch still exists after DELETE")
	}

	resp, body = doBodyRequest(t, nil, http.MethodDelete, s.URL()+"/repos/acme/repo/git/refs/heads/main", nil, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("DELETE missing status = %d, want 404 (body %s)", resp.StatusCode, body)
	}
	if errBody := decodeRefTestError(t, body); !strings.Contains(errBody.Message, "Not Found") {
		t.Errorf("DELETE missing message = %q", errBody.Message)
	}

	resp, body = doBodyRequest(t, nil, http.MethodDelete, s.URL()+"/repos/acme/no-remote/git/refs/heads/main", nil, nil)
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("DELETE without remote status = %d, want 500 (body %s)", resp.StatusCode, body)
	}
	if errBody := decodeRefTestError(t, body); !strings.Contains(errBody.Message, "remote repository is not configured") {
		t.Errorf("DELETE without remote message = %q", errBody.Message)
	}

	if deletes := bridge.deleteSnapshot(); len(deletes) != 3 {
		t.Fatalf("remote deletes = %v, want 3 attempts", deletes)
	}
	reqs := s.Requests()
	if len(reqs) != 4 {
		t.Fatalf("recorded %d requests, want 4", len(reqs))
	}
	for _, idx := range []int{0, 1, 2} {
		req := reqs[idx]
		if req.Method != http.MethodDelete || !req.Modelled ||
			req.Route != "/repos/Acme/Repo/git/refs/heads/{branch}" {
			t.Errorf("request %d = %+v, want modelled DELETE ref route", idx, req)
		}
	}
	if reqs[0].Status != http.StatusNoContent || reqs[2].Status != http.StatusNotFound {
		t.Errorf("DELETE statuses = %d,%d, want 204,404", reqs[0].Status, reqs[2].Status)
	}
	if reqs[3].Status != http.StatusInternalServerError || !reqs[3].Modelled {
		t.Errorf("DELETE without remote record = %+v, want modelled 500", reqs[3])
	}

	t.Run("other error recorded", func(t *testing.T) {
		tb := newRecordingTB(t)
		rb := newRefTestBridge(map[string]string{"main": "main-sha"})
		rb.deleteErr = errors.New("delete failed")
		rs := New(tb, nil)
		rs.SetRepo("acme/repo", Repo{ID: 1, WriteEnabled: true, Remote: rb})
		resp, body := doBodyRequest(t, nil, http.MethodDelete, rs.URL()+"/repos/acme/repo/git/refs/heads/main", nil, nil)
		if resp.StatusCode != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500 (body %s)", resp.StatusCode, body)
		}
		if errBody := decodeRefTestError(t, body); !strings.Contains(errBody.Message, "delete failed") {
			t.Errorf("message = %q, want delete failed", errBody.Message)
		}
		if tb.hasFailed() {
			t.Fatalf("test failed before cleanup: %v", tb.messagesCopy())
		}
		tb.runCleanups()
		if !tb.hasFailed() {
			t.Fatal("cleanup did not report delete error")
		}
		if joined := strings.Join(tb.messagesCopy(), "\n"); !strings.Contains(joined, "delete failed") {
			t.Errorf("cleanup messages %q lack delete error", joined)
		}
	})
}

func TestWritableRefPerProjectIsolation(t *testing.T) {
	t.Parallel()

	bridgeOne := newRefTestBridge(map[string]string{"main": "one-base"})
	bridgeTwo := newRefTestBridge(map[string]string{"main": "two-base"})
	s := New(t, nil)
	s.SetRepo("acme/one", Repo{ID: 1, WriteEnabled: true, Remote: bridgeOne})
	s.SetRepo("acme/two", Repo{ID: 2, WriteEnabled: true, Remote: bridgeTwo})
	headers := map[string]string{"Content-Type": "application/json"}

	resp, body := doBodyRequest(t, nil, http.MethodPatch, s.URL()+"/repos/acme/one/git/refs/heads/main", []byte(`{"sha":"one-next","force":false}`), headers)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH one status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	if head, ok := bridgeOne.head("main"); !ok || head != "one-next" {
		t.Errorf("project one remote = %q,%v, want one-next", head, ok)
	}
	if head, ok := bridgeTwo.head("main"); !ok || head != "two-base" {
		t.Errorf("project two remote changed to %q,%v, want two-base", head, ok)
	}
	if len(bridgeTwo.updateSnapshot()) != 0 {
		t.Errorf("project one PATCH updated project two remote: %+v", bridgeTwo.updateSnapshot())
	}

	resp, body = doBodyRequest(t, nil, http.MethodPatch, s.URL()+"/repos/acme/two/git/refs/heads/main", []byte(`{"sha":"two-next","force":false}`), headers)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH two status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	if head, ok := bridgeOne.head("main"); !ok || head != "one-next" {
		t.Errorf("project one remote changed to %q,%v, want one-next", head, ok)
	}
	if head, ok := bridgeTwo.head("main"); !ok || head != "two-next" {
		t.Errorf("project two remote = %q,%v, want two-next", head, ok)
	}

	reqs := s.Requests()
	if len(reqs) != 2 {
		t.Fatalf("recorded %d requests, want 2", len(reqs))
	}
	if reqs[0].Route != "/repos/acme/one/git/refs/heads/{branch}" || reqs[1].Route != "/repos/acme/two/git/refs/heads/{branch}" {
		t.Errorf("routes = %q, %q", reqs[0].Route, reqs[1].Route)
	}

	t.Run("disabled project remains unmodelled", func(t *testing.T) {
		tb := newRecordingTB(t)
		rbOne := newRefTestBridge(map[string]string{"main": "one-base", "b1": "b1-sha"})
		rbTwo := newRefTestBridge(map[string]string{"main": "two-base", "b1": "b1-sha"})
		rs := New(tb, nil)
		rs.SetRepo("acme/one", Repo{ID: 1, Remote: rbOne})
		rs.SetRepo("acme/two", Repo{ID: 2, Remote: rbTwo})
		rs.EnableWrites("acme/one")

		resp, body := doBodyRequest(t, nil, http.MethodPatch, rs.URL()+"/repos/acme/two/git/refs/heads/main", []byte(`{"sha":"two-next","force":false}`), headers)
		if resp.StatusCode != http.StatusNotImplemented {
			t.Fatalf("disabled PATCH status = %d, want 501 (body %s)", resp.StatusCode, body)
		}
		if len(rbTwo.updateSnapshot()) != 0 {
			t.Error("disabled PATCH reached remote")
		}
		resp, body = doBodyRequest(t, nil, http.MethodDelete, rs.URL()+"/repos/acme/two/git/refs/heads/main", nil, nil)
		if resp.StatusCode != http.StatusNotImplemented {
			t.Fatalf("disabled DELETE status = %d, want 501 (body %s)", resp.StatusCode, body)
		}
		if len(rbTwo.deleteSnapshot()) != 0 {
			t.Error("disabled DELETE reached remote")
		}
		resp, body = doBodyRequest(t, nil, http.MethodPost, rs.URL()+"/repos/acme/two/pulls", []byte(`{"title":"x","head":"b1","base":"main"}`), headers)
		if resp.StatusCode != http.StatusNotImplemented {
			t.Fatalf("disabled POST pull status = %d, want 501 (body %s)", resp.StatusCode, body)
		}
		if got := rs.PullRequests("acme/two"); len(got) != 0 {
			t.Errorf("disabled POST pull stored %+v", got)
		}

		resp, body = doBodyRequest(t, nil, http.MethodPatch, rs.URL()+"/repos/acme/one/git/refs/heads/main", []byte(`{"sha":"one-next","force":false}`), headers)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("enabled PATCH status = %d, want 200 (body %s)", resp.StatusCode, body)
		}
		if head, ok := rbOne.head("main"); !ok || head != "one-next" {
			t.Errorf("enabled remote = %q,%v, want one-next", head, ok)
		}

		reqs := rs.Requests()
		if len(reqs) != 4 {
			t.Fatalf("recorded %d requests, want 4", len(reqs))
		}
		for i := 0; i < 3; i++ {
			if reqs[i].Modelled || reqs[i].Route != "" || reqs[i].Status != http.StatusNotImplemented {
				t.Errorf("disabled request %d = %+v, want unmodelled 501", i, reqs[i])
			}
		}
		if !reqs[3].Modelled || reqs[3].Status != http.StatusOK || reqs[3].Route != "/repos/acme/one/git/refs/heads/{branch}" {
			t.Errorf("enabled request = %+v, want modelled 200", reqs[3])
		}

		if tb.hasFailed() {
			t.Fatalf("test failed before cleanup: %v", tb.messagesCopy())
		}
		tb.runCleanups()
		if !tb.hasFailed() {
			t.Fatal("cleanup did not report unmodelled writes")
		}
		joined := strings.Join(tb.messagesCopy(), "\n")
		for _, needle := range []string{
			"PATCH /repos/acme/two/git/refs/heads/main",
			"DELETE /repos/acme/two/git/refs/heads/main",
			"POST /repos/acme/two/pulls",
		} {
			if !strings.Contains(joined, needle) {
				t.Errorf("cleanup messages %q lack %q", joined, needle)
			}
		}
		if strings.Contains(joined, "PATCH /repos/acme/one/git/refs/heads/main") {
			t.Errorf("cleanup messages %q report enabled write", joined)
		}
	})
}

func TestWritableRefFaultsOnWrite(t *testing.T) {
	t.Parallel()

	bridge := newRefTestBridge(map[string]string{"main": "base-sha"})
	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1, WriteEnabled: true, Remote: bridge})
	headers := map[string]string{"Content-Type": "application/json"}
	bodyBytes := []byte(`{"sha":"next","force":false}`)

	s.Fail(Fault{Kind: "auth"})
	resp, body := doBodyRequest(t, nil, http.MethodPatch, s.URL()+"/repos/acme/repo/git/refs/heads/main", bodyBytes, headers)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("auth fault status = %d, want 401 (body %s)", resp.StatusCode, body)
	}
	if len(bridge.updateSnapshot()) != 0 {
		t.Error("faulted PATCH reached remote")
	}

	s.Fail(Fault{})
	resp, body = doBodyRequest(t, nil, http.MethodPatch, s.URL()+"/repos/acme/repo/git/refs/heads/main", bodyBytes, headers)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH after clearing fault status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	if head, ok := bridge.head("main"); !ok || head != "next" {
		t.Errorf("remote after PATCH = %q,%v, want next", head, ok)
	}

	s.Fail(Fault{Kind: "server-error"})
	resp, body = doBodyRequest(t, nil, http.MethodDelete, s.URL()+"/repos/acme/repo/git/refs/heads/main", nil, nil)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("server-error DELETE status = %d, want 502 (body %s)", resp.StatusCode, body)
	}
	if head, ok := bridge.head("main"); !ok || head != "next" {
		t.Errorf("faulted DELETE changed remote to %q,%v", head, ok)
	}
	if len(bridge.deleteSnapshot()) != 0 {
		t.Error("faulted DELETE reached remote")
	}
	s.Fail(Fault{})

	reqs := s.Requests()
	if len(reqs) != 3 {
		t.Fatalf("recorded %d requests, want 3", len(reqs))
	}
	wantStatuses := []int{http.StatusUnauthorized, http.StatusOK, http.StatusBadGateway}
	for i, req := range reqs {
		if req.Status != wantStatuses[i] || !req.Modelled ||
			req.Route != "/repos/acme/repo/git/refs/heads/{branch}" || req.Seq != i+1 {
			t.Errorf("request %d = %+v, want modelled status %d", i, req, wantStatuses[i])
		}
	}
	if !bytes.Equal(reqs[0].Body, bodyBytes) || !bytes.Equal(reqs[1].Body, bodyBytes) {
		t.Errorf("PATCH bodies = %q, %q, want %q", reqs[0].Body, reqs[1].Body, bodyBytes)
	}
}

func TestCompareCommitsRelationsAndMissing(t *testing.T) {
	t.Parallel()

	const (
		base   = "1111111111111111111111111111111111111111"
		ahead  = "2222222222222222222222222222222222222222"
		behind = "3333333333333333333333333333333333333333"
		side   = "4444444444444444444444444444444444444444"
	)
	bridge := newRefTestBridge(nil)
	bridge.compare = map[string]string{
		base + "..." + base:  "identical",
		base + "..." + ahead: "ahead",
		ahead + "..." + base: "behind",
		ahead + "..." + side: "diverged",
	}
	s := New(t, nil)
	s.SetRepo("Acme/Repo", Repo{ID: 7, Remote: bridge})

	cases := []struct {
		name                  string
		base, head            string
		wantStatus            string
		wantAhead, wantBehind int
		wantTotal             int
	}{
		{name: "identical", base: base, head: base, wantStatus: "identical", wantAhead: 0, wantBehind: 0, wantTotal: 0},
		{name: "ahead", base: base, head: ahead, wantStatus: "ahead", wantAhead: 1, wantBehind: 0, wantTotal: 1},
		{name: "behind", base: ahead, head: base, wantStatus: "behind", wantAhead: 0, wantBehind: 1, wantTotal: 0},
		{name: "diverged", base: ahead, head: side, wantStatus: "diverged", wantAhead: 1, wantBehind: 1, wantTotal: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rawURL := s.URL() + "/repos/acme/repo/compare/" + tc.base + "..." + tc.head + "?per_page=1&page=2"
			resp, body := request(t, nil, http.MethodGet, rawURL, nil)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status = %d, want 200 (body %s)", resp.StatusCode, body)
			}
			var got struct {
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
				Commits []any `json:"commits"`
				Files   []any `json:"files"`
			}
			decodeRefTestJSON(t, body, &got)
			if got.Status != tc.wantStatus || got.AheadBy != tc.wantAhead || got.BehindBy != tc.wantBehind ||
				got.TotalCommits != tc.wantTotal || got.BaseCommit.SHA != tc.base || got.HeadCommit.SHA != tc.head {
				t.Errorf("compare body = %+v, want status %s ahead %d behind %d total %d base %s head %s",
					got, tc.wantStatus, tc.wantAhead, tc.wantBehind, tc.wantTotal, tc.base, tc.head)
			}
			if got.Commits == nil || got.Files == nil || len(got.Commits) != 0 || len(got.Files) != 0 {
				t.Errorf("commits/files = %v/%v, want empty arrays", got.Commits, got.Files)
			}
		})
	}

	reqs := s.Requests()
	if len(reqs) != len(cases) {
		t.Fatalf("recorded %d requests, want %d", len(reqs), len(cases))
	}
	for i, req := range reqs {
		if req.Method != http.MethodGet || !req.Modelled || req.Status != http.StatusOK ||
			req.Route != "/repos/Acme/Repo/compare/{base}...{head}" || req.Query != "per_page=1&page=2" || req.Seq != i+1 {
			t.Errorf("compare request %d = %+v, want modelled GET canonical route", i, req)
		}
	}

	missingPaths := []string{
		"/repos/acme/repo/compare/" + base + "...9999999999999999999999999999999999999999",
		"/repos/acme/repo/compare/9999999999999999999999999999999999999999..." + base,
	}
	for _, path := range missingPaths {
		resp, body := request(t, nil, http.MethodGet, s.URL()+path, nil)
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404 (body %s)", path, resp.StatusCode, body)
			continue
		}
		decodeRefTestError(t, body)
	}

	s.SetRepo("acme/no-remote", Repo{ID: 8})
	resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/no-remote/compare/"+base+"..."+ahead, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("compare without remote status = %d, want 404 (body %s)", resp.StatusCode, body)
	}

	s.SetRepo("acme/no-comparer", Repo{ID: 9, Remote: &testRemoteBridge{heads: map[string]string{"main": "x"}}})
	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/no-comparer/compare/"+base+"..."+ahead, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("compare without RemoteComparer status = %d, want 404 (body %s)", resp.StatusCode, body)
	}

	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/compare/invalid", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("malformed compare range status = %d, want 404 (body %s)", resp.StatusCode, body)
	}

	s.Fail(Fault{Kind: "auth", Path: "/repos/Acme/Repo/compare"})
	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/compare/"+base+"..."+ahead, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("faulted compare status = %d, want 401 (body %s)", resp.StatusCode, body)
	}
	s.Fail(Fault{})

	t.Run("per project isolation", func(t *testing.T) {
		bridgeTwo := newRefTestBridge(nil)
		bridgeTwo.compare = map[string]string{base + "..." + ahead: "behind"}
		other := New(t, nil)
		other.SetRepo("acme/one", Repo{ID: 1, Remote: bridge})
		other.SetRepo("acme/two", Repo{ID: 2, Remote: bridgeTwo})

		_, oneBody := request(t, nil, http.MethodGet, other.URL()+"/repos/acme/one/compare/"+base+"..."+ahead, nil)
		_, twoBody := request(t, nil, http.MethodGet, other.URL()+"/repos/acme/two/compare/"+base+"..."+ahead, nil)
		var one, two struct {
			Status string `json:"status"`
		}
		decodeRefTestJSON(t, oneBody, &one)
		decodeRefTestJSON(t, twoBody, &two)
		if one.Status != "ahead" || two.Status != "behind" {
			t.Errorf("compare statuses = %q, %q, want ahead, behind", one.Status, two.Status)
		}
	})

	t.Run("comparer error recorded", func(t *testing.T) {
		tb := newRecordingTB(t)
		rb := newRefTestBridge(nil)
		rb.compareErr = errors.New("compare failed")
		rs := New(tb, nil)
		rs.SetRepo("acme/repo", Repo{ID: 1, Remote: rb})
		resp, body := request(t, nil, http.MethodGet, rs.URL()+"/repos/acme/repo/compare/"+base+"..."+ahead, nil)
		if resp.StatusCode != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500 (body %s)", resp.StatusCode, body)
		}
		if errBody := decodeRefTestError(t, body); !strings.Contains(errBody.Message, "compare failed") {
			t.Errorf("message = %q, want compare failed", errBody.Message)
		}
		if tb.hasFailed() {
			t.Fatalf("test failed before cleanup: %v", tb.messagesCopy())
		}
		tb.runCleanups()
		if !tb.hasFailed() {
			t.Fatal("cleanup did not report compare error")
		}
		if joined := strings.Join(tb.messagesCopy(), "\n"); !strings.Contains(joined, "compare failed") {
			t.Errorf("cleanup messages %q lack compare error", joined)
		}
	})
}
