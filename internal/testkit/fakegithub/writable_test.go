package fakegithub

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type testRemoteBridge struct {
	heads map[string]string
}

func (r *testRemoteBridge) RemoteHead(ref string) (string, bool) {
	sha, ok := r.heads[ref]
	return sha, ok
}

func (r *testRemoteBridge) UpdateRemoteRef(ref, sha string) error {
	if r.heads == nil {
		r.heads = map[string]string{}
	}
	r.heads[ref] = sha
	return nil
}

func (r *testRemoteBridge) DeleteRemoteRef(ref string) error {
	delete(r.heads, ref)
	return nil
}

type testRemoteComparer struct{}

func (testRemoteComparer) CompareRemoteCommits(base, head string) (string, bool, error) {
	if base == head {
		return "identical", true, nil
	}
	return "ahead", true, nil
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

// TestWritableDefaultReadOnlyRejectsWrites checks that registered write routes
// remain unmodelled 501 responses and fail cleanup until writes are enabled,
// while capturing the body and keeping reads unchanged.
func TestWritableDefaultReadOnlyRejectsWrites(t *testing.T) {
	t.Parallel()

	tb := newRecordingTB(t)
	t0 := time.Date(2026, 10, 11, 12, 13, 14, 0, time.UTC)
	clk := newTestClock(t0)
	s := New(tb, clk.Now)
	s.SetRepo("Acme/Repo", Repo{ID: 1})

	var handled atomic.Int32
	s.writeRoute(http.MethodPost, "/test/writes/{name...}", func(r *repository, req *http.Request) reply {
		handled.Add(1)
		return reply{Status: http.StatusCreated, Body: map[string]string{"name": req.PathValue("name")}}
	})

	if s.WritesEnabled("acme/repo") {
		t.Fatal("WritesEnabled = true for a default read-only project")
	}

	postBody := []byte(`{"title":"hello"}`)
	resp, body := doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/repo/test/writes/a/b?phase=1", postBody, map[string]string{
		"Authorization": "Bearer secret-token",
		"Content-Type":  "application/json",
	})
	if resp.StatusCode != http.StatusNotImplemented {
		t.Fatalf("disabled write status = %d, want 501 (body %s)", resp.StatusCode, body)
	}
	if handled.Load() != 0 {
		t.Fatalf("disabled write ran handler %d times, want 0", handled.Load())
	}

	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("read status = %d, want 200 (body %s)", resp.StatusCode, body)
	}

	reqs := s.Requests()
	if len(reqs) != 2 {
		t.Fatalf("recorded %d requests, want 2", len(reqs))
	}
	write := reqs[0]
	if write.Method != http.MethodPost || write.Path != "/repos/acme/repo/test/writes/a/b" || write.Query != "phase=1" {
		t.Errorf("write request identity = %+v", write)
	}
	if write.Modelled || write.Route != "" || write.Status != http.StatusNotImplemented {
		t.Errorf("disabled write record = %+v, want unmodelled 501 with empty route", write)
	}
	if write.Seq != 1 || !write.At.Equal(t0) {
		t.Errorf("disabled write seq/at = %d/%v, want 1/%v", write.Seq, write.At, t0)
	}
	if !bytes.Equal(write.Body, postBody) {
		t.Errorf("disabled write body = %q, want %q", write.Body, postBody)
	}
	if write.Header.Get("Authorization") != "" || strings.Contains(fmt.Sprintf("%+v", write.Header), "secret-token") {
		t.Errorf("disabled write recorded credentials: %v", write.Header)
	}

	read := reqs[1]
	if read.Method != http.MethodGet || read.Modelled != true || read.Route != "/repos/Acme/Repo" || read.Status != http.StatusOK {
		t.Errorf("read record = %+v, want modelled 200 with canonical route", read)
	}
	if read.Seq != 2 || len(read.Body) != 0 {
		t.Errorf("read seq/body = %d/%q, want 2/empty", read.Seq, read.Body)
	}

	if tb.hasFailed() {
		t.Fatalf("test failed before cleanup: %v", tb.messagesCopy())
	}
	tb.runCleanups()
	if !tb.hasFailed() {
		t.Fatal("cleanup did not report the unmodelled write")
	}
	joined := strings.Join(tb.messagesCopy(), "\n")
	if !strings.Contains(joined, "POST /repos/acme/repo/test/writes/a/b?phase=1") {
		t.Errorf("cleanup message %q does not name the unmodelled write", joined)
	}
	if strings.Contains(joined, "GET /repos/acme/repo") {
		t.Errorf("cleanup message %q reports the modelled read", joined)
	}
}

