package fakegithub

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func stringItems(n int) []any {
	out := make([]any, n)
	for i := range out {
		out[i] = fmt.Sprintf("item-%02d", i+1)
	}
	return out
}

func checkLink(t *testing.T, link *url.URL, wantBase string, wantQuery map[string]string) {
	t.Helper()
	gotBase := link.Scheme + "://" + link.Host + link.Path
	if gotBase != wantBase {
		t.Errorf("Link base = %q, want %q", gotBase, wantBase)
	}
	q := link.Query()
	for key, want := range wantQuery {
		if got := q.Get(key); got != want {
			t.Errorf("Link %q query %s = %q, want %q", link, key, got, want)
		}
	}
}

// TestPagination checks list paging, Link relations and the per_page cap.
func TestPagination(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/list", Repo{ID: 55})
	s.route("/test/five", func(r *repository, req *http.Request) reply {
		return reply{List: stringItems(5)}
	})
	s.route("/test/many", func(r *repository, req *http.Request) reply {
		return reply{List: stringItems(150)}
	})
	s.route("/test/wrapped", func(r *repository, req *http.Request) reply {
		return reply{
			List: stringItems(5),
			Wrap: func(page []any, total int) any {
				return map[string]any{"workflow_runs": page, "total_count": total}
			},
		}
	})
	s.route("/test/empty", func(r *repository, req *http.Request) reply {
		return reply{List: []any{}}
	})
	s.route("/test/path/{number}", func(r *repository, req *http.Request) reply {
		return reply{Body: map[string]string{"number": req.PathValue("number")}}
	})

	basePath := s.URL() + "/repos/acme/list/test/five"
	common := map[string]string{"per_page": "2", "state": "open", "sort": "created"}

	resp, body := request(t, nil, http.MethodGet, basePath+"?per_page=2&state=open&sort=created", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("page 1 status = %d, want 200", resp.StatusCode)
	}
	var page []string
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatalf("decode page 1: %v", err)
	}
	if len(page) != 2 || page[0] != "item-01" || page[1] != "item-02" {
		t.Errorf("page 1 items = %v", page)
	}
	links := parseLinks(t, resp.Header.Get("Link"))
	if len(links) != 3 {
		t.Errorf("page 1 Link relations = %v, want first, next, last", links)
	}
	if _, ok := links["prev"]; ok {
		t.Error("page 1 has prev")
	}
	checkLink(t, links["first"], basePath, map[string]string{"page": "1", "per_page": "2", "state": "open", "sort": "created"})
	checkLink(t, links["next"], basePath, map[string]string{"page": "2", "per_page": "2", "state": "open", "sort": "created"})
	checkLink(t, links["last"], basePath, map[string]string{"page": "3", "per_page": "2", "state": "open", "sort": "created"})
	for key, want := range common {
		if got := links["first"].Query().Get(key); got != want {
			t.Errorf("first query %s = %q, want %q", key, got, want)
		}
	}

	resp, body = request(t, nil, http.MethodGet, basePath+"?per_page=2&state=open&sort=created&page=2", nil)
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatalf("decode page 2: %v", err)
	}
	if len(page) != 2 || page[0] != "item-03" || page[1] != "item-04" {
		t.Errorf("page 2 items = %v", page)
	}
	links = parseLinks(t, resp.Header.Get("Link"))
	if len(links) != 4 {
		t.Errorf("page 2 Link relations = %v, want first, prev, next, last", links)
	}
	checkLink(t, links["first"], basePath, map[string]string{"page": "1", "per_page": "2"})
	checkLink(t, links["prev"], basePath, map[string]string{"page": "1", "per_page": "2"})
	checkLink(t, links["next"], basePath, map[string]string{"page": "3", "per_page": "2"})
	checkLink(t, links["last"], basePath, map[string]string{"page": "3", "per_page": "2"})

	resp, body = request(t, nil, http.MethodGet, basePath+"?per_page=2&state=open&sort=created&page=3", nil)
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatalf("decode page 3: %v", err)
	}
	if len(page) != 1 || page[0] != "item-05" {
		t.Errorf("page 3 items = %v", page)
	}
	links = parseLinks(t, resp.Header.Get("Link"))
	if len(links) != 3 {
		t.Errorf("last page Link relations = %v, want first, prev, last", links)
	}
	if _, ok := links["next"]; ok {
		t.Error("last page has next")
	}
	checkLink(t, links["first"], basePath, map[string]string{"page": "1"})
	checkLink(t, links["prev"], basePath, map[string]string{"page": "2"})
	checkLink(t, links["last"], basePath, map[string]string{"page": "3"})

	manyPath := s.URL() + "/repos/acme/list/test/many"
	resp, body = request(t, nil, http.MethodGet, manyPath, nil)
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatalf("decode default page: %v", err)
	}
	if len(page) != 30 {
		t.Errorf("default per_page returned %d items, want 30", len(page))
	}
	links = parseLinks(t, resp.Header.Get("Link"))
	checkLink(t, links["next"], manyPath, map[string]string{"page": "2", "per_page": "30"})
	checkLink(t, links["last"], manyPath, map[string]string{"page": "5", "per_page": "30"})

	resp, body = request(t, nil, http.MethodGet, manyPath+"?per_page=500", nil)
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatalf("decode capped page: %v", err)
	}
	if len(page) != 100 {
		t.Errorf("per_page above limit returned %d items, want 100", len(page))
	}
	links = parseLinks(t, resp.Header.Get("Link"))
	if len(links) != 3 {
		t.Errorf("capped page Link relations = %v, want first, next, last", links)
	}
	checkLink(t, links["next"], manyPath, map[string]string{"page": "2", "per_page": "100"})
	checkLink(t, links["last"], manyPath, map[string]string{"page": "2", "per_page": "100"})

	resp, body = request(t, nil, http.MethodGet, manyPath+"?per_page=500&page=2", nil)
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatalf("decode capped page 2: %v", err)
	}
	if len(page) != 50 {
		t.Errorf("page 2 with cap returned %d items, want 50", len(page))
	}
	links = parseLinks(t, resp.Header.Get("Link"))
	if _, ok := links["next"]; ok {
		t.Error("capped last page has next")
	}

	wrappedPath := s.URL() + "/repos/acme/list/test/wrapped"
	resp, body = request(t, nil, http.MethodGet, wrappedPath+"?per_page=2&page=2", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("wrapped status = %d, want 200", resp.StatusCode)
	}
	var wrapped struct {
		Runs  []string `json:"workflow_runs"`
		Total int      `json:"total_count"`
	}
	if err := json.Unmarshal(body, &wrapped); err != nil {
		t.Fatalf("decode wrapped list: %v (body %s)", err, body)
	}
	if wrapped.Total != 5 || len(wrapped.Runs) != 2 || wrapped.Runs[0] != "item-03" || wrapped.Runs[1] != "item-04" {
		t.Errorf("wrapped response = %+v", wrapped)
	}

	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/list/test/empty", nil)
	if strings.TrimSpace(string(body)) != "[]" {
		t.Errorf("empty list body = %q, want []", body)
	}
	if resp.Header.Get("ETag") == "" {
		t.Error("empty list response has no ETag")
	}
	if resp.Header.Get("Link") != "" {
		t.Errorf("empty list has Link %q", resp.Header.Get("Link"))
	}

	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/list/test/path/42", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("path value status = %d", resp.StatusCode)
	}
	var pathValue map[string]string
	if err := json.Unmarshal(body, &pathValue); err != nil || pathValue["number"] != "42" {
		t.Errorf("path value response = %s, want number 42", body)
	}

	byIDPath := s.URL() + "/repositories/55/test/five"
	resp, body = request(t, nil, http.MethodGet, byIDPath+"?per_page=2", nil)
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatalf("decode id route page: %v", err)
	}
	links = parseLinks(t, resp.Header.Get("Link"))
	checkLink(t, links["next"], byIDPath, map[string]string{"page": "2", "per_page": "2"})
}

