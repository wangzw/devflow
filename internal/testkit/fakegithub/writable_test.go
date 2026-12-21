package fakegithub

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type refUpdate struct {
	ref string
	sha string
}

type testBridge struct {
	mu         sync.Mutex
	heads      map[string]string
	compare    map[string]string
	updateErr  error
	deleteErr  error
	compareErr error
	updates    []refUpdate
	deletes    []string
}

func newTestBridge(heads map[string]string) *testBridge {
	return &testBridge{heads: heads, compare: map[string]string{}}
}

func (b *testBridge) RemoteHead(ref string) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	sha, ok := b.heads[ref]
	return sha, ok
}

func (b *testBridge) UpdateRemoteRef(ref, sha string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.updates = append(b.updates, refUpdate{ref: ref, sha: sha})
	if b.updateErr != nil {
		return b.updateErr
	}
	if b.heads == nil {
		b.heads = map[string]string{}
	}
	b.heads[ref] = sha
	return nil
}

func (b *testBridge) DeleteRemoteRef(ref string) error {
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

func (b *testBridge) CompareRemoteCommits(base, head string) (string, bool, error) {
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

func (b *testBridge) setField(change func(*testBridge)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	change(b)
}

func (b *testBridge) head(ref string) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	sha, ok := b.heads[ref]
	return sha, ok
}

func (b *testBridge) updateSnapshot() []refUpdate {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]refUpdate(nil), b.updates...)
}

type testRefUpdateFailure struct{ notFastForward, refNotFound bool }

func (e testRefUpdateFailure) Error() string          { return "ref update failed" }
func (e testRefUpdateFailure) IsNotFastForward() bool { return e.notFastForward }
func (e testRefUpdateFailure) IsRefNotFound() bool    { return e.refNotFound }

func doBodyRequest(t *testing.T, client *http.Client, method, rawURL string, body []byte, headers map[string]string) (*http.Response, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, rawURL, reader)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if _, ok := headers["User-Agent"]; !ok {
		req.Header.Set("User-Agent", "fakegithub-test")
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	if client == nil {
		client = testClient
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, rawURL, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	return resp, data
}

func mustDecode[T any](t *testing.T, body []byte) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode JSON %q: %v", body, err)
	}
	return out
}