// TestWritableRepoFieldsAndWriteGate checks Repo.WriteEnabled and Repo.Remote
// storage, EnableWrites/DisableWrites/WritesEnabled and absent-project behavior.
func TestWritableRepoFieldsAndWriteGate(t *testing.T) {
	t.Parallel()

	bridge := &testRemoteBridge{heads: map[string]string{"main": "abc"}}
	var _ RemoteBridge = bridge
	var _ RemoteComparer = testRemoteComparer{}
	var _ RefUpdateFailure = testRefUpdateFailure{}

	s := New(t, nil)
	s.SetRepo("Acme/Repo", Repo{ID: 7, DefaultBranch: "develop", WriteEnabled: true, Remote: bridge})
	s.SetIssue("acme/repo", Issue{Number: 1, Title: "keep"})

	if !s.WritesEnabled("acme/repo") || !s.WritesEnabled("ACME/REPO") {
		t.Error("WritesEnabled = false for enabled project")
	}
	if s.WritesEnabled("acme/missing") {
		t.Error("WritesEnabled = true for unknown project")
	}
	meta, ok := s.RepoDetails("acme/repo")
	if !ok || meta.ID != 7 || meta.DefaultBranch != "develop" || !meta.WriteEnabled || meta.Remote != bridge {
		t.Errorf("RepoDetails = %+v ok=%v, want stored write settings", meta, ok)
	}

	s.SetRepo("acme/repo", Repo{ID: 7, DefaultBranch: "main"})
	if s.WritesEnabled("acme/repo") {
		t.Error("WritesEnabled stayed true after SetRepo cleared WriteEnabled")
	}
	meta, _ = s.RepoDetails("acme/repo")
	if meta.WriteEnabled || meta.Remote != nil {
		t.Errorf("RepoDetails after clear = %+v, want disabled and nil remote", meta)
	}
	if issues := s.Issues("acme/repo"); len(issues) != 1 || issues[0].Title != "keep" {
		t.Errorf("issues after SetRepo reset = %+v, want preserved issue", issues)
	}

	s.EnableWrites("acme/repo")
	if !s.WritesEnabled("acme/repo") {
		t.Error("EnableWrites did not enable writes")
	}
	s.DisableWrites("acme/repo")
	if s.WritesEnabled("acme/repo") {
		t.Error("DisableWrites did not disable writes")
	}

	s.SetRepo("acme/old", Repo{ID: 9, WriteEnabled: true, Remote: bridge})
	s.Rename("acme/old", "acme/new")
	if !s.WritesEnabled("acme/new") {
		t.Error("Rename did not preserve WriteEnabled")
	}
	if meta, ok := s.RepoDetails("acme/new"); !ok || meta.Remote != bridge {
		t.Errorf("RepoDetails after Rename = %+v ok=%v, want remote preserved", meta, ok)
	}

	tb := newRecordingTB(t)
	rs := New(tb, nil)
	if callAndWait(func() { rs.EnableWrites("acme/missing") }) {
		t.Fatal("EnableWrites on missing project returned normally")
	}
	if !tb.hasFailed() {
		t.Fatal("EnableWrites on missing project did not fail the test")
	}
	if joined := strings.Join(tb.messagesCopy(), "\n"); !strings.Contains(joined, "EnableWrites") || !strings.Contains(joined, "acme/missing") {
		t.Errorf("EnableWrites failure %q does not name method and project", joined)
	}
	if callAndWait(func() { rs.DisableWrites("acme/missing") }) == false {
		t.Fatal("DisableWrites on missing project did not return normally")
	}
	rs.WritesEnabled("acme/missing")
	if failuresBefore := len(tb.messagesCopy()); failuresBefore != 1 {
		t.Errorf("unknown project calls added failures: %v", tb.messagesCopy())
	}
	tb.runCleanups()
}