// TestConditionalRequests checks 304 responses and ETag changes when content changes.
func TestConditionalRequests(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1})
	var mu sync.Mutex
	items := []any{"a", "b"}
	s.route("/test/dynamic", func(r *repository, req *http.Request) reply {
		mu.Lock()
		defer mu.Unlock()
		return reply{List: append([]any(nil), items...)}
	})

	rawURL := s.URL() + "/repos/acme/repo/test/dynamic"
	resp1, body1 := request(t, nil, http.MethodGet, rawURL, nil)
	if resp1.StatusCode != http.StatusOK {
		t.Fatalf("first status = %d, want 200", resp1.StatusCode)
	}
	etag1 := resp1.Header.Get("ETag")
	if etag1 == "" {
		t.Fatal("first response has no ETag")
	}

	resp2, body2 := request(t, nil, http.MethodGet, rawURL, map[string]string{"If-None-Match": etag1})
	if resp2.StatusCode != http.StatusNotModified {
		t.Errorf("conditional status = %d, want 304", resp2.StatusCode)
	}
	if len(body2) != 0 {
		t.Errorf("304 response body = %q, want empty", body2)
	}
	if resp2.Header.Get("ETag") != etag1 {
		t.Errorf("304 ETag = %q, want %q", resp2.Header.Get("ETag"), etag1)
	}
	if resp2.Header.Get("X-Ratelimit-Limit") == "" || resp2.Header.Get("X-Ratelimit-Remaining") == "" || resp2.Header.Get("X-Ratelimit-Reset") == "" {
		t.Error("304 response lacks rate limit headers")
	}

	mu.Lock()
	items = []any{"a", "c"}
	mu.Unlock()

	resp3, body3 := request(t, nil, http.MethodGet, rawURL, map[string]string{"If-None-Match": etag1})
	if resp3.StatusCode != http.StatusOK {
		t.Errorf("changed content status = %d, want 200", resp3.StatusCode)
	}
	etag3 := resp3.Header.Get("ETag")
	if etag3 == "" || etag3 == etag1 {
		t.Errorf("changed content ETag = %q, want new ETag different from %q", etag3, etag1)
	}
	if string(body3) == string(body1) {
		t.Errorf("changed content body = %q, want different from %q", body3, body1)
	}

	reqs := s.Requests()
	if len(reqs) != 3 {
		t.Fatalf("recorded %d requests, want 3", len(reqs))
	}
	wantStatuses := []int{http.StatusOK, http.StatusNotModified, http.StatusOK}
	for i, want := range wantStatuses {
		if reqs[i].Status != want {
			t.Errorf("request %d status = %d, want %d", i, reqs[i].Status, want)
		}
		if !reqs[i].Modelled {
			t.Errorf("request %d recorded as unmodelled", i)
		}
	}
}