func TestWritableGateAndRequestRecord(t *testing.T) {
	t.Parallel()

	tb := newRecordingTB(t)
	s := New(tb, nil)
	s.SetRepo("Acme/Repo", Repo{ID: 1})
	var handled atomic.Int32
	s.writeRoute(http.MethodPost, "/test/writes/{name...}", func(r *repository, req *http.Request) reply {
		handled.Add(1)
		return reply{Status: http.StatusCreated, Body: map[string]string{"name": req.PathValue("name")}}
	})
	body := []byte(`{"title":"hello"}`)
	resp, data := doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/repo/test/writes/a/b?phase=1", body, map[string]string{
		"Authorization": "Bearer secret-token",
		"Content-Type":  "application/json",
	})
	if resp.StatusCode != http.StatusNotImplemented || !strings.Contains(string(data), "Not Implemented") {
		t.Fatalf("default write status=%d body=%s, want 501", resp.StatusCode, data)
	}
	if handled.Load() != 0 {
		t.Fatalf("disabled write ran handler %d times", handled.Load())
	}
	resp, _ = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("read status = %d, want 200", resp.StatusCode)
	}
	reqs := s.Requests()
	if len(reqs) != 2 {
		t.Fatalf("recorded %d requests, want 2", len(reqs))
	}
	wr, rd := reqs[0], reqs[1]
	if wr.Method != http.MethodPost || wr.Path != "/repos/acme/repo/test/writes/a/b" || wr.Query != "phase=1" ||
		wr.Status != http.StatusNotImplemented || wr.Modelled || wr.Route != "" || wr.Seq != 1 ||
		!bytes.Equal(wr.Body, body) || wr.Header.Get("Authorization") != "" {
		t.Errorf("disabled write record = %+v", wr)
	}
	if !rd.Modelled || rd.Status != http.StatusOK || rd.Route != "/repos/Acme/Repo" || rd.Seq != 2 || len(rd.Body) != 0 {
		t.Errorf("read record = %+v", rd)
	}
	tb.runCleanups()
	if !tb.hasFailed() || !strings.Contains(strings.Join(tb.messagesCopy(), "\n"), "POST /repos/acme/repo/test/writes/a/b?phase=1") {
		t.Fatalf("cleanup messages = %v, want unmodelled write reported", tb.messagesCopy())
	}

	s2 := New(t, nil)
	s2.SetRepo("acme/repo", Repo{ID: 1, WriteEnabled: true})
	s2.writeRoute(http.MethodPost, "/test/writes/{name...}", func(r *repository, req *http.Request) reply {
		return reply{Status: http.StatusCreated, Body: map[string]string{"name": req.PathValue("name")}}
	})
	resp, data = doBodyRequest(t, nil, http.MethodPost, s2.URL()+"/repos/acme/repo/test/writes/a/b", body, nil)
	if resp.StatusCode != http.StatusCreated || string(data) != `{"name":"a/b"}` {
		t.Fatalf("enabled write status=%d body=%s", resp.StatusCode, data)
	}
	if rec := s2.Requests()[0]; !rec.Modelled || rec.Route != "/repos/acme/repo/test/writes/{name}" ||
		!bytes.Equal(rec.Body, body) || rec.Status != http.StatusCreated {
		t.Errorf("enabled write record = %+v", rec)
	}
	s2.DisableWrites("acme/repo")
	if s2.WritesEnabled("acme/repo") {
		t.Error("WritesEnabled = true after DisableWrites")
	}
	s2.EnableWrites("acme/repo")
	if !s2.WritesEnabled("acme/repo") {
		t.Error("WritesEnabled = false after EnableWrites")
	}

	missing := newRecordingTB(t)
	ms := New(missing, nil)
	if callAndWait(func() { ms.EnableWrites("owner/missing") }) {
		t.Error("EnableWrites on missing project returned normally")
	}
	ms.DisableWrites("owner/missing")
	if ms.WritesEnabled("owner/missing") {
		t.Error("unknown project reports writes enabled")
	}
	if !missing.hasFailed() || !strings.Contains(strings.Join(missing.messagesCopy(), "\n"), "owner/missing") {
		t.Errorf("missing project failure = %v", missing.messagesCopy())
	}
	missing.runCleanups()
}

