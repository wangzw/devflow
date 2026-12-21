package fakegithub

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

type pullTestPull struct {
	Number  int    `json:"number"`
	State   string `json:"state"`
	Title   string `json:"title"`
	Body    string `json:"body"`
	URL     string `json:"url"`
	HTMLURL string `json:"html_url"`
	Head    struct {
		Ref   string `json:"ref"`
		SHA   string `json:"sha"`
		Label string `json:"label"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
}

func decodePullTestPull(t *testing.T, body []byte) pullTestPull {
	t.Helper()
	var out pullTestPull
	decodeRefTestJSON(t, body, &out)
	return out
}

func TestPullWriteLifecycleAndFilters(t *testing.T) {
	t.Parallel()

	t0 := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	clk := newTestClock(t0)
	bridge := newRefTestBridge(map[string]string{
		"main": "base-sha",
		"b1":   "b1-sha",
		"b2":   "b2-sha",
		"b3":   "b3-sha",
	})
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 10, WriteEnabled: true, Remote: bridge})
	headers := map[string]string{
		"Authorization": "Bearer secret-token",
		"Content-Type":  "application/json",
	}
	firstBody := []byte(`{"title":"first pull","body":"first description","head":"b1","base":"main"}`)

	resp, body := doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/repo/pulls", firstBody, headers)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST pull status = %d, want 201 (body %s)", resp.StatusCode, body)
	}
	first := decodePullTestPull(t, body)
	if first.Number != 1 || first.State != "open" || first.Title != "first pull" || first.Body != "first description" {
		t.Errorf("first pull = %+v", first)
	}
	if first.Head.Ref != "b1" || first.Head.SHA != "b1-sha" || first.Head.Label != "acme:b1" || first.Base.Ref != "main" {
		t.Errorf("first pull refs = %+v", first)
	}
	if first.URL != s.URL()+"/repos/acme/repo/pulls/1" || first.HTMLURL != s.URL()+"/acme/repo/pull/1" {
		t.Errorf("first pull urls = %q %q", first.URL, first.HTMLURL)
	}
	stored := s.PullRequests("acme/repo")
	if len(stored) != 1 {
		t.Fatalf("stored pulls = %+v, want 1", stored)
	}
	if stored[0].Number != 1 || stored[0].Title != "first pull" || stored[0].Body != "first description" ||
		stored[0].Head != "b1" || stored[0].HeadSHA != "b1-sha" || stored[0].Base != "main" ||
		stored[0].State != "open" || !stored[0].CreatedAt.Equal(t0) || !stored[0].UpdatedAt.Equal(t0) {
		t.Errorf("stored first pull = %+v", stored[0])
	}

	resp, body = doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/repo/pulls", firstBody, headers)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("duplicate POST pull status = %d, want 422 (body %s)", resp.StatusCode, body)
	}
	requireRefTestError(t, body, "PullRequest", "already_exists")
	if got := s.PullRequests("acme/repo"); len(got) != 1 {
		t.Fatalf("duplicate POST changed stored pulls: %+v", got)
	}

	resp, body = doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/repo/pulls",
		[]byte(`{"title":"second pull","head":"acme:b2","base":"main"}`), headers)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST second pull status = %d, want 201 (body %s)", resp.StatusCode, body)
	}
	second := decodePullTestPull(t, body)
	if second.Number != 2 || second.Head.Ref != "b2" || second.Head.SHA != "b2-sha" || second.Head.Label != "acme:b2" {
		t.Errorf("second pull = %+v", second)
	}

	resp, body = doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/repo/pulls",
		[]byte(`{"title":"third pull","head":"b3","base":"main"}`), headers)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST third pull status = %d, want 201 (body %s)", resp.StatusCode, body)
	}
	third := decodePullTestPull(t, body)
	if third.Number != 3 || third.Head.Ref != "b3" || third.Head.SHA != "b3-sha" {
		t.Errorf("third pull = %+v", third)
	}

	rejectCases := []struct {
		name                                           string
		body                                           string
		wantResource, wantCode, wantField, wantMessage string
	}{
		{name: "missing head branch", body: `{"title":"x","head":"absent","base":"main"}`, wantResource: "PullRequest", wantCode: "invalid", wantField: "head", wantMessage: "absent"},
		{name: "missing base branch", body: `{"title":"x","head":"b1","base":"absent-base"}`, wantResource: "PullRequest", wantCode: "invalid", wantField: "base", wantMessage: "absent-base"},
		{name: "foreign head owner", body: `{"title":"x","head":"other:b1","base":"main"}`, wantResource: "PullRequest", wantCode: "invalid", wantField: "head", wantMessage: "head repository does not match"},
		{name: "missing fields", body: `{"title":"x","head":"","base":"main"}`, wantResource: "PullRequest", wantCode: "invalid", wantMessage: "head and base are required"},
		{name: "invalid json", body: `{`, wantResource: "PullRequest", wantCode: "invalid", wantMessage: "request body must be valid JSON"},
	}
	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			caseResp, caseBody := doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/repo/pulls", []byte(tc.body), headers)
			if caseResp.StatusCode != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d, want 422 (body %s)", caseResp.StatusCode, caseBody)
			}
			errBody := requireRefTestError(t, caseBody, tc.wantResource, tc.wantCode)
			if !strings.Contains(errBody.Message, tc.wantMessage) && !strings.Contains(string(caseBody), tc.wantMessage) {
				t.Errorf("error body %s lacks %q", caseBody, tc.wantMessage)
			}
			if tc.wantField != "" {
				found := false
				for _, item := range errBody.Errors {
					if item.Field == tc.wantField && strings.Contains(item.Message, tc.wantMessage) {
						found = true
					}
				}
				if !found {
					t.Errorf("errors %s lack field %q message %q", caseBody, tc.wantField, tc.wantMessage)
				}
			}
		})
	}
	if got := s.PullRequests("acme/repo"); len(got) != 3 {
		t.Fatalf("rejected POSTs changed stored pulls: %+v", got)
	}

	s.SetRepo("acme/no-remote", Repo{ID: 11, WriteEnabled: true})
	resp, body = doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/no-remote/pulls",
		[]byte(`{"title":"x","head":"b1","base":"main"}`), headers)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("POST pull without remote status = %d, want 422 (body %s)", resp.StatusCode, body)
	}
	requireRefTestError(t, body, "PullRequest", "invalid")

	listCases := []struct {
		query string
		want  []int
	}{
		{query: "head=acme:b1&state=open", want: []int{1}},
		{query: "head=acme:absent&state=open", want: []int{}},
		{query: "head=other:b1&state=open", want: []int{}},
		{query: "head=acme:b1&state=closed", want: []int{}},
		{query: "state=all&sort=created&direction=asc", want: []int{1, 2, 3}},
	}
	for _, tc := range listCases {
		t.Run("list "+tc.query, func(t *testing.T) {
			listResp, listBody := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/pulls?"+tc.query, nil)
			if listResp.StatusCode != http.StatusOK {
				t.Fatalf("status = %d, want 200 (body %s)", listResp.StatusCode, listBody)
			}
			items := decodePullsArray(t, tc.query, listBody)
			got := pullsNumbers(t, tc.query, items)
			if !slices.Equal(got, tc.want) {
				t.Errorf("numbers = %v, want %v", got, tc.want)
			}
			if len(items) > 0 && tc.query == "head=acme:b1&state=open" {
				assertPullsFields(t, "filtered pull", items[0], "number", "title", "state", "created_at", "updated_at", "head", "base")
			}
		})
	}

	closeAt := t0.Add(time.Hour)
	clk.Set(closeAt)
	closeBody := []byte(`{"state":"closed"}`)
	resp, body = doBodyRequest(t, nil, http.MethodPatch, s.URL()+"/repos/acme/repo/pulls/1", closeBody, headers)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH close status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	closed := decodePullTestPull(t, body)
	if closed.Number != 1 || closed.State != "closed" || closed.Head.SHA != "b1-sha" {
		t.Errorf("closed pull = %+v", closed)
	}
	stored = s.PullRequests("acme/repo")
	if stored[0].State != "closed" || !stored[0].CreatedAt.Equal(t0) || !stored[0].UpdatedAt.Equal(closeAt) {
		t.Errorf("stored closed pull = %+v", stored[0])
	}

	resp, body = doBodyRequest(t, nil, http.MethodPatch, s.URL()+"/repos/acme/repo/pulls/2", []byte(`{}`), headers)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH no-op status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	if got := decodePullTestPull(t, body); got.Number != 2 || got.State != "open" {
		t.Errorf("PATCH no-op response = %+v", got)
	}

	for _, tc := range []struct {
		name       string
		number     string
		body       string
		wantStatus int
		wantCode   string
	}{
		{name: "missing pull", number: "999", body: `{"state":"closed"}`, wantStatus: http.StatusNotFound},
		{name: "non numeric", number: "not-a-number", body: `{"state":"closed"}`, wantStatus: http.StatusNotFound},
		{name: "invalid state", number: "2", body: `{"state":"merged"}`, wantStatus: http.StatusUnprocessableEntity, wantCode: "invalid"},
		{name: "invalid json", number: "2", body: `{`, wantStatus: http.StatusUnprocessableEntity, wantCode: "invalid"},
	} {
		t.Run("patch "+tc.name, func(t *testing.T) {
			patchResp, patchBody := doBodyRequest(t, nil, http.MethodPatch, s.URL()+"/repos/acme/repo/pulls/"+tc.number, []byte(tc.body), headers)
			if patchResp.StatusCode != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body %s)", patchResp.StatusCode, tc.wantStatus, patchBody)
			}
			if tc.wantCode != "" {
				requireRefTestError(t, patchBody, "PullRequest", tc.wantCode)
			} else {
				decodeRefTestError(t, patchBody)
			}
		})
	}

	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/pulls?head=acme:b1&state=open", nil)
	if resp.StatusCode != http.StatusOK || strings.TrimSpace(string(body)) != "[]" {
		t.Errorf("open pulls after close status=%d body=%s, want []", resp.StatusCode, body)
	}
	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/pulls?head=acme:b1&state=closed", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("closed pulls after close status = %d (body %s)", resp.StatusCode, body)
	}
	if got := pullsNumbers(t, "closed pulls", decodePullsArray(t, "closed pulls", body)); !slices.Equal(got, []int{1}) {
		t.Errorf("closed pulls numbers = %v, want [1]", got)
	}

	resp, body = doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/repo/pulls", firstBody, headers)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST recreated pull status = %d, want 201 (body %s)", resp.StatusCode, body)
	}
	recreated := decodePullTestPull(t, body)
	if recreated.Number != 4 || recreated.State != "open" || recreated.Head.SHA != "b1-sha" {
		t.Errorf("recreated pull = %+v, want number 4 open", recreated)
	}

	reqs := s.Requests()
	postRecord := reqs[0]
	if postRecord.Method != http.MethodPost || postRecord.Path != "/repos/acme/repo/pulls" ||
		!postRecord.Modelled || postRecord.Route != "/repos/acme/repo/pulls" ||
		postRecord.Status != http.StatusCreated || !bytes.Equal(postRecord.Body, firstBody) {
		t.Errorf("POST record = %+v, want modelled 201 with canonical route and body", postRecord)
	}
	if postRecord.Header.Get("Content-Type") != "application/json" ||
		postRecord.Header.Get("Authorization") != "" ||
		strings.Contains(strings.Join([]string{postRecord.Header.Get("Authorization")}, ""), "secret-token") {
		t.Errorf("POST headers = %v", postRecord.Header)
	}
	foundClose := false
	for _, req := range reqs {
		if req.Method == http.MethodPatch && req.Path == "/repos/acme/repo/pulls/1" {
			foundClose = true
			if req.Route != "/repos/acme/repo/pulls/{number}" || req.Status != http.StatusOK ||
				!req.Modelled || !bytes.Equal(req.Body, closeBody) {
				t.Errorf("PATCH close record = %+v", req)
			}
		}
	}
	if !foundClose {
		t.Error("PATCH close request not recorded")
	}
}

func TestPullWriteNumbersAvoidExistingIssuesAndPulls(t *testing.T) {
	t.Parallel()

	bridge := newRefTestBridge(map[string]string{"main": "main-sha", "b1": "b1-sha", "b2": "b2-sha"})
	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1, WriteEnabled: true, Remote: bridge})
	s.SetIssue("acme/repo", Issue{Number: 4, Title: "existing issue"})
	s.SetPullRequest("acme/repo", PullRequest{Number: 8, Title: "closed pull", Head: "old", HeadSHA: "old-sha", Base: "main", State: "closed"})

	resp, body := doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/repo/pulls",
		[]byte(`{"title":"new pull","head":"b1","base":"main"}`), map[string]string{"Content-Type": "application/json"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST pull status = %d, want 201 (body %s)", resp.StatusCode, body)
	}
	if got := decodePullTestPull(t, body); got.Number != 9 {
		t.Errorf("created number = %d, want 9 after issue 4 and pull 8", got.Number)
	}
	pulls := s.PullRequests("acme/repo")
	if len(pulls) != 2 || pulls[0].Number != 8 || pulls[1].Number != 9 {
		t.Errorf("stored pulls = %+v, want numbers 8 and 9", pulls)
	}

	resp, body = doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/repo/pulls",
		[]byte(`{"title":"second","head":"b1","base":"absent"}`), map[string]string{"Content-Type": "application/json"})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("missing base pull status = %d, want 422 (body %s)", resp.StatusCode, body)
	}
	resp, body = doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/repo/pulls",
		[]byte(`{"title":"second","head":"b2","base":"main"}`), map[string]string{"Content-Type": "application/json"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("second open pull status = %d, want 201 (body %s)", resp.StatusCode, body)
	}
	if got := decodePullTestPull(t, body); got.Number != 10 {
		t.Errorf("second created number = %d, want 10", got.Number)
	}
}

func TestPullWritePerProjectIsolation(t *testing.T) {
	t.Parallel()

	bridgeOne := newRefTestBridge(map[string]string{"main": "one-main", "b1": "one-b1"})
	bridgeTwo := newRefTestBridge(map[string]string{"main": "two-main", "b1": "two-b1"})
	s := New(t, nil)
	s.SetRepo("acme/one", Repo{ID: 1, WriteEnabled: true, Remote: bridgeOne})
	s.SetRepo("acme/two", Repo{ID: 2, WriteEnabled: true, Remote: bridgeTwo})
	headers := map[string]string{"Content-Type": "application/json"}

	resp, body := doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/one/pulls",
		[]byte(`{"title":"one pull","head":"b1","base":"main"}`), headers)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST one status = %d, want 201 (body %s)", resp.StatusCode, body)
	}
	one := decodePullTestPull(t, body)
	if one.Number != 1 || one.Head.SHA != "one-b1" || one.Head.Label != "acme:b1" {
		t.Errorf("one pull = %+v", one)
	}

	resp, body = doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/two/pulls",
		[]byte(`{"title":"two pull","head":"b1","base":"main"}`), headers)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST two status = %d, want 201 (body %s)", resp.StatusCode, body)
	}
	two := decodePullTestPull(t, body)
	if two.Number != 1 || two.Head.SHA != "two-b1" || two.Title != "two pull" {
		t.Errorf("two pull = %+v", two)
	}

	resp, body = doBodyRequest(t, nil, http.MethodPatch, s.URL()+"/repos/acme/one/pulls/1",
		[]byte(`{"state":"closed"}`), headers)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH one status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	if got := s.PullRequests("acme/one"); len(got) != 1 || got[0].State != "closed" {
		t.Errorf("project one pulls = %+v, want closed", got)
	}
	if got := s.PullRequests("acme/two"); len(got) != 1 || got[0].State != "open" {
		t.Errorf("project two pulls = %+v, want open", got)
	}
	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/two/pulls?head=acme:b1&state=open", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET two open pulls status = %d (body %s)", resp.StatusCode, body)
	}
	if got := pullsNumbers(t, "two open pulls", decodePullsArray(t, "two open pulls", body)); !slices.Equal(got, []int{1}) {
		t.Errorf("two open pulls = %v, want [1]", got)
	}

	t.Run("disabled project remains unmodelled", func(t *testing.T) {
		tb := newRecordingTB(t)
		rbOne := newRefTestBridge(map[string]string{"main": "one-main", "b1": "one-b1"})
		rbTwo := newRefTestBridge(map[string]string{"main": "two-main", "b1": "two-b1"})
		rs := New(tb, nil)
		rs.SetRepo("acme/one", Repo{ID: 1, Remote: rbOne})
		rs.SetRepo("acme/two", Repo{ID: 2, Remote: rbTwo})
		rs.EnableWrites("acme/one")

		resp, body := doBodyRequest(t, nil, http.MethodPost, rs.URL()+"/repos/acme/two/pulls",
			[]byte(`{"title":"two pull","head":"b1","base":"main"}`), headers)
		if resp.StatusCode != http.StatusNotImplemented {
			t.Fatalf("disabled POST status = %d, want 501 (body %s)", resp.StatusCode, body)
		}
		if got := rs.PullRequests("acme/two"); len(got) != 0 {
			t.Errorf("disabled POST stored %+v", got)
		}
		resp, body = doBodyRequest(t, nil, http.MethodPost, rs.URL()+"/repos/acme/one/pulls",
			[]byte(`{"title":"one pull","head":"b1","base":"main"}`), headers)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("enabled POST status = %d, want 201 (body %s)", resp.StatusCode, body)
		}
		if got := rs.PullRequests("acme/one"); len(got) != 1 || got[0].Title != "one pull" {
			t.Errorf("enabled POST stored %+v", got)
		}

		reqs := rs.Requests()
		if len(reqs) != 2 {
			t.Fatalf("recorded %d requests, want 2", len(reqs))
		}
		if reqs[0].Modelled || reqs[0].Status != http.StatusNotImplemented || reqs[0].Route != "" {
			t.Errorf("disabled POST record = %+v, want unmodelled 501", reqs[0])
		}
		if !reqs[1].Modelled || reqs[1].Status != http.StatusCreated || reqs[1].Route != "/repos/acme/one/pulls" {
			t.Errorf("enabled POST record = %+v, want modelled 201", reqs[1])
		}

		if tb.hasFailed() {
			t.Fatalf("test failed before cleanup: %v", tb.messagesCopy())
		}
		tb.runCleanups()
		if !tb.hasFailed() {
			t.Fatal("cleanup did not report unmodelled write")
		}
		if joined := strings.Join(tb.messagesCopy(), "\n"); !strings.Contains(joined, "POST /repos/acme/two/pulls") {
			t.Errorf("cleanup messages %q lack disabled POST", joined)
		}
	})
}

func TestPullWriteFaults(t *testing.T) {
	t.Parallel()

	bridge := newRefTestBridge(map[string]string{"main": "main-sha", "b1": "b1-sha"})
	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1, WriteEnabled: true, Remote: bridge})
	headers := map[string]string{"Content-Type": "application/json"}
	createBody := []byte(`{"title":"pull","head":"b1","base":"main"}`)

	s.Fail(Fault{Kind: "auth"})
	resp, body := doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/repo/pulls", createBody, headers)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("auth fault POST status = %d, want 401 (body %s)", resp.StatusCode, body)
	}
	if got := s.PullRequests("acme/repo"); len(got) != 0 {
		t.Errorf("faulted POST stored %+v", got)
	}

	s.Fail(Fault{})
	resp, body = doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/repo/pulls", createBody, headers)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST after clearing fault status = %d, want 201 (body %s)", resp.StatusCode, body)
	}

	s.Fail(Fault{Kind: "server-error"})
	resp, body = doBodyRequest(t, nil, http.MethodPatch, s.URL()+"/repos/acme/repo/pulls/1",
		[]byte(`{"state":"closed"}`), headers)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("server-error PATCH status = %d, want 502 (body %s)", resp.StatusCode, body)
	}
	if got := s.PullRequests("acme/repo"); len(got) != 1 || got[0].State != "open" {
		t.Errorf("faulted PATCH changed pull: %+v", got)
	}

	s.Fail(Fault{})
	resp, body = doBodyRequest(t, nil, http.MethodPatch, s.URL()+"/repos/acme/repo/pulls/1",
		[]byte(`{"state":"closed"}`), headers)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH after clearing fault status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	if got := s.PullRequests("acme/repo"); len(got) != 1 || got[0].State != "closed" {
		t.Errorf("pull after PATCH = %+v, want closed", got)
	}

	reqs := s.Requests()
	if len(reqs) != 4 {
		t.Fatalf("recorded %d requests, want 4", len(reqs))
	}
	want := []struct {
		method, route string
		status        int
		body          []byte
	}{
		{http.MethodPost, "/repos/acme/repo/pulls", http.StatusUnauthorized, createBody},
		{http.MethodPost, "/repos/acme/repo/pulls", http.StatusCreated, createBody},
		{http.MethodPatch, "/repos/acme/repo/pulls/{number}", http.StatusBadGateway, []byte(`{"state":"closed"}`)},
		{http.MethodPatch, "/repos/acme/repo/pulls/{number}", http.StatusOK, []byte(`{"state":"closed"}`)},
	}
	for i, wantReq := range want {
		req := reqs[i]
		if req.Method != wantReq.method || req.Route != wantReq.route || req.Status != wantReq.status ||
			!req.Modelled || !bytes.Equal(req.Body, wantReq.body) || req.Seq != i+1 {
			t.Errorf("request %d = %+v, want %s %s status %d body %q", i, req, wantReq.method, wantReq.route, wantReq.status, wantReq.body)
		}
	}
}

func TestPullWriteResponseJSONShape(t *testing.T) {
	t.Parallel()

	bridge := newRefTestBridge(map[string]string{"main": "main-sha", "b1": "b1-sha"})
	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1, WriteEnabled: true, Remote: bridge})

	resp, body := doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/repo/pulls",
		[]byte(`{"title":"pull","body":"desc","head":"b1","base":"main"}`), map[string]string{"Content-Type": "application/json"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("status = %d, want 201 (body %s)", resp.StatusCode, body)
	}
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatalf("decode body %s: %v", body, err)
	}
	for _, key := range []string{"number", "state", "title", "body", "url", "html_url", "head", "base"} {
		if _, ok := raw[key]; !ok {
			t.Errorf("created pull JSON lacks %q: %s", key, body)
		}
	}
	head, _ := raw["head"].(map[string]any)
	for _, key := range []string{"ref", "sha", "label"} {
		if _, ok := head[key]; !ok {
			t.Errorf("created pull head lacks %q: %s", key, body)
		}
	}
	base, _ := raw["base"].(map[string]any)
	if _, ok := base["ref"]; !ok {
		t.Errorf("created pull base lacks ref: %s", body)
	}
}