// TestETagChangesWhenLinkAppears checks that the ETag changes when the Link header appears even if the page body is unchanged.
func TestETagChangesWhenLinkAppears(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1})
	var mu sync.Mutex
	items := []any{"a", "b"}
	s.route("/test/dynamic", func(r *repository, req *http.Request) reply {
		mu.Lock()
		defer mu.Unlock()
		return reply{List: append([]any(nil), items...)}
	})

	rawURL := s.URL() + "/repos/acme/repo/test/dynamic?per_page=2"
	resp1, body1 := request(t, nil, http.MethodGet, rawURL, nil)
	if resp1.StatusCode != http.StatusOK {
		t.Fatalf("first status = %d, want 200", resp1.StatusCode)
	}
	if link := resp1.Header.Get("Link"); link != "" {
		t.Fatalf("first response Link = %q, want none", link)
	}
	etag1 := resp1.Header.Get("ETag")
	if etag1 == "" {
		t.Fatal("first response has no ETag")
	}

	mu.Lock()
	items = []any{"a", "b", "c"}
	mu.Unlock()

	resp2, body2 := request(t, nil, http.MethodGet, rawURL, map[string]string{"If-None-Match": etag1})
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("response with old ETag after Link appeared: status = %d, want 200", resp2.StatusCode)
	}
	if string(body2) != string(body1) {
		t.Errorf("first page body changed: %q, want %q", body2, body1)
	}
	etag2 := resp2.Header.Get("ETag")
	if etag2 == "" || etag2 == etag1 {
		t.Errorf("new ETag = %q, want different from %q", etag2, etag1)
	}
	links := parseLinks(t, resp2.Header.Get("Link"))
	next, ok := links["next"]
	if !ok {
		t.Fatalf("Link relations = %v, want next", links)
	}
	if got := next.Query().Get("page"); got != "2" {
		t.Errorf("next page = %q, want 2", got)
	}

	resp3, _ := request(t, nil, http.MethodGet, rawURL, map[string]string{"If-None-Match": etag2})
	if resp3.StatusCode != http.StatusNotModified {
		t.Errorf("response with new ETag: status = %d, want 304", resp3.StatusCode)
	}
}