func TestWritablePerProjectIsolationAndConcurrency(t *testing.T) {
	t.Parallel()

	tb := newRecordingTB(t)
	s := New(tb, nil)
	s.SetRepo("acme/enabled", Repo{ID: 1, WriteEnabled: true})
	s.SetRepo("acme/disabled", Repo{ID: 2})
	var hits atomic.Int32
	s.writeRoute(http.MethodPost, "/test/items", func(r *repository, req *http.Request) reply {
		hits.Add(1)
		return reply{Status: http.StatusCreated, Body: map[string]string{"ok": "yes"}}
	})
	resp, _ := doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/enabled/test/items", []byte(`{}`), nil)
	if resp.StatusCode != http.StatusCreated || hits.Load() != 1 {
		t.Fatalf("enabled project status=%d hits=%d", resp.StatusCode, hits.Load())
	}
	resp, _ = doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/disabled/test/items", []byte(`{}`), nil)
	if resp.StatusCode != http.StatusNotImplemented || hits.Load() != 1 {
		t.Fatalf("disabled project status=%d hits=%d, want 501 and no handler", resp.StatusCode, hits.Load())
	}
	tb.runCleanups()
	if !tb.hasFailed() || !strings.Contains(strings.Join(tb.messagesCopy(), "\n"), "/repos/acme/disabled/test/items") {
		t.Fatalf("cleanup did not isolate disabled project: %v", tb.messagesCopy())
	}

	conc := New(t, nil)
	conc.SetRepo("acme/repo", Repo{ID: 3, WriteEnabled: true})
	conc.writeRoute(http.MethodPost, "/test/items", func(r *repository, req *http.Request) reply {
		return reply{Status: http.StatusCreated, Body: map[string]string{"ok": "yes"}}
	})
	var wg sync.WaitGroup
	errs := make(chan error, 40)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if i%2 == 0 {
				resp, _ := doBodyRequest(t, nil, http.MethodPost, conc.URL()+"/repos/acme/repo/test/items", []byte(fmt.Sprintf(`{"i":%d}`, i)), nil)
				if resp.StatusCode != http.StatusCreated {
					errs <- fmt.Errorf("write %d status %d", i, resp.StatusCode)
				}
				return
			}
			resp, _ := request(t, nil, http.MethodGet, conc.URL()+"/repos/acme/repo", nil)
			if resp.StatusCode != http.StatusOK {
				errs <- fmt.Errorf("read %d status %d", i, resp.StatusCode)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if got := len(conc.Requests()); got != 20 {
		t.Errorf("recorded %d requests, want 20", got)
	}
}

func TestWritableRefsAndCompare(t *testing.T) {
	t.Parallel()

	mainSHA := "1111111111111111111111111111111111111111"
	nextSHA := "2222222222222222222222222222222222222222"
	t0 := time.Date(2026, 10, 20, 8, 9, 10, 0, time.UTC)
	clk := newTestClock(t0)
	bridge := newTestBridge(map[string]string{"main": mainSHA, "feature/login": "f-sha"})
	bridge.compare["main...feature"] = "ahead"
	bridge.compare["main...main"] = "identical"
	bridge.compare["feature...main"] = "behind"
	bridge.compare["feature...topic"] = "diverged"
	s := New(t, clk.Now)
	s.SetRepo("Acme/Repo", Repo{ID: 1, WriteEnabled: true, Remote: bridge})
	s.SetRepo("acme/fallback", Repo{ID: 2, Heads: func() map[string]string { return map[string]string{"main": "heads-sha"} }})
	s.SetRepo("acme/no-remote", Repo{ID: 3, WriteEnabled: true})
	headers := map[string]string{"Content-Type": "application/json"}

	for _, tc := range []struct {
		path string
		want string
	}{
		{"/repos/acme/repo/git/ref/heads/main", mainSHA},
		{"/repos/acme/repo/git/ref/heads/feature%2Flogin", "f-sha"},
		{"/repos/acme/fallback/git/ref/heads/main", "heads-sha"},
	} {
		resp, body := request(t, nil, http.MethodGet, s.URL()+tc.path, nil)
		ref := mustDecode[struct {
			Ref    string `json:"ref"`
			Object struct {
				SHA  string `json:"sha"`
				Type string `json:"type"`
			} `json:"object"`
		}](t, body)
		if resp.StatusCode != http.StatusOK || ref.Object.SHA != tc.want || ref.Object.Type != "commit" {
			t.Errorf("GET %s status=%d ref=%+v, want %s", tc.path, resp.StatusCode, ref, tc.want)
		}
	}
	resp, _ := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/git/ref/heads/missing", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("missing ref status = %d, want 404", resp.StatusCode)
	}

	patchPath := s.URL() + "/repos/acme/repo/git/refs/heads/main"
	patchBody := []byte(`{"sha":"` + nextSHA + `","force":false}`)
	resp, data := doBodyRequest(t, nil, http.MethodPatch, patchPath, patchBody, headers)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH ref status=%d body=%s, want 200", resp.StatusCode, data)
	}
	ref := mustDecode[struct {
		Ref    string `json:"ref"`
		Object struct {
			SHA  string `json:"sha"`
			Type string `json:"type"`
		} `json:"object"`
	}](t, data)
	if ref.Ref != "refs/heads/main" || ref.Object.SHA != nextSHA || ref.Object.Type != "commit" {
		t.Errorf("PATCH ref body = %s", data)
	}
	if head, ok := bridge.head("main"); !ok || head != nextSHA {
		t.Errorf("remote main = %q,%v, want %s", head, ok, nextSHA)
	}
	if rec := s.Requests()[len(s.Requests())-1]; !rec.Modelled || rec.Route != "/repos/Acme/Repo/git/refs/heads/{branch}" ||
		!bytes.Equal(rec.Body, patchBody) || rec.Status != http.StatusOK || !rec.At.Equal(t0) {
		t.Errorf("PATCH record = %+v", rec)
	}
	resp, data = doBodyRequest(t, nil, http.MethodPatch, s.URL()+"/repos/acme/repo/git/refs/heads/train%2Fmain", []byte(`{"sha":"next","force":false}`), headers)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(data), `"refs/heads/train/main"`) {
		t.Errorf("slash PATCH status=%d body=%s", resp.StatusCode, data)
	}

	bridge.setField(func(b *testBridge) { b.updateErr = testRefUpdateFailure{notFastForward: true} })
	resp, data = doBodyRequest(t, nil, http.MethodPatch, patchPath, patchBody, headers)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(data), "Update is not a fast forward") {
		t.Errorf("non-fast-forward status=%d body=%s", resp.StatusCode, data)
	}
	bridge.setField(func(b *testBridge) { b.updateErr = testRefUpdateFailure{refNotFound: true} })
	resp, _ = doBodyRequest(t, nil, http.MethodPatch, patchPath, patchBody, headers)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("ref-not-found status=%d body=%s", resp.StatusCode, data)
	}
	bridge.setField(func(b *testBridge) { b.updateErr = nil })
	for _, tc := range []struct {
		name, body string
		want       int
	}{
		{"force", `{"sha":"x","force":true}`, http.StatusUnprocessableEntity},
		{"invalid JSON", `{`, http.StatusUnprocessableEntity},
		{"blank sha", `{"sha":"  ","force":false}`, http.StatusUnprocessableEntity},
	} {
		caseResp, caseData := doBodyRequest(t, nil, http.MethodPatch, patchPath, []byte(tc.body), headers)
		if caseResp.StatusCode != tc.want {
			t.Errorf("%s status=%d want %d body=%s", tc.name, caseResp.StatusCode, tc.want, caseData)
		}
	}
	resp, _ = doBodyRequest(t, nil, http.MethodPatch, s.URL()+"/repos/acme/no-remote/git/refs/heads/main", patchBody, headers)
	if resp.StatusCode != http.StatusInternalServerError {
		t.Errorf("PATCH without remote status = %d, want 500", resp.StatusCode)
	}

	resp, _ = doBodyRequest(t, nil, http.MethodDelete, s.URL()+"/repos/acme/repo/git/refs/heads/feature%2Flogin", nil, nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("DELETE ref status = %d, want 204", resp.StatusCode)
	}
	resp, _ = doBodyRequest(t, nil, http.MethodDelete, s.URL()+"/repos/acme/repo/git/refs/heads/missing", nil, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("DELETE missing status = %d, want 404", resp.StatusCode)
	}
	resp, _ = doBodyRequest(t, nil, http.MethodDelete, s.URL()+"/repos/acme/no-remote/git/refs/heads/main", nil, nil)
	if resp.StatusCode != http.StatusInternalServerError {
		t.Errorf("DELETE without remote status = %d, want 500", resp.StatusCode)
	}

	for _, tc := range []struct {
		query         string
		status        string
		ahead, behind int
	}{
		{"main...main", "identical", 0, 0},
		{"main...feature", "ahead", 1, 0},
		{"feature...main", "behind", 0, 1},
		{"feature...topic", "diverged", 1, 1},
	} {
		compareResp, compareData := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/compare/"+tc.query, nil)
		got := mustDecode[struct {
			Status   string `json:"status"`
			AheadBy  int    `json:"ahead_by"`
			BehindBy int    `json:"behind_by"`
			Base     struct {
				SHA string `json:"sha"`
			} `json:"base_commit"`
		}](t, compareData)
		if compareResp.StatusCode != http.StatusOK || got.Status != tc.status || got.AheadBy != tc.ahead || got.BehindBy != tc.behind || got.Base.SHA == "" {
			t.Errorf("compare %s status=%d got=%+v body=%s", tc.query, compareResp.StatusCode, got, compareData)
		}
	}
	resp, _ = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/compare/main...missing", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Error("compare missing commits status =", resp.StatusCode, "want 404")
	}
}