// TestWritablePerProjectIsolation checks that enabling writes on one project
// does not model writes for another and that DisableWrites restores read-only
// behavior without changing reads.
func TestWritablePerProjectIsolation(t *testing.T) {
	t.Parallel()

	tb := newRecordingTB(t)
	clk := newTestClock(time.Date(2026, 10, 12, 1, 2, 3, 0, time.UTC))
	s := New(tb, clk.Now)
	s.SetRepo("acme/one", Repo{ID: 1})
	s.SetRepo("acme/two", Repo{ID: 2})
	s.EnableWrites("acme/one")

	var calls atomic.Int32
	s.writeRoute(http.MethodPost, "/test/mutate", func(r *repository, req *http.Request) reply {
		calls.Add(1)
		body, _ := io.ReadAll(req.Body)
		return reply{Status: http.StatusCreated, Body: map[string]string{"repo": r.name, "body": string(body)}}
	})

	resp, body := doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/one/test/mutate?case=one", []byte("one-body"), nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("enabled project write status = %d, want 201 (body %s)", resp.StatusCode, body)
	}
	var got map[string]string
	if err := json.Unmarshal(body, &got); err != nil || got["repo"] != "acme/one" || got["body"] != "one-body" {
		t.Fatalf("enabled project write body = %s err %v, want echoed acme/one", body, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("handler calls after enabled write = %d, want 1", calls.Load())
	}

	resp, body = doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/two/test/mutate?case=two-disabled", []byte("two-body"), nil)
	if resp.StatusCode != http.StatusNotImplemented {
		t.Fatalf("disabled project write status = %d, want 501 (body %s)", resp.StatusCode, body)
	}
	if calls.Load() != 1 {
		t.Fatalf("disabled project write ran handler: calls = %d, want 1", calls.Load())
	}

	for _, project := range []string{"acme/one", "acme/two"} {
		resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/"+project, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200 (body %s)", project, resp.StatusCode, body)
		}
	}

	s.DisableWrites("acme/one")
	resp, body = doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/one/test/mutate?case=one-disabled", []byte("one-body-disabled"), nil)
	if resp.StatusCode != http.StatusNotImplemented {
		t.Fatalf("disabled project write after DisableWrites status = %d, want 501 (body %s)", resp.StatusCode, body)
	}
	s.EnableWrites("acme/two")
	resp, body = doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/two/test/mutate?case=two-enabled", []byte("two-body-enabled"), nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("newly enabled project write status = %d, want 201 (body %s)", resp.StatusCode, body)
	}
	if calls.Load() != 2 {
		t.Fatalf("handler calls after isolation checks = %d, want 2", calls.Load())
	}

	reqs := s.Requests()
	if len(reqs) != 6 {
		t.Fatalf("recorded %d requests, want 6", len(reqs))
	}
	want := []struct {
		method, route, query, body string
		modelled                   bool
		status                     int
	}{
		{http.MethodPost, "/repos/acme/one/test/mutate", "case=one", "one-body", true, http.StatusCreated},
		{http.MethodPost, "", "case=two-disabled", "two-body", false, http.StatusNotImplemented},
		{http.MethodGet, "/repos/acme/one", "", "", true, http.StatusOK},
		{http.MethodGet, "/repos/acme/two", "", "", true, http.StatusOK},
		{http.MethodPost, "", "case=one-disabled", "one-body-disabled", false, http.StatusNotImplemented},
		{http.MethodPost, "/repos/acme/two/test/mutate", "case=two-enabled", "two-body-enabled", true, http.StatusCreated},
	}
	for i, wantReq := range want {
		req := reqs[i]
		if req.Method != wantReq.method || req.Query != wantReq.query || req.Modelled != wantReq.modelled ||
			req.Route != wantReq.route || req.Status != wantReq.status || string(req.Body) != wantReq.body {
			t.Errorf("request %d = %+v, want method %s query %q modelled %t route %q status %d body %q",
				i, req, wantReq.method, wantReq.query, wantReq.modelled, wantReq.route, wantReq.status, wantReq.body)
		}
		if req.Seq != i+1 {
			t.Errorf("request %d seq = %d, want %d", i, req.Seq, i+1)
		}
	}

	tb.runCleanups()
	if !tb.hasFailed() {
		t.Fatal("cleanup did not report disabled-project writes")
	}
	joined := strings.Join(tb.messagesCopy(), "\n")
	for _, wantLine := range []string{
		"POST /repos/acme/two/test/mutate?case=two-disabled",
		"POST /repos/acme/one/test/mutate?case=one-disabled",
	} {
		if !strings.Contains(joined, wantLine) {
			t.Errorf("cleanup message %q lacks %q", joined, wantLine)
		}
	}
	for _, unwanted := range []string{"case=one ", "case=two-enabled", "GET "} {
		if strings.Contains(joined, unwanted) {
			t.Errorf("cleanup message %q unexpectedly includes %q", joined, unwanted)
		}
	}
}