// TestLinkHeaderUsesEscapedPath checks that Link targets preserve percent-encoded path segments and lead to the next page.
func TestLinkHeaderUsesEscapedPath(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1})
	s.route("/c/{branch}/runs", func(r *repository, req *http.Request) reply {
		branch := req.PathValue("branch")
		return reply{List: []any{branch, "b", "c", "d", "e"}}
	})

	rawURL := s.URL() + "/repos/acme/repo/c/feat%2Fx/runs?per_page=2"
	resp, body := request(t, nil, http.MethodGet, rawURL, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("first page status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	var page []string
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatalf("decode first page: %v (body %s)", err, body)
	}
	if len(page) != 2 || page[0] != "feat/x" {
		t.Errorf("first page = %v, want branch feat/x", page)
	}
	rawLink := resp.Header.Get("Link")
	if !strings.Contains(rawLink, "feat%2Fx") {
		t.Errorf("Link header = %q, want escaped path feat%%2Fx", rawLink)
	}
	links := parseLinks(t, rawLink)
	next, ok := links["next"]
	if !ok {
		t.Fatalf("Link relations = %v, want next", links)
	}
	if got := next.EscapedPath(); got != "/repos/acme/repo/c/feat%2Fx/runs" {
		t.Errorf("next EscapedPath = %q, want /repos/acme/repo/c/feat%%2Fx/runs", got)
	}

	resp, body = request(t, nil, http.MethodGet, next.String(), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("next page status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatalf("decode next page: %v (body %s)", err, body)
	}
	if len(page) != 2 || page[0] != "c" || page[1] != "d" {
		t.Errorf("next page = %v, want [c d]", page)
	}
}

// TestRename checks old-name redirects across repeated renames and name reuse.
func TestRename(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/old", Repo{ID: 77, DefaultBranch: "main"})
	registerInspect(s)
	s.route("/test/items", func(r *repository, req *http.Request) reply {
		return reply{List: []any{r.name}}
	})
	s.Rename("acme/old", "acme/new")

	before := len(s.Requests())
	resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/old", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("followed old name status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("decode followed repo: %v", err)
	}
	if got["id"] != float64(77) || got["full_name"] != "acme/new" {
		t.Errorf("followed old name = %v, want id 77 full_name acme/new", got)
	}
	reqs := s.Requests()
	if len(reqs) != before+2 {
		t.Fatalf("followed redirect recorded %d requests, want 2", len(reqs)-before)
	}
	pair := reqs[before:]
	if pair[0].Method != http.MethodGet || pair[0].Path != "/repos/acme/old" || pair[0].Status != http.StatusMovedPermanently || !pair[0].Modelled {
		t.Errorf("redirect request = %+v", pair[0])
	}
	if pair[1].Method != http.MethodGet || pair[1].Path != "/repositories/77" || pair[1].Status != http.StatusOK || !pair[1].Modelled {
		t.Errorf("followed request = %+v", pair[1])
	}

	noFollow := noRedirectClient()
	resp, _ = request(t, noFollow, http.MethodGet, s.URL()+"/repos/acme/old?x=1", nil)
	if resp.StatusCode != http.StatusMovedPermanently {
		t.Errorf("old root without following status = %d, want 301", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); loc != s.URL()+"/repositories/77?x=1" {
		t.Errorf("old root Location = %q, want %q", loc, s.URL()+"/repositories/77?x=1")
	}

	resp, _ = request(t, noFollow, http.MethodGet, s.URL()+"/repos/ACME/OLD/test/items?state=open&page=2", nil)
	if resp.StatusCode != http.StatusMovedPermanently {
		t.Errorf("old nested path status = %d, want 301", resp.StatusCode)
	}
	wantLoc := s.URL() + "/repositories/77/test/items?state=open&page=2"
	if loc := resp.Header.Get("Location"); loc != wantLoc {
		t.Errorf("old nested Location = %q, want %q", loc, wantLoc)
	}

	s.Rename("acme/new", "acme/final")
	for _, old := range []string{"acme/old", "acme/new"} {
		resp, _ = request(t, noFollow, http.MethodGet, s.URL()+"/repos/"+old+"/test/items", nil)
		if resp.StatusCode != http.StatusMovedPermanently {
			t.Errorf("%s after second rename status = %d, want 301", old, resp.StatusCode)
		}
		if loc := resp.Header.Get("Location"); loc != s.URL()+"/repositories/77/test/items" {
			t.Errorf("%s after second rename Location = %q", old, loc)
		}
	}

	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/final", nil)
	if err := json.Unmarshal(body, &got); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("final name status %d body %s", resp.StatusCode, body)
	}
	if got["full_name"] != "acme/final" || got["id"] != float64(77) {
		t.Errorf("final repo = %v", got)
	}

	s.SetRepo("acme/old", Repo{ID: 88, DefaultBranch: "dev"})
	s.SetIssue("acme/old", Issue{Number: 5, Title: "belongs to 88"})
	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/old", nil)
	if err := json.Unmarshal(body, &got); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("occupied old name status %d body %s", resp.StatusCode, body)
	}
	if got["id"] != float64(88) || got["full_name"] != "acme/old" || got["default_branch"] != "dev" {
		t.Errorf("occupied old name = %v, want repository 88", got)
	}
	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/final", nil)
	if err := json.Unmarshal(body, &got); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("final name after occupying old status %d body %s", resp.StatusCode, body)
	}
	if got["id"] != float64(77) || got["full_name"] != "acme/final" {
		t.Errorf("final repo after occupying old = %v", got)
	}
	newRepo := getState(t, s, "acme/old")
	if newRepo.ID != 88 {
		t.Errorf("state for occupied old name has ID %d, want 88", newRepo.ID)
	}
	if issue, ok := newRepo.Issues["5"]; !ok || issue.Title != "belongs to 88" {
		t.Errorf("issue for occupied old name = %+v", newRepo.Issues)
	}
	oldRepo := getState(t, s, "acme/final")
	if oldRepo.ID != 77 || len(oldRepo.Issues) != 0 {
		t.Errorf("renamed repository state = %+v", oldRepo)
	}
}