func TestWritablePulls(t *testing.T) {
	t.Parallel()

	t0 := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	clk := newTestClock(t0)
	bridge := newTestBridge(map[string]string{"main": "base-sha", "b1": "b1-sha", "b2": "b2-sha"})
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 10, WriteEnabled: true, Remote: bridge})
	s.SetRepo("acme/other", Repo{ID: 11, WriteEnabled: true, Remote: newTestBridge(map[string]string{"main": "o", "b1": "o-b1"})})
	s.SetIssue("acme/repo", Issue{Number: 1, Title: "existing issue"})
	headers := map[string]string{"Content-Type": "application/json"}

	postPath := s.URL() + "/repos/acme/repo/pulls"
	resp, data := doBodyRequest(t, nil, http.MethodPost, postPath, []byte(`{"title":"first","body":"desc","head":"b1","base":"main"}`), headers)
	first := mustDecode[struct {
		Number int                              `json:"number"`
		State  string                           `json:"state"`
		Title  string                           `json:"title"`
		Body   string                           `json:"body"`
		Head   struct{ Ref, SHA, Label string } `json:"head"`
		Base   struct {
			Ref string `json:"ref"`
		} `json:"base"`
	}](t, data)
	if resp.StatusCode != http.StatusCreated || first.Number != 2 || first.State != "open" || first.Title != "first" || first.Body != "desc" ||
		first.Head.Ref != "b1" || first.Head.SHA != "b1-sha" || first.Head.Label != "acme:b1" || first.Base.Ref != "main" {
		t.Fatalf("POST pull status=%d body=%s", resp.StatusCode, data)
	}
	if stored := s.PullRequests("acme/repo"); len(stored) != 1 || stored[0].Number != 2 || stored[0].Base != "main" || stored[0].Body != "desc" {
		t.Errorf("stored pulls = %+v", stored)
	}
	resp, data = doBodyRequest(t, nil, http.MethodPost, postPath, []byte(`{"title":"dup","head":"b1","base":"main"}`), headers)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(data), "already_exists") {
		t.Errorf("duplicate pull status=%d body=%s", resp.StatusCode, data)
	}
	resp, _ = doBodyRequest(t, nil, http.MethodPost, postPath, []byte(`{"title":"second","head":"acme:b2","base":"main"}`), headers)
	if resp.StatusCode != http.StatusCreated {
		t.Errorf("second pull status=%d", resp.StatusCode)
	}
	for _, body := range []string{
		`{"title":"x","head":"absent","base":"main"}`,
		`{"title":"x","head":"b1","base":"absent"}`,
		`{"title":"x","head":"other:b1","base":"main"}`,
		`{"title":"x","head":"","base":"main"}`,
		`{`,
	} {
		caseResp, caseData := doBodyRequest(t, nil, http.MethodPost, postPath, []byte(body), headers)
		if caseResp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(caseData), "PullRequest") {
			t.Errorf("reject %s status=%d body=%s", body, caseResp.StatusCode, caseData)
		}
	}
	resp, data = request(t, nil, http.MethodGet, postPath+"?head=acme:b1&state=open", nil)
	var pulls []struct {
		Number int `json:"number"`
		Head   struct {
			Ref string `json:"ref"`
		} `json:"head"`
	}
	if err := json.Unmarshal(data, &pulls); err != nil || resp.StatusCode != http.StatusOK || len(pulls) != 1 || pulls[0].Number != 2 {
		t.Errorf("list pulls status=%d body=%s err=%v", resp.StatusCode, data, err)
	}
	resp, data = doBodyRequest(t, nil, http.MethodPatch, s.URL()+"/repos/acme/repo/pulls/2", []byte(`{"state":"closed"}`), headers)
	closed := mustDecode[struct {
		Number int    `json:"number"`
		State  string `json:"state"`
	}](t, data)
	if resp.StatusCode != http.StatusOK || closed.State != "closed" {
		t.Errorf("close pull status=%d body=%s", resp.StatusCode, data)
	}
	resp, _ = doBodyRequest(t, nil, http.MethodPatch, s.URL()+"/repos/acme/repo/pulls/999", []byte(`{"state":"closed"}`), headers)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("close missing pull status=%d", resp.StatusCode)
	}
	resp, _ = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/other/pulls?state=open", nil)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("other project list status=%d", resp.StatusCode)
	}
}