// TestWritableRequestRecordingBodyRoute checks body capture, canonical routes
// for project names, repository ids, wildcards and custom templates, request
// copies and read route recording.
func TestWritableRequestRecordingBodyRoute(t *testing.T) {
	t.Parallel()

	t0 := time.Date(2026, 10, 13, 4, 5, 6, 0, time.UTC)
	clk := newTestClock(t0)
	s := New(t, clk.Now)
	s.SetRepo("Acme/Camel", Repo{ID: 42, WriteEnabled: true})

	echo := func(r *repository, req *http.Request) reply {
		body, _ := io.ReadAll(req.Body)
		return reply{Status: http.StatusCreated, Body: map[string]string{
			"name": req.PathValue("name"),
			"body": string(body),
		}}
	}
	s.writeRoute(http.MethodPost, "/test/body/{name...}", echo)
	s.writeRoute(http.MethodPatch, "/test/patch", echo)
	s.route("/test/read/{item}", func(r *repository, req *http.Request) reply {
		return reply{Body: map[string]string{"item": req.PathValue("item")}}
	})
	s.routeWithCanonical(http.MethodGet, "/compare/{range}", "/compare/{base}...{head}", func(r *repository, req *http.Request) reply {
		return reply{Body: map[string]string{"range": req.PathValue("range")}}
	})

	postBody := []byte("payload-1")
	resp, body := doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/camel/test/body/topic/one?q=1&q=2", postBody, map[string]string{
		"Authorization": "Bearer secret-token",
		"Content-Type":  "application/json",
		"X-Test":        "one",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST status = %d, want 201 (body %s)", resp.StatusCode, body)
	}
	var echoed map[string]string
	if err := json.Unmarshal(body, &echoed); err != nil || echoed["name"] != "topic/one" || echoed["body"] != "payload-1" {
		t.Fatalf("POST body = %s err %v, want handler to read name and body", body, err)
	}

	patchBody := []byte(`{"closed":true}`)
	resp, body = doBodyRequest(t, nil, http.MethodPatch, s.URL()+"/repositories/42/test/patch?verbose=true", patchBody, map[string]string{
		"Content-Type": "application/json",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("PATCH status = %d, want 201 (body %s)", resp.StatusCode, body)
	}
	echoed = nil
	if err := json.Unmarshal(body, &echoed); err != nil || echoed["body"] != string(patchBody) {
		t.Fatalf("PATCH body = %s err %v, want handler to read body", body, err)
	}

	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/ACME/CAMEL/test/read/thing", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET read status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/camel/compare/main...topic", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET compare status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	echoed = nil
	if err := json.Unmarshal(body, &echoed); err != nil || echoed["range"] != "main...topic" {
		t.Fatalf("compare body = %s err %v, want range main...topic", body, err)
	}

	reqs := s.Requests()
	if len(reqs) != 4 {
		t.Fatalf("recorded %d requests, want 4", len(reqs))
	}
	if got := reqs[0]; got.Method != http.MethodPost || got.Path != "/repos/acme/camel/test/body/topic/one" ||
		got.Query != "q=1&q=2" || got.Status != http.StatusCreated || !got.Modelled || got.Seq != 1 ||
		got.Route != "/repos/Acme/Camel/test/body/{name}" || !got.At.Equal(t0) || !bytes.Equal(got.Body, postBody) {
		t.Errorf("POST record = %+v, want canonical route and body", got)
	}
	if reqs[0].Header.Get("X-Test") != "one" || reqs[0].Header.Get("Authorization") != "" || strings.Contains(fmt.Sprintf("%+v", reqs[0].Header), "secret-token") {
		t.Errorf("POST headers = %v, want X-Test without credentials", reqs[0].Header)
	}
	if got := reqs[1]; got.Method != http.MethodPatch || got.Path != "/repositories/42/test/patch" || got.Query != "verbose=true" ||
		got.Status != http.StatusCreated || !got.Modelled || got.Seq != 2 ||
		got.Route != "/repos/Acme/Camel/test/patch" || !bytes.Equal(got.Body, patchBody) {
		t.Errorf("PATCH record = %+v, want id route canonicalized to project", got)
	}
	if got := reqs[2]; got.Method != http.MethodGet || got.Status != http.StatusOK || !got.Modelled || got.Seq != 3 ||
		got.Route != "/repos/Acme/Camel/test/read/{item}" || len(got.Body) != 0 {
		t.Errorf("GET read record = %+v, want canonical route and empty body", got)
	}
	if got := reqs[3]; got.Method != http.MethodGet || got.Status != http.StatusOK || !got.Modelled || got.Seq != 4 ||
		got.Route != "/repos/Acme/Camel/compare/{base}...{head}" || len(got.Body) != 0 {
		t.Errorf("GET compare record = %+v, want custom canonical route", got)
	}

	reqs[0].Body[0] = 'X'
	reqs[0].Route = "changed"
	reqs[0].Header.Set("X-Test", "changed")
	fresh := s.Requests()[0]
	if !bytes.Equal(fresh.Body, postBody) || fresh.Route != "/repos/Acme/Camel/test/body/{name}" || fresh.Header.Get("X-Test") != "one" {
		t.Errorf("Requests copy mutation leaked: %+v", fresh)
	}
}