// TestUnmodelledRequests checks that writes and unregistered reads answer 501,
// are recorded per request including queries, and fail the test at cleanup.
func TestUnmodelledRequests(t *testing.T) {
	t.Parallel()

	tb := newRecordingTB(t)
	s := New(tb, nil)
	s.SetRepo("acme/repo", Repo{ID: 1})

	cases := []struct{ method, path, query string }{
		{http.MethodGet, "/repos/acme/repo/definitely-not-modelled", "state=open&page=2"},
		{http.MethodPost, "/repos/acme/repo", ""},
		{http.MethodDelete, "/repositories/1", "force=1"},
		{http.MethodGet, "/unknown", "a=1&b=two"},
	}
	for _, tc := range cases {
		rawURL := s.URL() + tc.path
		if tc.query != "" {
			rawURL += "?" + tc.query
		}
		resp, body := request(t, nil, tc.method, rawURL, nil)
		if resp.StatusCode != http.StatusNotImplemented {
			t.Errorf("%s %s status = %d, want 501", tc.method, tc.path, resp.StatusCode)
		}
		var got struct {
			Message string `json:"message"`
		}
		if err := json.Unmarshal(body, &got); err != nil || got.Message == "" {
			t.Errorf("%s %s body = %s, want GitHub-style message", tc.method, tc.path, body)
		}
		if resp.Header.Get("X-Ratelimit-Limit") != strconv.Itoa(defaultRateLimit) {
			t.Errorf("%s %s rate limit headers missing", tc.method, tc.path)
		}
	}

	reqs := s.Requests()
	if len(reqs) != len(cases) {
		t.Fatalf("recorded %d requests, want %d", len(reqs), len(cases))
	}
	for i, req := range reqs {
		if req.Method != cases[i].method || req.Path != cases[i].path || req.Query != cases[i].query {
			t.Errorf("request %d = %s %s?%s, want %s %s?%s", i, req.Method, req.Path, req.Query, cases[i].method, cases[i].path, cases[i].query)
		}
		if req.Modelled {
			t.Errorf("request %d %s %s recorded as modelled", i, req.Method, req.Path)
		}
		if req.Status != http.StatusNotImplemented {
			t.Errorf("request %d status = %d, want 501", i, req.Status)
		}
	}
	if tb.hasFailed() {
		t.Fatalf("test was failed before cleanup: %v", tb.messagesCopy())
	}

	tb.runCleanups()
	if !tb.hasFailed() {
		t.Fatal("cleanup did not fail the test for unmodelled requests")
	}
	joined := strings.Join(tb.messagesCopy(), "\n")
	for _, tc := range cases {
		want := tc.method + " " + tc.path
		if tc.query != "" {
			want += "?" + tc.query
		}
		if !strings.Contains(joined, want) {
			t.Errorf("cleanup message %q does not list %q", joined, want)
		}
	}
}

// TestQuotaHeaders checks rate-limit headers from default values and SetQuota on all responses.
func TestQuotaHeaders(t *testing.T) {
	t.Parallel()

	t0 := time.Date(2026, 7, 8, 9, 10, 11, 0, time.UTC)
	clk := newTestClock(t0)
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 1})

	resp, _ := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo", nil)
	checkRateLimit(t, resp, defaultRateLimit, defaultRateLimit, t0.Add(time.Hour))

	etag := resp.Header.Get("ETag")
	resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo", map[string]string{"If-None-Match": etag})
	if resp.StatusCode != http.StatusNotModified || len(body) != 0 {
		t.Errorf("conditional response status %d body %q, want 304 empty", resp.StatusCode, body)
	}
	checkRateLimit(t, resp, defaultRateLimit, defaultRateLimit, t0.Add(time.Hour))
	last := s.Requests()[len(s.Requests())-1]
	if last.Status != http.StatusNotModified || !last.Modelled {
		t.Errorf("304 request record = %+v", last)
	}

	resp, _ = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo", nil)
	checkRateLimit(t, resp, defaultRateLimit, defaultRateLimit, t0.Add(time.Hour))

	reset := t0.Add(2 * time.Hour)
	s.SetQuota(123, 45, reset)
	for _, tc := range []struct {
		path   string
		status int
	}{
		{"/repos/acme/repo", http.StatusOK},
		{"/repos/acme/missing", http.StatusNotFound},
	} {
		resp, _ = request(t, nil, http.MethodGet, s.URL()+tc.path, nil)
		if resp.StatusCode != tc.status {
			t.Errorf("%s status = %d, want %d", tc.path, resp.StatusCode, tc.status)
		}
		checkRateLimit(t, resp, 123, 45, reset)
	}

	resp, _ = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo", map[string]string{"If-None-Match": etag})
	if resp.StatusCode != http.StatusNotModified {
		t.Errorf("conditional after SetQuota status = %d, want 304", resp.StatusCode)
	}
	checkRateLimit(t, resp, 123, 45, reset)
}

func checkRateLimit(t *testing.T, resp *http.Response, wantLimit, wantRemaining int, wantReset time.Time) {
	t.Helper()
	if got := resp.Header.Get("X-Ratelimit-Limit"); got != strconv.Itoa(wantLimit) {
		t.Errorf("x-ratelimit-limit = %q, want %d", got, wantLimit)
	}
	if got := resp.Header.Get("X-Ratelimit-Remaining"); got != strconv.Itoa(wantRemaining) {
		t.Errorf("x-ratelimit-remaining = %q, want %d", got, wantRemaining)
	}
	if got, want := resp.Header.Get("X-Ratelimit-Reset"), strconv.FormatInt(wantReset.Unix(), 10); got != want {
		t.Errorf("x-ratelimit-reset = %q, want %q", got, want)
	}
}

// TestRequestRecordedBeforeResponse checks that a request appears with status 0 before it is answered and that Requests returns a copy.
func TestRequestRecordedBeforeResponse(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1})
	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseNow := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseNow)
	s.route("/test/block", func(r *repository, req *http.Request) reply {
		close(started)
		<-release
		return reply{Body: map[string]any{"ok": true}}
	})

	type result struct {
		status int
		body   []byte
		err    error
	}
	done := make(chan result, 1)
	go func() {
		resp, err := testClient.Get(s.URL() + "/repos/acme/repo/test/block?wait=1")
		if err != nil {
			done <- result{err: err}
			return
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		done <- result{status: resp.StatusCode, body: body, err: err}
	}()

	<-started
	reqs := s.Requests()
	if len(reqs) != 1 {
		t.Fatalf("requests before response = %d, want 1", len(reqs))
	}
	inflight := reqs[0]
	if inflight.Method != http.MethodGet || inflight.Path != "/repos/acme/repo/test/block" || inflight.Query != "wait=1" {
		t.Errorf("in-flight request record = %+v", inflight)
	}
	if !inflight.Modelled || inflight.Status != 0 || inflight.At.IsZero() {
		t.Errorf("in-flight record fields = %+v, want modelled, status 0 and non-zero time", inflight)
	}

	releaseNow()
	res := <-done
	if res.err != nil {
		t.Fatalf("blocked request: %v", res.err)
	}
	if res.status != http.StatusOK || strings.TrimSpace(string(res.body)) != `{"ok":true}` {
		t.Errorf("blocked response = %d %s", res.status, res.body)
	}

	reqs = s.Requests()
	if len(reqs) != 1 || reqs[0].Status != http.StatusOK {
		t.Errorf("completed request record = %+v", reqs)
	}
	reqs[0].Status = 999
	if got := s.Requests()[0].Status; got != http.StatusOK {
		t.Errorf("Requests returned a mutable copy: status %d", got)
	}
}

// TestConcurrentSetAndRequests checks that concurrent setters and requests are race-free and record every request sent.
func TestConcurrentSetAndRequests(t *testing.T) {
	t.Parallel()

	clk := newTestClock(time.Date(2026, 8, 9, 10, 11, 12, 0, time.UTC))
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 1})
	s.SetRepo("acme/rename", Repo{ID: 2})
	s.route("/test/list", func(r *repository, req *http.Request) reply {
		return reply{List: []any{"a", "b", "c"}}
	})

	const iterations = 30
	start := make(chan struct{})
	errs := make(chan error, 16)
	var wg sync.WaitGroup
	client, transport := newCountingClient()

	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < iterations; i++ {
			s.SetRepo("acme/repo", Repo{ID: 1, DefaultBranch: "main"})
			s.SetIssue("acme/repo", Issue{Number: i%5 + 1, Title: fmt.Sprintf("issue %d", i)})
			s.AddComment("acme/repo", i%5+1, fmt.Sprintf("comment %d", i))
			s.SetPullRequest("acme/repo", PullRequest{Number: i%3 + 6, Title: "pr", Head: "branch"})
			s.SetRun("acme/repo", WorkflowRun{ID: int64(i%4 + 1), Name: "run", Jobs: []Job{{Name: "job"}}})
			clk.Advance(time.Second)
		}
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < iterations; i++ {
			s.SetQuota(100, i, clk.Now().Add(time.Hour))
			_ = s.Requests()
		}
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < iterations; i++ {
			s.Rename("acme/rename", "acme/renamed")
			s.Rename("acme/renamed", "acme/rename")
		}
	}()
	for worker := 0; worker < 3; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			<-start
			targets := []string{
				s.URL() + "/repos/acme/repo",
				s.URL() + "/repositories/1/test/list?page=1&per_page=2",
				s.URL() + "/repos/acme/renamed",
				s.URL() + "/repos/acme/rename",
				s.URL() + "/repos/acme/missing?x=1",
			}
			for i := 0; i < iterations; i++ {
				target := targets[(i+worker)%len(targets)]
				resp, err := client.Get(target)
				if err != nil {
					errs <- err
					return
				}
				if _, err := io.Copy(io.Discard, resp.Body); err != nil {
					resp.Body.Close()
					errs <- err
					return
				}
				if err := resp.Body.Close(); err != nil {
					errs <- err
					return
				}
				if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNotFound {
					errs <- fmt.Errorf("GET %s: status %d", target, resp.StatusCode)
					return
				}
			}
		}(worker)
	}

	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent operation: %v", err)
	}
	sent := int(transport.requests.Load())
	reqs := s.Requests()
	if len(reqs) != sent {
		t.Errorf("recorded %d requests, want %d sent", len(reqs), sent)
	}
	for i, req := range reqs {
		if req.Status == 0 {
			t.Errorf("request %d has status 0 after all responses completed: %+v", i, req)
		}
	}
}