// TestWritableFaultInteraction checks that legacy Fail faults answer matching
// writes before handler side effects and expire by Times.
func TestWritableFaultInteraction(t *testing.T) {
	t.Parallel()

	t0 := time.Date(2026, 10, 14, 7, 8, 9, 0, time.UTC)
	clk := newTestClock(t0)
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 1, WriteEnabled: true})

	var calls atomic.Int32
	s.writeRoute(http.MethodPost, "/test/action", func(r *repository, req *http.Request) reply {
		n := calls.Add(1)
		body, _ := io.ReadAll(req.Body)
		return reply{Status: http.StatusCreated, Body: map[string]any{"n": n, "body": string(body)}}
	})

	s.Fail(Fault{Kind: "auth"})
	resp, body := doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/repo/test/action", []byte("a"), nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("auth fault write status = %d, want 401 (body %s)", resp.StatusCode, body)
	}
	if calls.Load() != 0 {
		t.Fatalf("auth fault write ran handler: calls = %d", calls.Load())
	}

	s.Fail(Fault{})
	resp, body = doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/repo/test/action", []byte("b"), nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("write after fault clear status = %d, want 201 (body %s)", resp.StatusCode, body)
	}
	if calls.Load() != 1 {
		t.Fatalf("write after fault clear calls = %d, want 1", calls.Load())
	}

	s.Fail(Fault{Kind: "server-error", Path: "/repos/acme/repo", Times: 1})
	resp, body = doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/repo/test/action", []byte("c"), nil)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("server-error fault write status = %d, want 502 (body %s)", resp.StatusCode, body)
	}
	if calls.Load() != 1 {
		t.Fatalf("server-error fault write ran handler: calls = %d", calls.Load())
	}
	resp, body = doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/repo/test/action", []byte("d"), nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("write after Times fault status = %d, want 201 (body %s)", resp.StatusCode, body)
	}
	if calls.Load() != 2 {
		t.Fatalf("write after Times fault calls = %d, want 2", calls.Load())
	}

	s.Fail(Fault{Kind: "rate-limit", RetryAfter: time.Minute})
	resp, body = doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/repo/test/action", []byte("e"), nil)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("rate-limit fault write status = %d, want 429 (body %s)", resp.StatusCode, body)
	}
	if got := resp.Header.Get("Retry-After"); got != "60" {
		t.Errorf("rate-limit fault Retry-After = %q, want 60", got)
	}
	if calls.Load() != 2 {
		t.Fatalf("rate-limit fault write ran handler: calls = %d", calls.Load())
	}
	s.Fail(Fault{})

	bodies := []string{"a", "b", "c", "d", "e"}
	statuses := []int{http.StatusUnauthorized, http.StatusCreated, http.StatusBadGateway, http.StatusCreated, http.StatusTooManyRequests}
	reqs := s.Requests()
	if len(reqs) != len(bodies) {
		t.Fatalf("recorded %d requests, want %d", len(reqs), len(bodies))
	}
	for i, req := range reqs {
		if req.Method != http.MethodPost || req.Status != statuses[i] || !req.Modelled ||
			req.Route != "/repos/acme/repo/test/action" || req.Seq != i+1 || string(req.Body) != bodies[i] {
			t.Errorf("request %d = %+v, want modelled status %d body %q route", i, req, statuses[i], bodies[i])
		}
		if !req.At.Equal(t0) {
			t.Errorf("request %d at = %v, want %v", i, req.At, t0)
		}
	}
}