// TestHEADRequestIsUnmodelled checks that HEAD answers 501, is recorded unmodelled, and fails the test at cleanup.
func TestHEADRequestIsUnmodelled(t *testing.T) {
	t.Parallel()

	tb := newRecordingTB(t)
	s := New(tb, nil)
	s.SetRepo("acme/repo", Repo{ID: 1})

	resp, _ := request(t, nil, http.MethodHead, s.URL()+"/repos/acme/repo", nil)
	if resp.StatusCode != http.StatusNotImplemented {
		t.Errorf("HEAD status = %d, want 501", resp.StatusCode)
	}
	reqs := s.Requests()
	if len(reqs) != 1 {
		t.Fatalf("recorded %d requests, want 1", len(reqs))
	}
	req := reqs[0]
	if req.Method != http.MethodHead || req.Path != "/repos/acme/repo" || req.Modelled || req.Status != http.StatusNotImplemented {
		t.Errorf("HEAD request record = %+v, want unmodelled 501", req)
	}
	if tb.hasFailed() {
		t.Fatalf("test was failed before cleanup: %v", tb.messagesCopy())
	}
	tb.runCleanups()
	if !tb.hasFailed() {
		t.Fatal("cleanup did not fail the test for HEAD")
	}
	if joined := strings.Join(tb.messagesCopy(), "\n"); !strings.Contains(joined, "HEAD /repos/acme/repo") {
		t.Errorf("cleanup message %q does not list HEAD request", joined)
	}
}

// TestServeMuxRedirectRecorded checks ServeMux redirect headers and that non-GET unclean paths answer 501 unmodelled.
func TestServeMuxRedirectRecorded(t *testing.T) {
	t.Parallel()

	tb := newRecordingTB(t)
	t0 := time.Date(2026, 7, 8, 9, 10, 11, 0, time.UTC)
	s := New(tb, newTestClock(t0).Now)
	s.SetRepo("o/r", Repo{ID: 1})
	reset := t0.Add(time.Hour)

	resp, _ := request(t, noRedirectClient(), http.MethodGet, s.URL()+"/repos/o//r", nil)
	if resp.StatusCode != http.StatusTemporaryRedirect {
		t.Fatalf("status = %d, want 307", resp.StatusCode)
	}
	checkRateLimit(t, resp, defaultRateLimit, defaultRateLimit, reset)
	reqs := s.Requests()
	if len(reqs) != 1 {
		t.Fatalf("recorded %d requests, want 1", len(reqs))
	}
	if reqs[0].Method != http.MethodGet || reqs[0].Path != "/repos/o//r" || reqs[0].Status != http.StatusTemporaryRedirect || !reqs[0].Modelled {
		t.Errorf("redirect record = %+v, want modelled GET /repos/o//r with status 307", reqs[0])
	}

	resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/o//r", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("followed redirect status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	reqs = s.Requests()
	if len(reqs) != 3 {
		t.Fatalf("recorded %d requests after following redirect, want 3", len(reqs))
	}
	if reqs[1].Path != "/repos/o//r" || reqs[1].Status != http.StatusTemporaryRedirect || !reqs[1].Modelled || reqs[2].Path != "/repos/o/r" || reqs[2].Status != http.StatusOK || !reqs[2].Modelled {
		t.Errorf("followed redirect records = %+v", reqs[1:])
	}

	for _, method := range []string{http.MethodPost, http.MethodHead} {
		resp, _ = request(t, noRedirectClient(), method, s.URL()+"/repos/o//r", nil)
		if resp.StatusCode != http.StatusNotImplemented {
			t.Errorf("%s unclean path status = %d, want 501", method, resp.StatusCode)
		}
		checkRateLimit(t, resp, defaultRateLimit, defaultRateLimit, reset)
	}
	reqs = s.Requests()
	if len(reqs) != 5 {
		t.Fatalf("recorded %d requests, want 5", len(reqs))
	}
	for i, wantMethod := range []string{http.MethodPost, http.MethodHead} {
		req := reqs[3+i]
		if req.Method != wantMethod || req.Path != "/repos/o//r" || req.Modelled || req.Status != http.StatusNotImplemented {
			t.Errorf("%s unclean path record = %+v, want unmodelled 501", wantMethod, req)
		}
	}
	tb.runCleanups()
}