// TestWritableDisabledWriteIgnoresActiveFault checks that an unmodelled write
// does not run the handler or consume the active fault.
func TestWritableDisabledWriteIgnoresActiveFault(t *testing.T) {
	t.Parallel()

	tb := newRecordingTB(t)
	s := New(tb, nil)
	s.SetRepo("acme/repo", Repo{ID: 1})

	var calls atomic.Int32
	s.writeRoute(http.MethodPost, "/test/action", func(r *repository, req *http.Request) reply {
		n := calls.Add(1)
		return reply{Status: http.StatusCreated, Body: map[string]int{"n": int(n)}}
	})
	s.Fail(Fault{Kind: "server-error", Times: 1})

	resp, body := doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/repo/test/action?phase=disabled", []byte("a"), nil)
	if resp.StatusCode != http.StatusNotImplemented {
		t.Fatalf("disabled write with fault status = %d, want 501 (body %s)", resp.StatusCode, body)
	}
	if calls.Load() != 0 {
		t.Fatalf("disabled write with fault ran handler: calls = %d", calls.Load())
	}

	s.EnableWrites("acme/repo")
	resp, body = doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/repo/test/action?phase=enabled-fault", []byte("b"), nil)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("enabled write with active fault status = %d, want 502 (body %s)", resp.StatusCode, body)
	}
	if calls.Load() != 0 {
		t.Fatalf("faulted enabled write ran handler: calls = %d", calls.Load())
	}
	resp, body = doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/repo/test/action?phase=enabled-ok", []byte("c"), nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("enabled write after Times fault status = %d, want 201 (body %s)", resp.StatusCode, body)
	}
	if calls.Load() != 1 {
		t.Fatalf("handler calls after enabled write = %d, want 1", calls.Load())
	}

	reqs := s.Requests()
	if len(reqs) != 3 {
		t.Fatalf("recorded %d requests, want 3", len(reqs))
	}
	if reqs[0].Modelled || reqs[0].Route != "" || reqs[0].Status != http.StatusNotImplemented || string(reqs[0].Body) != "a" {
		t.Errorf("disabled write record = %+v, want unmodelled 501 body a", reqs[0])
	}
	if !reqs[1].Modelled || reqs[1].Route != "/repos/acme/repo/test/action" || reqs[1].Status != http.StatusBadGateway || string(reqs[1].Body) != "b" {
		t.Errorf("faulted enabled write record = %+v, want modelled 502 body b", reqs[1])
	}
	if !reqs[2].Modelled || reqs[2].Status != http.StatusCreated || string(reqs[2].Body) != "c" {
		t.Errorf("succeeding enabled write record = %+v, want modelled 201 body c", reqs[2])
	}

	tb.runCleanups()
	if !tb.hasFailed() {
		t.Fatal("cleanup did not report disabled write")
	}
	joined := strings.Join(tb.messagesCopy(), "\n")
	if !strings.Contains(joined, "POST /repos/acme/repo/test/action?phase=disabled") {
		t.Errorf("cleanup message %q lacks disabled write", joined)
	}
	for _, unwanted := range []string{"enabled-fault", "enabled-ok"} {
		if strings.Contains(joined, unwanted) {
			t.Errorf("cleanup message %q includes modelled write %q", joined, unwanted)
		}
	}
}

// TestWritableRejectionsDoNotRunHandler checks that missing credentials,
// missing User-Agent and disabled writes reject before handler side effects.
func TestWritableRejectionsDoNotRunHandler(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/priv", Repo{ID: 1, Private: true, WriteEnabled: true})

	var calls atomic.Int32
	s.writeRoute(http.MethodPost, "/test/act", func(r *repository, req *http.Request) reply {
		n := calls.Add(1)
		return reply{Status: http.StatusCreated, Body: map[string]int{"n": int(n)}}
	})

	resp, body := doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/priv/test/act", []byte("one"), nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("private write without credentials status = %d, want 404 (body %s)", resp.StatusCode, body)
	}
	if calls.Load() != 0 {
		t.Fatalf("private write ran handler: calls = %d", calls.Load())
	}

	resp, body = doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/priv/test/act", []byte("two"), map[string]string{
		"Authorization": "Bearer test",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("private write with credentials status = %d, want 201 (body %s)", resp.StatusCode, body)
	}
	if calls.Load() != 1 {
		t.Fatalf("private write with credentials calls = %d, want 1", calls.Load())
	}

	resp, body = doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/priv/test/act", []byte("three"), map[string]string{
		"Authorization": "Bearer test",
		"User-Agent":    "",
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("write without User-Agent status = %d, want 403 (body %s)", resp.StatusCode, body)
	}
	if calls.Load() != 1 {
		t.Fatalf("write without User-Agent ran handler: calls = %d", calls.Load())
	}

	reqs := s.Requests()
	if len(reqs) != 3 {
		t.Fatalf("recorded %d requests, want 3", len(reqs))
	}
	wantStatuses := []int{http.StatusNotFound, http.StatusCreated, http.StatusForbidden}
	for i, req := range reqs {
		if req.Status != wantStatuses[i] || !req.Modelled || req.Route != "/repos/acme/priv/test/act" ||
			req.Seq != i+1 || req.Body == nil {
			t.Errorf("request %d = %+v, want modelled status %d route and body", i, req, wantStatuses[i])
		}
	}
}