// TestRequestTimeUsesInjectedClock checks that recorded request times come from the injected clock.
func TestRequestTimeUsesInjectedClock(t *testing.T) {
	t.Parallel()

	t0 := time.Date(2026, 7, 8, 9, 10, 11, 0, time.UTC)
	clk := newTestClock(t0)
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 1})

	resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("first status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	reqs := s.Requests()
	if len(reqs) != 1 || !reqs[0].At.Equal(t0) {
		t.Fatalf("first request record = %+v, want At %v", reqs, t0)
	}

	t1 := clk.Advance(3 * time.Minute)
	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("second status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	reqs = s.Requests()
	if len(reqs) != 2 || !reqs[1].At.Equal(t1) {
		t.Errorf("second request record = %+v, want At %v", reqs[1], t1)
	}
}

// TestRouteRedirectLocation checks that a route reply with status 301 uses Location under the server URL.
func TestRouteRedirectLocation(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1})
	s.route("/test/redirect", func(r *repository, req *http.Request) reply {
		return reply{
			Status:   http.StatusMovedPermanently,
			Location: "/repos/other/repo/issues/7%2Fx",
		}
	})

	resp, body := request(t, noRedirectClient(), http.MethodGet, s.URL()+"/repos/acme/repo/test/redirect", nil)
	if resp.StatusCode != http.StatusMovedPermanently {
		t.Fatalf("status = %d, want 301 (body %s)", resp.StatusCode, body)
	}
	wantLoc := s.URL() + "/repos/other/repo/issues/7%2Fx"
	if loc := resp.Header.Get("Location"); loc != wantLoc {
		t.Errorf("Location = %q, want %q", loc, wantLoc)
	}
	if len(body) != 0 {
		t.Errorf("301 body = %q, want empty", body)
	}
	reqs := s.Requests()
	if len(reqs) != 1 || reqs[0].Status != http.StatusMovedPermanently || !reqs[0].Modelled {
		t.Errorf("request record = %+v, want one modelled 301", reqs)
	}
}

// TestRenameRedirectUsesEscapedPath checks that rename redirects preserve percent-encoded path segments.
func TestRenameRedirectUsesEscapedPath(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("old/r", Repo{ID: 77})
	s.route("/{name}", func(r *repository, req *http.Request) reply {
		return reply{Body: map[string]string{"name": req.PathValue("name")}}
	})
	s.Rename("old/r", "new/r")

	resp, _ := request(t, noRedirectClient(), http.MethodGet, s.URL()+"/repos/old/r/x%2Fy", nil)
	if resp.StatusCode != http.StatusMovedPermanently {
		t.Fatalf("status = %d, want 301", resp.StatusCode)
	}
	want := "/repositories/77/x%2Fy"
	if loc := resp.Header.Get("Location"); !strings.HasSuffix(loc, want) {
		t.Errorf("Location = %q, want suffix %q", loc, want)
	}
}

// TestMissingUserAgentForbidden checks that a modelled read without User-Agent answers 403.
func TestMissingUserAgentForbidden(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1})

	resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo", map[string]string{"User-Agent": ""})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 (body %s)", resp.StatusCode, body)
	}
	var got struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &got); err != nil || got.Message == "" {
		t.Errorf("403 body = %s, want GitHub-style message", body)
	}
	reqs := s.Requests()
	if len(reqs) != 1 || !reqs[0].Modelled || reqs[0].Status != http.StatusForbidden {
		t.Errorf("request record = %+v, want one modelled 403", reqs)
	}
	if got := reqs[0].Header.Get("User-Agent"); got != "" {
		t.Errorf("recorded User-Agent = %q, want empty", got)
	}
}

// TestRequestHeadersRecorded checks that Request.Header copies headers without credentials and returned copies are independent.
func TestRequestHeadersRecorded(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1, Private: true})
	secret := "secret-token-value"

	resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo?state=open&page=2", map[string]string{
		"X-Trace":       "abc123",
		"Accept":        "application/vnd.github+json",
		"Authorization": "Bearer " + secret,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	reqs := s.Requests()
	if len(reqs) != 1 {
		t.Fatalf("recorded %d requests, want 1", len(reqs))
	}
	req := reqs[0]
	if req.Query != "state=open&page=2" {
		t.Errorf("Query = %q, want state=open&page=2", req.Query)
	}
	if req.Header.Get("X-Trace") != "abc123" || req.Header.Get("Accept") != "application/vnd.github+json" {
		t.Errorf("recorded headers = %v, want X-Trace and Accept", req.Header)
	}
	if got := req.Header.Get("User-Agent"); got != "fakegithub-test" {
		t.Errorf("recorded User-Agent = %q, want helper default fakegithub-test", got)
	}
	if req.Header.Get("Authorization") != "" || strings.Contains(fmt.Sprintf("%+v", req.Header), secret) {
		t.Errorf("credentials recorded in header: %v", req.Header)
	}

	req.Header.Set("X-Trace", "changed")
	if got := s.Requests()[0].Header.Get("X-Trace"); got != "abc123" {
		t.Errorf("Requests returned a mutable header copy: X-Trace = %q", got)
	}
}