// TestWritableUnknownProjectAndMethod checks unknown projects, unknown ids and
// unregistered methods stay unmodelled 501 and are reported at cleanup.
func TestWritableUnknownProjectAndMethod(t *testing.T) {
	t.Parallel()

	tb := newRecordingTB(t)
	s := New(tb, nil)
	s.SetRepo("acme/repo", Repo{ID: 1, WriteEnabled: true})

	var calls atomic.Int32
	s.writeRoute(http.MethodPost, "/test/act", func(r *repository, req *http.Request) reply {
		calls.Add(1)
		return reply{Status: http.StatusCreated, Body: map[string]string{"ok": "yes"}}
	})
	s.writeRoute(http.MethodDelete, "/test/gone/{id}", func(r *repository, req *http.Request) reply {
		calls.Add(1)
		return reply{Body: map[string]string{"id": req.PathValue("id")}}
	})

	cases := []struct {
		method, path, query string
	}{
		{http.MethodPost, "/repos/acme/missing/test/act", "case=unknown-project"},
		{http.MethodPost, "/repositories/999/test/act", "case=unknown-id"},
		{http.MethodDelete, "/repos/acme/repo/test/act", "case=wrong-method"},
		{http.MethodGet, "/repos/acme/repo/test/act", "case=get-on-write-only"},
		{http.MethodHead, "/repos/acme/repo", ""},
		{http.MethodPost, "/repos/acme/repo/test/unknown", "case=unknown-route"},
	}
	for _, tc := range cases {
		rawURL := s.URL() + tc.path
		if tc.query != "" {
			rawURL += "?" + tc.query
		}
		resp, body := doBodyRequest(t, nil, tc.method, rawURL, []byte("payload-"+tc.method), nil)
		if resp.StatusCode != http.StatusNotImplemented {
			t.Errorf("%s %s status = %d, want 501 (body %s)", tc.method, tc.path, resp.StatusCode, body)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("unmodelled requests ran handler %d times", calls.Load())
	}

	resp, body := request(t, nil, http.MethodDelete, s.URL()+"/repos/acme/repo/test/gone/7", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("registered DELETE status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	if calls.Load() != 1 {
		t.Fatalf("registered DELETE handler calls = %d, want 1", calls.Load())
	}

	reqs := s.Requests()
	if len(reqs) != len(cases)+1 {
		t.Fatalf("recorded %d requests, want %d", len(reqs), len(cases)+1)
	}
	for i, tc := range cases {
		req := reqs[i]
		if req.Method != tc.method || req.Path != tc.path || req.Query != tc.query ||
			req.Modelled || req.Route != "" || req.Status != http.StatusNotImplemented || req.Seq != i+1 {
			t.Errorf("unmodelled request %d = %+v, want %s %s?%s unmodelled 501", i, req, tc.method, tc.path, tc.query)
		}
	}
	last := reqs[len(cases)]
	if last.Method != http.MethodDelete || !last.Modelled || last.Route != "/repos/acme/repo/test/gone/{id}" ||
		last.Status != http.StatusOK || last.Seq != len(cases)+1 {
		t.Errorf("registered DELETE record = %+v, want modelled canonical route", last)
	}

	tb.runCleanups()
	if !tb.hasFailed() {
		t.Fatal("cleanup did not report unmodelled requests")
	}
	joined := strings.Join(tb.messagesCopy(), "\n")
	for _, tc := range cases {
		want := tc.method + " " + tc.path
		if tc.query != "" {
			want += "?" + tc.query
		}
		if !strings.Contains(joined, want) {
			t.Errorf("cleanup message %q lacks %q", joined, want)
		}
	}
	if strings.Contains(joined, "DELETE /repos/acme/repo/test/gone/7") {
		t.Errorf("cleanup message %q reports modelled DELETE", joined)
	}
}

// TestWritableConcurrentRequests checks concurrent writes record every request
// with unique sequences and isolated bodies while the write gate is read.
func TestWritableConcurrentRequests(t *testing.T) {
	t.Parallel()

	t0 := time.Date(2026, 10, 15, 16, 17, 18, 0, time.UTC)
	clk := newTestClock(t0)
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 1, WriteEnabled: true})
	s.writeRoute(http.MethodPost, "/test/echo/{id}", func(r *repository, req *http.Request) reply {
		body, _ := io.ReadAll(req.Body)
		return reply{Body: map[string]string{"id": req.PathValue("id"), "body": string(body)}}
	})

	const count = 40
	var wg sync.WaitGroup
	errs := make(chan string, count)
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := strconv.Itoa(i)
			body := fmt.Sprintf("body-%02d", i)
			rawURL := fmt.Sprintf("%s/repos/acme/repo/test/echo/%s?n=%s", s.URL(), id, id)
			req, err := http.NewRequest(http.MethodPost, rawURL, bytes.NewReader([]byte(body)))
			if err != nil {
				errs <- fmt.Sprintf("new request %d: %v", i, err)
				return
			}
			req.Header.Set("User-Agent", "fakegithub-test")
			resp, err := testClient.Do(req)
			if err != nil {
				errs <- fmt.Sprintf("write %d: %v", i, err)
				return
			}
			data, readErr := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if readErr != nil {
				errs <- fmt.Sprintf("read %d body: %v", i, readErr)
				return
			}
			if resp.StatusCode != http.StatusOK {
				errs <- fmt.Sprintf("write %d status = %d body %s", i, resp.StatusCode, data)
				return
			}
			var got map[string]string
			if err := json.Unmarshal(data, &got); err != nil || got["id"] != id || got["body"] != body {
				errs <- fmt.Sprintf("write %d response = %s err %v", i, data, err)
			}
		}(i)
	}
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				s.EnableWrites("acme/repo")
				if !s.WritesEnabled("acme/repo") {
					errs <- "WritesEnabled became false"
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}

	reqs := s.Requests()
	if len(reqs) != count {
		t.Fatalf("recorded %d requests, want %d", len(reqs), count)
	}
	seen := map[int]bool{}
	for i, req := range reqs {
		if req.Seq < 1 || req.Seq > count || seen[req.Seq] {
			t.Errorf("request %d seq = %d, want unique 1..%d", i, req.Seq, count)
		}
		seen[req.Seq] = true
		if req.Method != http.MethodPost || !req.Modelled || req.Status != http.StatusOK ||
			req.Route != "/repos/acme/repo/test/echo/{id}" || !req.At.Equal(t0) {
			t.Errorf("request %d = %+v, want modelled POST 200 canonical route", i, req)
		}
		id := strings.TrimPrefix(req.Path, "/repos/acme/repo/test/echo/")
		if id == req.Path || req.Query != "n="+id {
			t.Errorf("request %d path/query = %q/%q, want echo id %q", i, req.Path, req.Query, id)
			continue
		}
		index, err := strconv.Atoi(id)
		if err != nil {
			t.Errorf("request %d path id %q: %v", i, id, err)
			continue
		}
		wantBody := fmt.Sprintf("body-%02d", index)
		if string(req.Body) != wantBody {
			t.Errorf("request %d body = %q, want %q", i, req.Body, wantBody)
		}
	}
}
