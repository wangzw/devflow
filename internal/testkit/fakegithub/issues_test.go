package fakegithub

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

func decodeIssuesObject(t *testing.T, label string, body []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("%s: decode JSON object: %v (body %s)", label, err, body)
	}
	if out == nil {
		t.Fatalf("%s: JSON body is null, want object (body %s)", label, body)
	}
	return out
}

func decodeIssuesArray(t *testing.T, label string, body []byte) []map[string]any {
	t.Helper()
	var out []map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("%s: decode JSON array: %v (body %s)", label, err, body)
	}
	if out == nil {
		t.Fatalf("%s: JSON body is null, want array (body %s)", label, body)
	}
	return out
}

func assertIssuesFields(t *testing.T, label string, got map[string]any, want ...string) {
	t.Helper()
	keys := make([]string, 0, len(got))
	for key := range got {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	sortedWant := slices.Clone(want)
	slices.Sort(sortedWant)
	if !slices.Equal(keys, sortedWant) {
		t.Errorf("%s fields = %v, want %v", label, keys, sortedWant)
	}
}

func issuesInt(t *testing.T, label string, value any) int {
	t.Helper()
	number, ok := value.(float64)
	if !ok {
		t.Fatalf("%s = %v, want number", label, value)
	}
	return int(number)
}

func issuesString(t *testing.T, label string, value any) string {
	t.Helper()
	text, ok := value.(string)
	if !ok {
		t.Fatalf("%s = %v, want string", label, value)
	}
	return text
}

func issuesTime(t *testing.T, label string, value any) time.Time {
	t.Helper()
	text := issuesString(t, label, value)
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		t.Fatalf("%s = %q: %v", label, text, err)
	}
	return at
}

func issuesLabels(t *testing.T, label string, value any) []string {
	t.Helper()
	raw, ok := value.([]any)
	if !ok {
		t.Fatalf("%s = %v, want array", label, value)
	}
	names := make([]string, 0, len(raw))
	for i, item := range raw {
		obj, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("%s[%d] = %v, want object", label, i, item)
		}
		assertIssuesFields(t, fmt.Sprintf("%s[%d]", label, i), obj, "name")
		names = append(names, issuesString(t, fmt.Sprintf("%s[%d].name", label, i), obj["name"]))
	}
	return names
}

func issuesNumbers(t *testing.T, label string, items []map[string]any) []int {
	t.Helper()
	numbers := make([]int, 0, len(items))
	for i, item := range items {
		numbers = append(numbers, issuesInt(t, fmt.Sprintf("%s[%d].number", label, i), item["number"]))
	}
	return numbers
}

func issuesIDs(t *testing.T, label string, items []map[string]any) []int {
	t.Helper()
	ids := make([]int, 0, len(items))
	for i, item := range items {
		ids = append(ids, issuesInt(t, fmt.Sprintf("%s[%d].id", label, i), item["id"]))
	}
	return ids
}

func issuesItemByNumber(t *testing.T, label string, items []map[string]any, number int) map[string]any {
	t.Helper()
	for _, item := range items {
		if got, ok := item["number"].(float64); ok && int(got) == number {
			return item
		}
	}
	t.Fatalf("%s: no item with number %d in %v", label, number, items)
	return nil
}

func issueFieldsWanted(extra ...string) []string {
	fields := []string{
		"number", "title", "state", "state_reason", "labels",
		"created_at", "updated_at", "closed_at", "repository_url",
	}
	return append(fields, extra...)
}

// TestIssuesListFieldsOrderAndFilters checks issue list fields, filters, ordering and the default query.
func TestIssuesListFieldsOrderAndFilters(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	clk := newTestClock(base)
	s := New(t, clk.Now)
	s.SetRepo("Acme/Repo", Repo{ID: 7})

	t1 := base.Add(time.Hour)
	t2 := base.Add(2 * time.Hour)
	t3 := base.Add(3 * time.Hour)
	s.SetIssue("acme/repo", Issue{
		Number:    1,
		Title:     "first",
		Labels:    []string{"bug", "help wanted"},
		CreatedAt: t1,
		UpdatedAt: t1,
	})
	s.SetIssue("acme/repo", Issue{
		Number:    2,
		Title:     "second",
		State:     "closed",
		Labels:    []string{"done"},
		CreatedAt: t2,
		UpdatedAt: t3,
		ClosedAt:  t3,
	})
	s.SetIssue("acme/repo", Issue{
		Number:    3,
		Title:     "third",
		CreatedAt: t3,
		UpdatedAt: t2,
	})

	resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("default issues: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q, want JSON", ct)
	}
	if resp.Header.Get("ETag") == "" {
		t.Error("issues response has no ETag")
	}
	if link := resp.Header.Get("Link"); link != "" {
		t.Errorf("single-page Link = %q, want none", link)
	}
	items := decodeIssuesArray(t, "default issues", body)
	if got := issuesNumbers(t, "default issues", items); !slices.Equal(got, []int{3, 1}) {
		t.Fatalf("default issues order = %v, want [3 1]", got)
	}

	first := issuesItemByNumber(t, "default issues", items, 1)
	assertIssuesFields(t, "issue 1", first, issueFieldsWanted()...)
	if got := issuesString(t, "issue 1 title", first["title"]); got != "first" {
		t.Errorf("issue 1 title = %q, want first", got)
	}
	if got := issuesString(t, "issue 1 state", first["state"]); got != "open" {
		t.Errorf("issue 1 state = %q, want open", got)
	}
	if first["state_reason"] != nil {
		t.Errorf("issue 1 state_reason = %v, want null", first["state_reason"])
	}
	if got := issuesLabels(t, "issue 1 labels", first["labels"]); !slices.Equal(got, []string{"bug", "help wanted"}) {
		t.Errorf("issue 1 labels = %v, want [bug help wanted]", got)
	}
	if got := issuesTime(t, "issue 1 created_at", first["created_at"]); !got.Equal(t1) {
		t.Errorf("issue 1 created_at = %v, want %v", got, t1)
	}
	if got := issuesTime(t, "issue 1 updated_at", first["updated_at"]); !got.Equal(t1) {
		t.Errorf("issue 1 updated_at = %v, want %v", got, t1)
	}
	if first["closed_at"] != nil {
		t.Errorf("issue 1 closed_at = %v, want null", first["closed_at"])
	}
	if got := issuesString(t, "issue 1 repository_url", first["repository_url"]); got != "https://api.github.com/repos/Acme/Repo" {
		t.Errorf("issue 1 repository_url = %q, want https://api.github.com/repos/Acme/Repo", got)
	}
	if _, has := first["pull_request"]; has {
		t.Error("issue 1 unexpectedly has pull_request")
	}

	third := issuesItemByNumber(t, "default issues", items, 3)
	if got := issuesLabels(t, "issue 3 labels", third["labels"]); len(got) != 0 {
		t.Errorf("issue 3 labels = %v, want empty", got)
	}

	cases := []struct {
		name  string
		query string
		want  []int
		check func(t *testing.T, item map[string]any)
	}{
		{
			name:  "closed state",
			query: "state=closed",
			want:  []int{2},
		},
		{
			name:  "all created asc",
			query: "state=all&sort=created&direction=asc",
			want:  []int{1, 2, 3},
		},
		{
			name:  "all updated asc",
			query: "state=all&sort=updated&direction=asc",
			want:  []int{1, 3, 2},
		},
		{
			name:  "open updated desc",
			query: "state=open&sort=updated&direction=desc",
			want:  []int{3, 1},
		},
		{
			name:  "all updated desc",
			query: "state=all&sort=updated&direction=desc",
			want:  []int{2, 3, 1},
		},
		{
			name:  "closed issue fields",
			query: "state=closed",
			want:  []int{2},
			check: func(t *testing.T, item map[string]any) {
				if got := issuesString(t, "issue 2 state_reason", item["state_reason"]); got != "completed" {
					t.Errorf("issue 2 state_reason = %q, want completed", got)
				}
				if got := issuesTime(t, "issue 2 closed_at", item["closed_at"]); !got.Equal(t3) {
					t.Errorf("issue 2 closed_at = %v, want %v", got, t3)
				}
				if got := issuesLabels(t, "issue 2 labels", item["labels"]); !slices.Equal(got, []string{"done"}) {
					t.Errorf("issue 2 labels = %v, want [done]", got)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues?"+tc.query, nil)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("issues?%s: status = %d, want 200 (body %s)", tc.query, resp.StatusCode, body)
			}
			items := decodeIssuesArray(t, "issues?"+tc.query, body)
			if got := issuesNumbers(t, "issues?"+tc.query, items); !slices.Equal(got, tc.want) {
				t.Fatalf("issues?%s order = %v, want %v", tc.query, got, tc.want)
			}
			if tc.check != nil {
				tc.check(t, items[0])
			}
		})
	}
}

// TestIssuesListIncludesPullRequests checks that issue lists and single issue reads include pull requests with pull_request.
func TestIssuesListIncludesPullRequests(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)
	s := New(t, newTestClock(base).Now)
	s.SetRepo("acme/repo", Repo{ID: 10})

	t1 := base.Add(time.Hour)
	t2 := base.Add(2 * time.Hour)
	t3 := base.Add(3 * time.Hour)
	t4 := base.Add(4 * time.Hour)
	s.SetIssue("acme/repo", Issue{Number: 1, Title: "plain issue", CreatedAt: t1, UpdatedAt: t1})
	s.SetPullRequest("acme/repo", PullRequest{
		Number:    2,
		Title:     "open pr",
		Head:      "topic",
		HeadSHA:   "sha2",
		CreatedAt: t2,
		UpdatedAt: t4,
	})
	s.SetPullRequest("acme/repo", PullRequest{
		Number:    3,
		Title:     "closed pr",
		Head:      "other",
		HeadSHA:   "sha3",
		State:     "closed",
		CreatedAt: t3,
		UpdatedAt: t3,
	})

	resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues?state=all&sort=created&direction=asc", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("issues with PRs: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	items := decodeIssuesArray(t, "issues with PRs", body)
	if got := issuesNumbers(t, "issues with PRs", items); !slices.Equal(got, []int{1, 2, 3}) {
		t.Fatalf("issues with PRs order = %v, want [1 2 3]", got)
	}

	plain := issuesItemByNumber(t, "issues with PRs", items, 1)
	if _, has := plain["pull_request"]; has {
		t.Error("plain issue has pull_request key")
	}

	pr := issuesItemByNumber(t, "issues with PRs", items, 2)
	assertIssuesFields(t, "issue list PR 2", pr, issueFieldsWanted("pull_request")...)
	if got := issuesString(t, "PR 2 title", pr["title"]); got != "open pr" {
		t.Errorf("PR 2 title = %q, want open pr", got)
	}
	if got := issuesString(t, "PR 2 state", pr["state"]); got != "open" {
		t.Errorf("PR 2 state = %q, want open", got)
	}
	if pr["state_reason"] != nil {
		t.Errorf("PR 2 state_reason = %v, want null", pr["state_reason"])
	}
	if pr["closed_at"] != nil {
		t.Errorf("PR 2 closed_at = %v, want null", pr["closed_at"])
	}
	if got := issuesTime(t, "PR 2 created_at", pr["created_at"]); !got.Equal(t2) {
		t.Errorf("PR 2 created_at = %v, want %v", got, t2)
	}
	if got := issuesTime(t, "PR 2 updated_at", pr["updated_at"]); !got.Equal(t4) {
		t.Errorf("PR 2 updated_at = %v, want %v", got, t4)
	}
	if got := issuesLabels(t, "PR 2 labels", pr["labels"]); len(got) != 0 {
		t.Errorf("PR 2 labels = %v, want empty", got)
	}
	pullLink, ok := pr["pull_request"].(map[string]any)
	if !ok {
		t.Fatalf("PR 2 pull_request = %v, want object", pr["pull_request"])
	}
	assertIssuesFields(t, "PR 2 pull_request", pullLink, "url")
	if got := issuesString(t, "PR 2 pull_request.url", pullLink["url"]); got != "https://api.github.com/repos/acme/repo/pulls/2" {
		t.Errorf("PR 2 pull_request.url = %q", got)
	}

	closedResp, closedBody := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues/3", nil)
	if closedResp.StatusCode != http.StatusOK {
		t.Fatalf("single PR as issue: status = %d, want 200 (body %s)", closedResp.StatusCode, closedBody)
	}
	single := decodeIssuesObject(t, "single PR as issue", closedBody)
	assertIssuesFields(t, "single PR as issue", single, issueFieldsWanted("pull_request")...)
	if got := issuesString(t, "single PR state", single["state"]); got != "closed" {
		t.Errorf("single PR state = %q, want closed", got)
	}
	if _, has := single["pull_request"]; !has {
		t.Error("single PR has no pull_request key")
	}
}

// TestIssuesListSince checks that since filters issues at second precision and includes the boundary second.
func TestIssuesListSince(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 3, 3, 10, 0, 0, 0, time.UTC)
	s := New(t, newTestClock(base).Now)
	s.SetRepo("acme/repo", Repo{ID: 1})

	s.SetIssue("acme/repo", Issue{Number: 1, Title: "one", CreatedAt: base, UpdatedAt: base.Add(time.Second)})
	s.SetIssue("acme/repo", Issue{Number: 2, Title: "two", CreatedAt: base, UpdatedAt: base.Add(2*time.Second + 900*time.Millisecond)})
	s.SetIssue("acme/repo", Issue{Number: 3, Title: "three", CreatedAt: base, UpdatedAt: base.Add(3 * time.Second)})

	getNumbers := func(t *testing.T, since string) []int {
		t.Helper()
		q := url.Values{"state": {"all"}, "sort": {"updated"}, "direction": {"asc"}, "since": {since}}
		resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues?"+q.Encode(), nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("issues since=%s: status = %d, want 200 (body %s)", since, resp.StatusCode, body)
		}
		items := decodeIssuesArray(t, "issues since="+since, body)
		return issuesNumbers(t, "issues since="+since, items)
	}

	if got := getNumbers(t, base.Add(2*time.Second).Format(time.RFC3339)); !slices.Equal(got, []int{2, 3}) {
		t.Errorf("since 2s = %v, want [2 3]", got)
	}
	if got := getNumbers(t, base.Add(3*time.Second).Format(time.RFC3339)); !slices.Equal(got, []int{3}) {
		t.Errorf("since 3s = %v, want [3]", got)
	}

	q := url.Values{"state": {"all"}, "since": {base.Add(4 * time.Second).Format(time.RFC3339)}}
	resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues?"+q.Encode(), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("issues since after all: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	if got := bytes.TrimSpace(body); !bytes.Equal(got, []byte("[]")) {
		t.Errorf("issues since after all body = %s, want []", body)
	}
}

// TestIssuesListPagination checks issue list pages, Link headers and an empty list.
func TestIssuesListPagination(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC)
	s := New(t, newTestClock(base).Now)
	s.SetRepo("acme/repo", Repo{ID: 1})
	s.SetRepo("acme/empty", Repo{ID: 2})

	for i := 1; i <= 5; i++ {
		at := base.Add(time.Duration(i) * time.Minute)
		s.SetIssue("acme/repo", Issue{
			Number:    i,
			Title:     fmt.Sprintf("issue %d", i),
			CreatedAt: at,
			UpdatedAt: at,
		})
	}

	pageURL := s.URL() + "/repos/acme/repo/issues?per_page=2&page=1"
	resp, body := request(t, nil, http.MethodGet, pageURL, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("page 1: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	page1 := decodeIssuesArray(t, "page 1", body)
	if got := issuesNumbers(t, "page 1", page1); !slices.Equal(got, []int{5, 4}) {
		t.Fatalf("page 1 numbers = %v, want [5 4]", got)
	}
	links := parseLinks(t, resp.Header.Get("Link"))
	if _, found := links["first"]; !found {
		t.Error("page 1 Link has no first")
	}
	if _, found := links["last"]; !found {
		t.Error("page 1 Link has no last")
	}
	next, ok := links["next"]
	if !ok {
		t.Fatal("page 1 Link has no next")
	}
	if _, found := links["prev"]; found {
		t.Error("page 1 Link unexpectedly has prev")
	}
	if next.Query().Get("page") != "2" || next.Query().Get("per_page") != "2" {
		t.Errorf("next link = %s, want page=2&per_page=2", next)
	}

	resp, body = request(t, nil, http.MethodGet, next.String(), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("page 2: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	page2 := decodeIssuesArray(t, "page 2", body)
	if got := issuesNumbers(t, "page 2", page2); !slices.Equal(got, []int{3, 2}) {
		t.Fatalf("page 2 numbers = %v, want [3 2]", got)
	}
	links = parseLinks(t, resp.Header.Get("Link"))
	if _, found := links["prev"]; !found {
		t.Error("page 2 Link has no prev")
	}
	next, ok = links["next"]
	if !ok {
		t.Fatal("page 2 Link has no next")
	}

	resp, body = request(t, nil, http.MethodGet, next.String(), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("page 3: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	page3 := decodeIssuesArray(t, "page 3", body)
	if got := issuesNumbers(t, "page 3", page3); !slices.Equal(got, []int{1}) {
		t.Fatalf("page 3 numbers = %v, want [1]", got)
	}
	if links = parseLinks(t, resp.Header.Get("Link")); links["next"] != nil {
		t.Errorf("page 3 unexpectedly has next link %s", links["next"])
	}

	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/empty/issues", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("empty issues: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	if got := bytes.TrimSpace(body); !bytes.Equal(got, []byte("[]")) {
		t.Errorf("empty issues body = %s, want []", body)
	}
}

// TestIssuesGetAndSpecialCases checks single issue responses for normal, deleted, transferred and missing issues.
func TestIssuesGetAndSpecialCases(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 3, 5, 10, 0, 0, 0, time.UTC)
	clk := newTestClock(base)
	s := New(t, clk.Now)
	s.SetRepo("acme/base", Repo{ID: 1})
	s.SetRepo("acme/target", Repo{ID: 9})

	t1 := base.Add(time.Hour)
	s.SetIssue("acme/base", Issue{
		Number:    1,
		Title:     "normal",
		Labels:    []string{"bug"},
		CreatedAt: t1,
		UpdatedAt: t1,
	})
	s.SetIssue("acme/base", Issue{Number: 2, Title: "deleted", Deleted: true})
	s.SetIssue("acme/base", Issue{Number: 3, Title: "transferred", TransferredTo: "acme/target#12"})
	s.SetIssue("acme/base", Issue{Number: 4, Title: "lost target", TransferredTo: "ghost/repo#5"})
	s.SetIssue("acme/base", Issue{Number: 5, Title: "another", CreatedAt: base.Add(5 * time.Hour), UpdatedAt: base.Add(5 * time.Hour)})
	s.SetIssue("acme/target", Issue{Number: 12, Title: "moved", CreatedAt: t1, UpdatedAt: t1})

	resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/base/issues/1", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get issue 1: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	single := decodeIssuesObject(t, "get issue 1", body)
	assertIssuesFields(t, "get issue 1", single, issueFieldsWanted()...)
	if got := issuesInt(t, "get issue 1 number", single["number"]); got != 1 {
		t.Errorf("get issue 1 number = %d, want 1", got)
	}
	if got := issuesString(t, "get issue 1 title", single["title"]); got != "normal" {
		t.Errorf("get issue 1 title = %q, want normal", got)
	}
	if got := issuesLabels(t, "get issue 1 labels", single["labels"]); !slices.Equal(got, []string{"bug"}) {
		t.Errorf("get issue 1 labels = %v, want [bug]", got)
	}
	if got := issuesTime(t, "get issue 1 created_at", single["created_at"]); !got.Equal(t1) {
		t.Errorf("get issue 1 created_at = %v, want %v", got, t1)
	}
	if got := issuesString(t, "get issue 1 repository_url", single["repository_url"]); got != "https://api.github.com/repos/acme/base" {
		t.Errorf("get issue 1 repository_url = %q", got)
	}

	byIDResp, byIDBody := request(t, nil, http.MethodGet, s.URL()+"/repositories/1/issues/1", nil)
	if byIDResp.StatusCode != http.StatusOK {
		t.Fatalf("get issue by repository ID: status = %d, want 200 (body %s)", byIDResp.StatusCode, byIDBody)
	}
	if !bytes.Equal(byIDBody, body) {
		t.Errorf("issue response by repository ID differs:\n%s\nvs\n%s", byIDBody, body)
	}

	listResp, listBody := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/base/issues?state=all", nil)
	if listResp.StatusCode != http.StatusOK {
		t.Fatalf("list issues: status = %d, want 200 (body %s)", listResp.StatusCode, listBody)
	}
	items := decodeIssuesArray(t, "list issues", listBody)
	if got := issuesNumbers(t, "list issues", items); !slices.Equal(got, []int{5, 1}) {
		t.Fatalf("list issues numbers = %v, want [5 1]", got)
	}
	for _, number := range []int{2, 3, 4} {
		for _, item := range items {
			if got, ok := item["number"].(float64); ok && int(got) == number {
				t.Errorf("special issue %d appears in list", number)
			}
		}
	}

	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/base/issues/2", nil)
	if resp.StatusCode != http.StatusGone {
		t.Fatalf("deleted issue: status = %d, want 410 (body %s)", resp.StatusCode, body)
	}
	if msg := issuesString(t, "deleted issue message", decodeIssuesObject(t, "deleted issue", body)["message"]); msg == "" {
		t.Error("deleted issue has empty message")
	}

	noFollow := noRedirectClient()
	resp, body = request(t, noFollow, http.MethodGet, s.URL()+"/repos/acme/base/issues/3", nil)
	if resp.StatusCode != http.StatusMovedPermanently {
		t.Fatalf("transferred issue: status = %d, want 301 (body %s)", resp.StatusCode, body)
	}
	wantLocation := s.URL() + "/repos/acme/target/issues/12"
	if got := resp.Header.Get("Location"); got != wantLocation {
		t.Errorf("transferred issue Location = %q, want %q", got, wantLocation)
	}
	resp, _ = request(t, noFollow, http.MethodGet, s.URL()+"/repositories/1/issues/3", nil)
	if resp.StatusCode != http.StatusMovedPermanently || resp.Header.Get("Location") != wantLocation {
		t.Errorf("transferred issue by repository ID: status %d Location %q, want 301 %q", resp.StatusCode, resp.Header.Get("Location"), wantLocation)
	}
	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/base/issues/3", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("followed transferred issue: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	moved := decodeIssuesObject(t, "followed transferred issue", body)
	if got := issuesInt(t, "moved number", moved["number"]); got != 12 {
		t.Errorf("moved number = %d, want 12", got)
	}
	if got := issuesString(t, "moved repository_url", moved["repository_url"]); got != "https://api.github.com/repos/acme/target" {
		t.Errorf("moved repository_url = %q", got)
	}

	resp, _ = request(t, noFollow, http.MethodGet, s.URL()+"/repos/acme/base/issues/3/events", nil)
	if resp.StatusCode != http.StatusMovedPermanently {
		t.Errorf("transferred issue events: status = %d, want 301", resp.StatusCode)
	}
	if got, want := resp.Header.Get("Location"), wantLocation+"/events"; got != want {
		t.Errorf("transferred issue events Location = %q, want %q", got, want)
	}

	resp, body = request(t, noFollow, http.MethodGet, s.URL()+"/repos/acme/base/issues/4", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("transferred issue with missing target repo: status = %d, want 404 (body %s)", resp.StatusCode, body)
	}
	if got := resp.Header.Get("Location"); got != "" {
		t.Errorf("missing target repository answered Location %q, want none", got)
	}
	if msg := issuesString(t, "missing target message", decodeIssuesObject(t, "missing target", body)["message"]); msg == "" {
		t.Error("missing target 404 has empty message")
	}

	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/base/issues/999", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing issue: status = %d, want 404 (body %s)", resp.StatusCode, body)
	}
	if msg := issuesString(t, "missing issue message", decodeIssuesObject(t, "missing issue", body)["message"]); msg == "" {
		t.Error("missing issue 404 has empty message")
	}
}

// TestIssueStateReasonAndEvents checks state_reason values and issue event contents, ordering and pagination.
func TestIssueStateReasonAndEvents(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 3, 6, 10, 0, 0, 0, time.UTC)
	s := New(t, newTestClock(base).Now)
	s.SetRepo("acme/repo", Repo{ID: 1})

	t0 := base
	t1 := base.Add(time.Hour)
	t2 := base.Add(2 * time.Hour)
	t3 := base.Add(3 * time.Hour)
	s.SetIssue("acme/repo", Issue{
		Number:     1,
		Title:      "reopened open",
		CreatedAt:  t0,
		UpdatedAt:  t2,
		ReopenedAt: []time.Time{t1, t2},
	})
	s.SetIssue("acme/repo", Issue{
		Number:     2,
		Title:      "reopened closed",
		State:      "closed",
		CreatedAt:  t0,
		UpdatedAt:  t3,
		ClosedAt:   t3,
		ReopenedAt: []time.Time{t1, t2},
	})
	s.SetIssue("acme/repo", Issue{Number: 3, Title: "plain open", CreatedAt: t0, UpdatedAt: t0})

	resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues?state=all", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list issues: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	items := decodeIssuesArray(t, "list issues", body)
	reopened := issuesItemByNumber(t, "list issues", items, 1)
	if got := issuesString(t, "reopened issue state_reason", reopened["state_reason"]); got != "reopened" {
		t.Errorf("reopened issue state_reason = %q, want reopened", got)
	}
	if reopened["closed_at"] != nil {
		t.Errorf("reopened open issue closed_at = %v, want null", reopened["closed_at"])
	}
	plain := issuesItemByNumber(t, "list issues", items, 3)
	if plain["state_reason"] != nil {
		t.Errorf("plain open issue state_reason = %v, want null", plain["state_reason"])
	}
	closedReopened := issuesItemByNumber(t, "list issues", items, 2)
	if got := issuesString(t, "closed reopened state_reason", closedReopened["state_reason"]); got != "completed" {
		t.Errorf("closed reopened state_reason = %q, want completed", got)
	}

	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues/1", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get reopened issue: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	if got := issuesString(t, "get reopened state_reason", decodeIssuesObject(t, "get reopened", body)["state_reason"]); got != "reopened" {
		t.Errorf("get reopened state_reason = %q, want reopened", got)
	}

	checkEvents := func(t *testing.T, body []byte, want []string, wantTimes []time.Time) {
		t.Helper()
		items := decodeIssuesArray(t, "events", body)
		if len(items) != len(want) {
			t.Fatalf("events = %d, want %d (body %s)", len(items), len(want), body)
		}
		for i, item := range items {
			assertIssuesFields(t, fmt.Sprintf("event %d", i), item, "event", "created_at")
			if got := issuesString(t, fmt.Sprintf("event %d type", i), item["event"]); got != want[i] {
				t.Errorf("event %d type = %q, want %q", i, got, want[i])
			}
			if got := issuesTime(t, fmt.Sprintf("event %d created_at", i), item["created_at"]); !got.Equal(wantTimes[i]) {
				t.Errorf("event %d created_at = %v, want %v", i, got, wantTimes[i])
			}
		}
	}

	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues/1/events", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("events issue 1: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	checkEvents(t, body, []string{"closed", "reopened", "closed", "reopened"}, []time.Time{t1, t1, t2, t2})

	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues/2/events", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("events issue 2: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	checkEvents(t, body, []string{"closed", "reopened", "closed", "reopened", "closed"}, []time.Time{t1, t1, t2, t2, t3})

	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues/3/events", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("events issue 3: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	if got := bytes.TrimSpace(body); !bytes.Equal(got, []byte("[]")) {
		t.Errorf("empty events body = %s, want []", body)
	}

	page1, page1Body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues/2/events?per_page=2&page=1", nil)
	if page1.StatusCode != http.StatusOK {
		t.Fatalf("events page 1: status = %d, want 200 (body %s)", page1.StatusCode, page1Body)
	}
	checkEvents(t, page1Body, []string{"closed", "reopened"}, []time.Time{t1, t1})
	links := parseLinks(t, page1.Header.Get("Link"))
	next, ok := links["next"]
	if !ok {
		t.Fatal("events page 1 Link has no next")
	}
	page2, page2Body := request(t, nil, http.MethodGet, next.String(), nil)
	if page2.StatusCode != http.StatusOK {
		t.Fatalf("events page 2: status = %d, want 200 (body %s)", page2.StatusCode, page2Body)
	}
	checkEvents(t, page2Body, []string{"closed", "reopened"}, []time.Time{t2, t2})
	links = parseLinks(t, page2.Header.Get("Link"))
	next, ok = links["next"]
	if !ok {
		t.Fatal("events page 2 Link has no next")
	}
	page3, page3Body := request(t, nil, http.MethodGet, next.String(), nil)
	if page3.StatusCode != http.StatusOK {
		t.Fatalf("events page 3: status = %d, want 200 (body %s)", page3.StatusCode, page3Body)
	}
	checkEvents(t, page3Body, []string{"closed"}, []time.Time{t3})
	if links = parseLinks(t, page3.Header.Get("Link")); links["next"] != nil {
		t.Errorf("events page 3 unexpectedly has next link %s", links["next"])
	}

	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues/99/events", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("events for missing issue: status = %d, want 404 (body %s)", resp.StatusCode, body)
	}
}

// TestIssueComments checks comment fields, ordering, filters, edits, since and pagination across issue and pull targets.
func TestIssueComments(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 3, 7, 10, 0, 0, 0, time.UTC)
	clk := newTestClock(base)
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 3})

	s.SetIssue("acme/repo", Issue{Number: 1, Title: "one"})
	s.SetIssue("acme/repo", Issue{Number: 2, Title: "two"})
	s.SetPullRequest("acme/repo", PullRequest{Number: 3, Title: "pr", Head: "topic", HeadSHA: "abc"})
	s.SetIssue("acme/repo", Issue{Number: 4, Title: "deleted", Deleted: true})
	s.SetIssue("acme/repo", Issue{Number: 5, Title: "transferred", TransferredTo: "other/repo#1"})

	t0 := base
	s.AddComment("acme/repo", 1, "issue one")
	t1 := base.Add(5 * time.Second)
	clk.Set(t1)
	s.AddComment("acme/repo", 3, "pull three")
	t2 := base.Add(10 * time.Second)
	clk.Set(t2)
	s.AddComment("acme/repo", 2, "issue two")
	t3 := base.Add(15 * time.Second)
	clk.Set(t3)
	s.AddComment("acme/repo", 4, "deleted issue comment")
	t4 := base.Add(20 * time.Second)
	clk.Set(t4)
	s.AddComment("acme/repo", 5, "transferred issue comment")

	commentFields := []string{"id", "body", "user", "created_at", "updated_at", "html_url", "issue_url"}
	checkComment := func(t *testing.T, item map[string]any, id int64, body string, created, updated time.Time, kind string, issue int) {
		t.Helper()
		assertIssuesFields(t, fmt.Sprintf("comment %d", id), item, commentFields...)
		if got := int64(issuesInt(t, "comment id", item["id"])); got != id {
			t.Errorf("comment id = %d, want %d", got, id)
		}
		if got := issuesString(t, "comment body", item["body"]); got != body {
			t.Errorf("comment %d body = %q, want %q", id, got, body)
		}
		user, ok := item["user"].(map[string]any)
		if !ok {
			t.Fatalf("comment %d user = %v, want object", id, item["user"])
		}
		assertIssuesFields(t, fmt.Sprintf("comment %d user", id), user, "login")
		if got := issuesString(t, "comment user login", user["login"]); got != "commenter" {
			t.Errorf("comment %d user.login = %q, want commenter", id, got)
		}
		if got := issuesTime(t, "comment created_at", item["created_at"]); !got.Equal(created) {
			t.Errorf("comment %d created_at = %v, want %v", id, got, created)
		}
		if got := issuesTime(t, "comment updated_at", item["updated_at"]); !got.Equal(updated) {
			t.Errorf("comment %d updated_at = %v, want %v", id, got, updated)
		}
		issueText := fmt.Sprint(issue)
		commentText := fmt.Sprint(id)
		wantHTML := "https://github.com/acme/repo/" + kind + "/" + issueText + "#issuecomment-" + commentText
		if got := issuesString(t, "comment html_url", item["html_url"]); got != wantHTML {
			t.Errorf("comment %d html_url = %q, want %q", id, got, wantHTML)
		}
		wantIssueURL := "https://api.github.com/repos/acme/repo/issues/" + issueText
		if got := issuesString(t, "comment issue_url", item["issue_url"]); got != wantIssueURL {
			t.Errorf("comment %d issue_url = %q, want %q", id, got, wantIssueURL)
		}
	}

	resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues/comments", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("default comments: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	items := decodeIssuesArray(t, "default comments", body)
	if len(items) != 3 {
		t.Fatalf("default comments count = %d, want 3 (body %s)", len(items), body)
	}
	checkComment(t, items[0], 1, "issue one", t0, t0, "issues", 1)
	checkComment(t, items[1], 2, "pull three", t1, t1, "pull", 3)
	checkComment(t, items[2], 3, "issue two", t2, t2, "issues", 2)

	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues/comments?direction=desc", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("direction without sort comments: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	ignored := decodeIssuesArray(t, "direction without sort comments", body)
	if got, want := issuesIDs(t, "direction without sort comments", ignored), []int{1, 2, 3}; !slices.Equal(got, want) {
		t.Errorf("direction without sort comments IDs = %v, want %v", got, want)
	}

	t5 := base.Add(25 * time.Second)
	clk.Set(t5)
	s.EditComment("acme/repo", 1, 1, "edited one")

	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues/comments?sort=updated&direction=asc", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("updated comments: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	byUpdated := decodeIssuesArray(t, "updated comments", body)
	if len(byUpdated) != 3 {
		t.Fatalf("updated comments count = %d, want 3", len(byUpdated))
	}
	if got := issuesInt(t, "updated first id", byUpdated[0]["id"]); got != 2 {
		t.Errorf("updated comments first id = %d, want 2", got)
	}
	if got := issuesInt(t, "updated second id", byUpdated[1]["id"]); got != 3 {
		t.Errorf("updated comments second id = %d, want 3", got)
	}
	checkComment(t, byUpdated[2], 1, "edited one", t0, t5, "issues", 1)

	sinceQuery := url.Values{"since": {t2.Format(time.RFC3339)}}
	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues/comments?"+sinceQuery.Encode(), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("comments since: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	sinceItems := decodeIssuesArray(t, "comments since", body)
	if got, want := issuesIDs(t, "comments since IDs", sinceItems), []int{1, 3}; !slices.Equal(got, want) {
		t.Errorf("comments since IDs = %v, want %v", got, want)
	}

	afterQuery := url.Values{"since": {t5.Add(time.Second).Format(time.RFC3339)}}
	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues/comments?"+afterQuery.Encode(), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("comments since after all: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	if got := bytes.TrimSpace(body); !bytes.Equal(got, []byte("[]")) {
		t.Errorf("comments since after all body = %s, want []", body)
	}

	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues/comments?per_page=2&page=2", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("comments page 2: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	page2 := decodeIssuesArray(t, "comments page 2", body)
	if len(page2) != 1 || issuesInt(t, "comments page 2 id", page2[0]["id"]) != 3 {
		t.Errorf("comments page 2 = %v, want only comment 3", page2)
	}
}

// TestEditComment checks that EditComment changes only the selected comment body and updated time.
func TestEditComment(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 3, 8, 10, 0, 0, 0, time.UTC)
	clk := newTestClock(base)
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 1})
	s.SetIssue("acme/repo", Issue{Number: 1, Title: "one"})
	s.SetIssue("acme/repo", Issue{Number: 2, Title: "two"})

	t0 := base
	s.AddComment("acme/repo", 1, "one")
	t1 := base.Add(time.Minute)
	clk.Set(t1)
	s.AddComment("acme/repo", 1, "two")
	t2 := base.Add(2 * time.Minute)
	clk.Set(t2)
	s.AddComment("acme/repo", 1, "three")
	s.AddComment("acme/repo", 2, "other issue")
	t3 := base.Add(3 * time.Minute)
	clk.Set(t3)
	s.EditComment("ACME/REPO", 1, 2, "changed two")

	resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues/comments?sort=created&direction=asc", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("comments: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	items := decodeIssuesArray(t, "comments", body)
	if len(items) != 4 {
		t.Fatalf("comments count = %d, want 4 (body %s)", len(items), body)
	}
	wantIDs := []int{1, 2, 3, 4}
	if got := issuesIDs(t, "comments", items); !slices.Equal(got, wantIDs) {
		t.Fatalf("comment IDs = %v, want %v", got, wantIDs)
	}
	if got := issuesString(t, "comment 1 body", items[0]["body"]); got != "one" {
		t.Errorf("comment 1 body = %q, want one", got)
	}
	if got := issuesTime(t, "comment 1 created_at", items[0]["created_at"]); !got.Equal(t0) {
		t.Errorf("comment 1 created_at = %v, want %v", got, t0)
	}
	if got := issuesTime(t, "comment 1 updated_at", items[0]["updated_at"]); !got.Equal(t0) {
		t.Errorf("comment 1 updated_at = %v, want %v", got, t0)
	}
	if got := issuesString(t, "comment 2 body", items[1]["body"]); got != "changed two" {
		t.Errorf("comment 2 body = %q, want changed two", got)
	}
	if got := issuesTime(t, "comment 2 created_at", items[1]["created_at"]); !got.Equal(t1) {
		t.Errorf("comment 2 created_at = %v, want %v", got, t1)
	}
	if got := issuesTime(t, "comment 2 updated_at", items[1]["updated_at"]); !got.Equal(t3) {
		t.Errorf("comment 2 updated_at = %v, want %v", got, t3)
	}
	if got := issuesString(t, "comment 3 body", items[2]["body"]); got != "three" {
		t.Errorf("comment 3 body = %q, want three", got)
	}
	if got := issuesTime(t, "comment 3 updated_at", items[2]["updated_at"]); !got.Equal(t2) {
		t.Errorf("comment 3 updated_at = %v, want %v", got, t2)
	}
	if got := issuesString(t, "comment 4 body", items[3]["body"]); got != "other issue" {
		t.Errorf("comment 4 body = %q, want other issue", got)
	}
	if got := issuesTime(t, "comment 4 updated_at", items[3]["updated_at"]); !got.Equal(t2) {
		t.Errorf("comment 4 updated_at = %v, want %v", got, t2)
	}
}

// TestEditCommentRejectsInvalidTarget checks that EditComment fails the test for unknown projects and missing comments.
func TestEditCommentRejectsInvalidTarget(t *testing.T) {
	t.Parallel()

	tb := newRecordingTB(t)
	clk := newTestClock(time.Date(2026, 3, 9, 10, 0, 0, 0, time.UTC))
	s := New(tb, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 1})
	s.AddComment("acme/repo", 1, "one")

	if callAndWait(func() { s.EditComment("acme/missing", 1, 1, "body") }) {
		t.Error("EditComment on unknown project returned normally, want failure")
	}
	if callAndWait(func() { s.EditComment("acme/repo", 1, 2, "body") }) {
		t.Error("EditComment with missing comment returned normally, want failure")
	}
	if !tb.hasFailed() {
		t.Fatal("EditComment with invalid targets did not fail the test")
	}
	joined := strings.Join(tb.messagesCopy(), "\n")
	if !strings.Contains(joined, "acme/missing") {
		t.Errorf("EditComment failure messages %q do not name acme/missing", joined)
	}
	if !strings.Contains(joined, "comment 2") {
		t.Errorf("EditComment failure messages %q do not mention comment 2", joined)
	}
	tb.runCleanups()
}

// TestIssuesRenamedRepository checks issue, comment, event and pull reads after a repository rename.
func TestIssuesRenamedRepository(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 3, 10, 10, 0, 0, 0, time.UTC)
	s := New(t, newTestClock(base).Now)
	s.SetRepo("acme/old", Repo{ID: 5})
	s.SetIssue("acme/old", Issue{Number: 1, Title: "renamed issue", Labels: []string{"bug"}})
	s.SetPullRequest("acme/old", PullRequest{Number: 2, Title: "renamed pr", Head: "topic", HeadSHA: "sha"})
	s.AddComment("acme/old", 1, "hello")
	s.Rename("acme/old", "acme/new")

	resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/new/issues", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("renamed issues by new name: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	items := decodeIssuesArray(t, "renamed issues", body)
	if got, want := issuesNumbers(t, "renamed issues", items), []int{2, 1}; !slices.Equal(got, want) {
		t.Errorf("renamed issues numbers = %v, want %v", got, want)
	}
	for _, item := range items {
		if got := issuesString(t, "renamed repository_url", item["repository_url"]); got != "https://api.github.com/repos/acme/new" {
			t.Errorf("renamed item repository_url = %q, want new name", got)
		}
	}

	oldResp, oldBody := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/old/issues", nil)
	if oldResp.StatusCode != http.StatusOK {
		t.Fatalf("renamed issues by old name: status = %d, want 200 (body %s)", oldResp.StatusCode, oldBody)
	}
	if !bytes.Equal(oldBody, body) {
		t.Errorf("renamed issues by old name body differs:\n%s\nvs\n%s", oldBody, body)
	}

	byIDResp, byIDBody := request(t, nil, http.MethodGet, s.URL()+"/repositories/5/issues", nil)
	if byIDResp.StatusCode != http.StatusOK {
		t.Fatalf("renamed issues by ID: status = %d, want 200 (body %s)", byIDResp.StatusCode, byIDBody)
	}
	if !bytes.Equal(byIDBody, body) {
		t.Errorf("renamed issues by ID body differs:\n%s\nvs\n%s", byIDBody, body)
	}

	noFollow := noRedirectClient()
	redirectResp, _ := request(t, noFollow, http.MethodGet, s.URL()+"/repos/acme/old/issues", nil)
	if redirectResp.StatusCode != http.StatusMovedPermanently {
		t.Errorf("old name status = %d, want 301", redirectResp.StatusCode)
	}
	if got, want := redirectResp.Header.Get("Location"), s.URL()+"/repositories/5/issues"; got != want {
		t.Errorf("old name Location = %q, want %q", got, want)
	}

	singleResp, singleBody := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/old/issues/1", nil)
	if singleResp.StatusCode != http.StatusOK {
		t.Fatalf("renamed single issue: status = %d, want 200 (body %s)", singleResp.StatusCode, singleBody)
	}
	single := decodeIssuesObject(t, "renamed single issue", singleBody)
	if got := issuesString(t, "renamed single title", single["title"]); got != "renamed issue" {
		t.Errorf("renamed single title = %q, want renamed issue", got)
	}

	commentsResp, commentsBody := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/old/issues/comments", nil)
	if commentsResp.StatusCode != http.StatusOK {
		t.Fatalf("renamed comments: status = %d, want 200 (body %s)", commentsResp.StatusCode, commentsBody)
	}
	comments := decodeIssuesArray(t, "renamed comments", commentsBody)
	if len(comments) != 1 {
		t.Fatalf("renamed comments count = %d, want 1", len(comments))
	}
	if got := issuesString(t, "renamed comment html_url", comments[0]["html_url"]); got != "https://github.com/acme/new/issues/1#issuecomment-1" {
		t.Errorf("renamed comment html_url = %q", got)
	}
	if got := issuesString(t, "renamed comment issue_url", comments[0]["issue_url"]); got != "https://api.github.com/repos/acme/new/issues/1" {
		t.Errorf("renamed comment issue_url = %q", got)
	}

	eventsResp, eventsBody := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/old/issues/1/events", nil)
	if eventsResp.StatusCode != http.StatusOK {
		t.Fatalf("renamed events: status = %d, want 200 (body %s)", eventsResp.StatusCode, eventsBody)
	}
	if got := bytes.TrimSpace(eventsBody); !bytes.Equal(got, []byte("[]")) {
		t.Errorf("renamed events body = %s, want []", eventsBody)
	}
}

// TestIssueQueriesRejected checks that unsupported issue query values and parameters answer 422 and fail at cleanup.
func TestIssueQueriesRejected(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		path   string
		needle string
	}{
		{"issues state value", "/repos/acme/repo/issues?state=merged", "merged"},
		{"issues sort value", "/repos/acme/repo/issues?sort=comments", "comments"},
		{"issues direction value", "/repos/acme/repo/issues?direction=up", "up"},
		{"issues since value", "/repos/acme/repo/issues?since=yesterday", "since"},
		{"issues unknown parameter", "/repos/acme/repo/issues?milestone=1", "milestone"},
		{"single issue parameter", "/repos/acme/repo/issues/1?state=open", "state"},
		{"events parameter", "/repos/acme/repo/issues/1/events?sort=updated", "sort"},
		{"comments sort value", "/repos/acme/repo/issues/comments?sort=popularity", "popularity"},
		{"comments state parameter", "/repos/acme/repo/issues/comments?state=closed", "state"},
		{"comments direction value", "/repos/acme/repo/issues/comments?direction=sideways", "sideways"},
		{"comments since value", "/repos/acme/repo/issues/comments?since=not-a-time", "since"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tb := newRecordingTB(t)
			clk := newTestClock(time.Date(2026, 3, 11, 10, 0, 0, 0, time.UTC))
			s := New(tb, clk.Now)
			s.SetRepo("acme/repo", Repo{ID: 1})
			s.SetIssue("acme/repo", Issue{Number: 1, Title: "one"})

			resp, body := request(t, nil, http.MethodGet, s.URL()+tc.path, nil)
			if resp.StatusCode != http.StatusUnprocessableEntity {
				t.Errorf("%s: status = %d, want 422 (body %s)", tc.path, resp.StatusCode, body)
			}
			message := issuesString(t, "error message", decodeIssuesObject(t, tc.path, body)["message"])
			if !strings.Contains(strings.ToLower(message), strings.ToLower(tc.needle)) {
				t.Errorf("%s: message %q does not mention %q", tc.path, message, tc.needle)
			}
			if tb.hasFailed() {
				t.Errorf("%s: unsupported query failed the test before cleanup: %v", tc.path, tb.messagesCopy())
			}
			if !callAndWait(tb.runCleanups) {
				t.Errorf("%s: cleanup did not return normally", tc.path)
			}
			if !tb.hasFailed() {
				t.Errorf("%s: unsupported query did not fail the test at cleanup", tc.path)
			}
			after := tb.messagesCopy()
			joined := strings.Join(after, "\n")
			if !strings.Contains(strings.ToLower(joined), strings.ToLower(tc.needle)) {
				t.Errorf("%s: failure messages %q do not mention %q", tc.path, joined, tc.needle)
			}
			if len(after) != 1 {
				t.Errorf("%s: cleanup reported %d failures, want 1: %v", tc.path, len(after), after)
			}
		})
	}
}

// TestMalformedTransferredToFailsAtCleanup checks that a malformed transfer target answers 404 and fails only at cleanup.
func TestMalformedTransferredToFailsAtCleanup(t *testing.T) {
	t.Parallel()

	for _, suffix := range []string{"", "/events"} {
		name := "issue"
		if suffix != "" {
			name = "events"
		}
		t.Run(name, func(t *testing.T) {
			tb := newRecordingTB(t)
			clk := newTestClock(time.Date(2026, 3, 12, 10, 0, 0, 0, time.UTC))
			s := New(tb, clk.Now)
			s.SetRepo("acme/repo", Repo{ID: 1})
			s.SetIssue("acme/repo", Issue{Number: 1, Title: "bad transfer", TransferredTo: "bad-transfer"})

			resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues/1"+suffix, nil)
			if resp.StatusCode != http.StatusNotFound {
				t.Fatalf("malformed transfer %s: status = %d, want 404 (body %s)", name, resp.StatusCode, body)
			}
			if msg := issuesString(t, "malformed transfer message", decodeIssuesObject(t, name, body)["message"]); msg == "" {
				t.Error("malformed transfer 404 has empty message")
			}
			if tb.hasFailed() {
				t.Fatalf("malformed transfer failed before cleanup: %v", tb.messagesCopy())
			}
			if !callAndWait(tb.runCleanups) {
				t.Fatal("cleanup did not return normally")
			}
			if !tb.hasFailed() {
				t.Fatal("malformed transfer did not fail the test at cleanup")
			}
			messages := tb.messagesCopy()
			if len(messages) != 1 {
				t.Fatalf("cleanup reported %d failures, want 1: %v", len(messages), messages)
			}
			joined := messages[0]
			for _, want := range []string{"malformed TransferredTo", "bad-transfer", "issue 1"} {
				if !strings.Contains(joined, want) {
					t.Errorf("cleanup failure %q does not mention %q", joined, want)
				}
			}
		})
	}
}

// TestIssueTimesNormalizedSortingAndSince checks UTC second truncation, tie ordering by number and second-precision since.
func TestIssueTimesNormalizedSortingAndSince(t *testing.T) {
	t.Parallel()

	zone := time.FixedZone("UTC+8", 8*60*60)
	base := time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC)
	s := New(t, newTestClock(base).Now)
	s.SetRepo("acme/repo", Repo{ID: 1})

	s.SetIssue("acme/repo", Issue{
		Number:    3,
		Title:     "three",
		CreatedAt: base.Add(500 * time.Millisecond),
		UpdatedAt: base.Add(400 * time.Millisecond),
	})
	s.SetIssue("acme/repo", Issue{
		Number:    1,
		Title:     "one",
		CreatedAt: time.Date(2026, 4, 1, 18, 0, 0, 900000000, zone),
		UpdatedAt: time.Date(2026, 4, 1, 18, 0, 0, 100000000, zone),
	})
	s.SetIssue("acme/repo", Issue{
		Number:    2,
		Title:     "two",
		CreatedAt: base.Add(200 * time.Millisecond),
		UpdatedAt: base.Add(800 * time.Millisecond),
	})

	checkOrder := func(t *testing.T, query string, want []int) []map[string]any {
		t.Helper()
		resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues?"+query, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("issues?%s: status = %d, want 200 (body %s)", query, resp.StatusCode, body)
		}
		items := decodeIssuesArray(t, "issues?"+query, body)
		if got := issuesNumbers(t, "issues?"+query, items); !slices.Equal(got, want) {
			t.Errorf("issues?%s numbers = %v, want %v", query, got, want)
		}
		return items
	}

	items := checkOrder(t, "state=all&sort=created&direction=asc", []int{1, 2, 3})
	for _, item := range items {
		for _, field := range []string{"created_at", "updated_at"} {
			if got := issuesString(t, "issue "+field, item[field]); got != "2026-04-01T10:00:00Z" {
				t.Errorf("issue %v %s = %q, want 2026-04-01T10:00:00Z", item["number"], field, got)
			}
		}
	}
	checkOrder(t, "state=all&sort=created&direction=desc", []int{3, 2, 1})
	checkOrder(t, "state=all&sort=updated&direction=asc", []int{1, 2, 3})
	checkOrder(t, "state=all&sort=updated&direction=desc", []int{3, 2, 1})

	checkOrder(t, "state=all&sort=created&direction=asc&since="+url.QueryEscape(base.Format(time.RFC3339)), []int{1, 2, 3})
	localSince := time.Date(2026, 4, 1, 18, 0, 0, 500000000, zone).Format(time.RFC3339Nano)
	checkOrder(t, "state=all&sort=created&direction=asc&since="+url.QueryEscape(localSince), []int{1, 2, 3})
	checkOrder(t, "state=all&sort=created&direction=asc&since="+url.QueryEscape(base.Add(time.Second).Format(time.RFC3339)), []int{})
}

// TestIssueEventTimesNormalized checks that closed and reopened event times are UTC seconds.
func TestIssueEventTimesNormalized(t *testing.T) {
	t.Parallel()

	zone := time.FixedZone("UTC+8", 8*60*60)
	base := time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC)
	s := New(t, newTestClock(base).Now)
	s.SetRepo("acme/repo", Repo{ID: 1})

	closedAt := time.Date(2026, 4, 1, 18, 30, 0, 750000000, zone)
	reopenAt := time.Date(2026, 4, 1, 18, 31, 0, 250000000, zone)
	s.SetIssue("acme/repo", Issue{
		Number:    1,
		Title:     "reopened",
		State:     "closed",
		CreatedAt: base,
		UpdatedAt: closedAt,
		ClosedAt:  closedAt,
	})
	s.SetIssue("acme/repo", Issue{
		Number:     1,
		Title:      "reopened",
		State:      "open",
		UpdatedAt:  reopenAt,
		ReopenedAt: []time.Time{reopenAt},
	})

	resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues/1", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("reopened issue: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	issue := decodeIssuesObject(t, "reopened issue", body)
	if issue["closed_at"] != nil {
		t.Errorf("reopened open issue closed_at = %v, want null", issue["closed_at"])
	}
	if got := issuesString(t, "reopened issue state_reason", issue["state_reason"]); got != "reopened" {
		t.Errorf("reopened issue state_reason = %q, want reopened", got)
	}
	if got := issuesString(t, "reopened issue updated_at", issue["updated_at"]); got != "2026-04-01T10:31:00Z" {
		t.Errorf("reopened issue updated_at = %q, want 2026-04-01T10:31:00Z", got)
	}

	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues/1/events", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("reopened events: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	events := decodeIssuesArray(t, "reopened events", body)
	wantEvents := []string{"closed", "reopened"}
	wantTimes := []string{"2026-04-01T10:30:00Z", "2026-04-01T10:31:00Z"}
	if len(events) != len(wantEvents) {
		t.Fatalf("reopened events = %d, want %d (body %s)", len(events), len(wantEvents), body)
	}
	for i, event := range events {
		if got := issuesString(t, fmt.Sprintf("event %d type", i), event["event"]); got != wantEvents[i] {
			t.Errorf("event %d type = %q, want %q", i, got, wantEvents[i])
		}
		if got := issuesString(t, fmt.Sprintf("event %d created_at", i), event["created_at"]); got != wantTimes[i] {
			t.Errorf("event %d created_at = %q, want %q", i, got, wantTimes[i])
		}
	}
}

// TestIssueReopenedEventsKeepClosed checks that closing before reopening preserves closed events across open issues.
func TestIssueReopenedEventsKeepClosed(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 4, 3, 10, 0, 0, 0, time.UTC)
	clk := newTestClock(base)
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 1})

	checkEvents := func(t *testing.T, wantTypes []string, wantTimes []time.Time) {
		t.Helper()
		resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues/1/events", nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("events: status = %d, want 200 (body %s)", resp.StatusCode, body)
		}
		events := decodeIssuesArray(t, "events", body)
		if len(events) != len(wantTypes) {
			t.Fatalf("events = %d, want %d (body %s)", len(events), len(wantTypes), body)
		}
		for i, event := range events {
			if got := issuesString(t, fmt.Sprintf("event %d type", i), event["event"]); got != wantTypes[i] {
				t.Errorf("event %d type = %q, want %q", i, got, wantTypes[i])
			}
			if got := issuesTime(t, fmt.Sprintf("event %d created_at", i), event["created_at"]); !got.Equal(wantTimes[i]) {
				t.Errorf("event %d created_at = %v, want %v", i, got, wantTimes[i])
			}
		}
	}
	checkIssue := func(t *testing.T, state string) {
		t.Helper()
		resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues/1", nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("issue: status = %d, want 200 (body %s)", resp.StatusCode, body)
		}
		item := decodeIssuesObject(t, "issue", body)
		if got := issuesString(t, "issue state", item["state"]); got != state {
			t.Errorf("issue state = %q, want %q", got, state)
		}
		if state == "open" {
			if item["closed_at"] != nil {
				t.Errorf("open reopened issue closed_at = %v, want null", item["closed_at"])
			}
			if got := issuesString(t, "open reopened issue state_reason", item["state_reason"]); got != "reopened" {
				t.Errorf("open reopened issue state_reason = %q, want reopened", got)
			}
		}
	}

	t0 := base
	c1 := clk.Advance(time.Hour)
	s.SetIssue("acme/repo", Issue{Number: 1, Title: "issue", State: "closed", CreatedAt: t0, UpdatedAt: c1, ClosedAt: c1})
	r1 := clk.Advance(time.Hour)
	s.SetIssue("acme/repo", Issue{Number: 1, Title: "issue", State: "open", UpdatedAt: r1, ReopenedAt: []time.Time{r1}})
	checkIssue(t, "open")
	checkEvents(t, []string{"closed", "reopened"}, []time.Time{c1, r1})

	c2 := clk.Advance(time.Hour)
	s.SetIssue("acme/repo", Issue{Number: 1, Title: "issue", State: "closed", UpdatedAt: c2, ClosedAt: c2, ReopenedAt: []time.Time{r1}})
	checkIssue(t, "closed")
	checkEvents(t, []string{"closed", "reopened", "closed"}, []time.Time{c1, r1, c2})

	r2 := clk.Advance(time.Hour)
	s.SetIssue("acme/repo", Issue{Number: 1, Title: "issue", State: "open", UpdatedAt: r2, ReopenedAt: []time.Time{r1, r2}})
	checkIssue(t, "open")
	checkEvents(t, []string{"closed", "reopened", "closed", "reopened"}, []time.Time{c1, r1, c2, r2})
}

// TestIssueAndPullRequestInterleavedNumbers checks that shared numbering lists each number once across issues and pulls.
func TestIssueAndPullRequestInterleavedNumbers(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 4, 4, 10, 0, 0, 0, time.UTC)
	s := New(t, newTestClock(base).Now)
	s.SetRepo("acme/repo", Repo{ID: 1})
	for i := 1; i <= 4; i++ {
		at := base.Add(time.Duration(i) * time.Minute)
		if i%2 == 1 {
			s.SetIssue("acme/repo", Issue{Number: i, Title: fmt.Sprintf("issue %d", i), CreatedAt: at, UpdatedAt: at})
		} else {
			s.SetPullRequest("acme/repo", PullRequest{
				Number:    i,
				Title:     fmt.Sprintf("pull %d", i),
				Head:      fmt.Sprintf("topic-%d", i),
				HeadSHA:   fmt.Sprintf("sha-%d", i),
				CreatedAt: at,
				UpdatedAt: at,
			})
		}
	}

	resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues?state=all&sort=created&direction=asc", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("issues: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	items := decodeIssuesArray(t, "issues", body)
	if got := issuesNumbers(t, "issues", items); !slices.Equal(got, []int{1, 2, 3, 4}) {
		t.Fatalf("issues numbers = %v, want [1 2 3 4]", got)
	}
	seen := map[int]bool{}
	for _, item := range items {
		number := issuesInt(t, "item number", item["number"])
		if seen[number] {
			t.Errorf("number %d appears more than once in issues list", number)
		}
		seen[number] = true
		_, isPull := item["pull_request"]
		if wantPull := number%2 == 0; isPull != wantPull {
			t.Errorf("number %d pull_request present = %v, want %v", number, isPull, wantPull)
		}
	}

	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/pulls?state=all&sort=created&direction=asc", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("pulls: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	if got := pullsNumbers(t, "pulls", decodePullsArray(t, "pulls", body)); !slices.Equal(got, []int{2, 4}) {
		t.Errorf("pulls numbers = %v, want [2 4]", got)
	}
}

// TestCommentTimesNormalizedAndSecondOrder checks comment UTC second truncation and tie ordering by comment ID.
func TestCommentTimesNormalizedAndSecondOrder(t *testing.T) {
	t.Parallel()

	zone := time.FixedZone("UTC+8", 8*60*60)
	base := time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC)
	clk := newTestClock(time.Date(2026, 4, 1, 18, 0, 0, 100000000, zone))
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 1})
	s.SetIssue("acme/repo", Issue{Number: 1, Title: "issue"})

	s.AddComment("acme/repo", 1, "first")
	clk.Advance(800 * time.Millisecond)
	s.AddComment("acme/repo", 1, "second")
	clk.Advance(1 * time.Second)
	s.AddComment("acme/repo", 1, "third")
	clk.Set(time.Date(2026, 4, 1, 18, 0, 2, 700000000, zone))
	s.EditComment("acme/repo", 1, 1, "edited first")

	query := func(t *testing.T, q url.Values) []map[string]any {
		t.Helper()
		resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues/comments?"+q.Encode(), nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("comments?%s: status = %d, want 200 (body %s)", q.Encode(), resp.StatusCode, body)
		}
		return decodeIssuesArray(t, "comments", body)
	}
	ids := func(items []map[string]any) []int {
		return issuesIDs(t, "comments", items)
	}

	createdAsc := query(t, url.Values{"sort": {"created"}, "direction": {"asc"}})
	if got := ids(createdAsc); !slices.Equal(got, []int{1, 2, 3}) {
		t.Errorf("created asc comment IDs = %v, want [1 2 3]", got)
	}
	if got := ids(query(t, url.Values{"sort": {"created"}, "direction": {"desc"}})); !slices.Equal(got, []int{3, 2, 1}) {
		t.Errorf("created desc comment IDs = %v, want [3 2 1]", got)
	}
	updatedAsc := query(t, url.Values{"sort": {"updated"}, "direction": {"asc"}})
	if got := ids(updatedAsc); !slices.Equal(got, []int{2, 3, 1}) {
		t.Errorf("updated asc comment IDs = %v, want [2 3 1]", got)
	}
	if got := ids(query(t, url.Values{"sort": {"updated"}, "direction": {"desc"}})); !slices.Equal(got, []int{1, 3, 2}) {
		t.Errorf("updated desc comment IDs = %v, want [1 3 2]", got)
	}
	for _, item := range updatedAsc {
		if got := issuesInt(t, "comment id", item["id"]); got == 1 {
			if raw := issuesString(t, "comment 1 created_at", item["created_at"]); raw != "2026-04-01T10:00:00Z" {
				t.Errorf("comment 1 created_at = %q, want 2026-04-01T10:00:00Z", raw)
			}
			if raw := issuesString(t, "comment 1 updated_at", item["updated_at"]); raw != "2026-04-01T10:00:02Z" {
				t.Errorf("comment 1 updated_at = %q, want 2026-04-01T10:00:02Z", raw)
			}
		}
		if got := issuesInt(t, "comment id", item["id"]); got == 2 {
			for _, field := range []string{"created_at", "updated_at"} {
				if raw := issuesString(t, "comment 2 "+field, item[field]); raw != "2026-04-01T10:00:00Z" {
					t.Errorf("comment 2 %s = %q, want 2026-04-01T10:00:00Z", field, raw)
				}
			}
		}
	}

	localSince := time.Date(2026, 4, 1, 18, 0, 0, 500000000, zone).Format(time.RFC3339Nano)
	localItems := query(t, url.Values{"sort": {"created"}, "direction": {"asc"}, "since": {localSince}})
	if got := ids(localItems); !slices.Equal(got, []int{1, 2, 3}) {
		t.Errorf("comments since local fraction = %v, want [1 2 3]", got)
	}
	atOneSecond := query(t, url.Values{"sort": {"created"}, "direction": {"asc"}, "since": {base.Add(time.Second).Format(time.RFC3339)}})
	if got := ids(atOneSecond); !slices.Equal(got, []int{1, 3}) {
		t.Errorf("comments since base+1s = %v, want [1 3]", got)
	}
}

// TestIssueTypeResponses checks that issue lists, single reads and control
// methods agree on the issue type for typed, untyped and updated issues.
func TestIssueTypeResponses(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC)
	clk := newTestClock(base)
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 21})
	at := base.Add(time.Hour)
	s.SetIssue("acme/repo", Issue{Number: 1, Title: "typed", Type: "Bug", CreatedAt: at, UpdatedAt: at})
	s.SetIssue("acme/repo", Issue{Number: 2, Title: "untyped", CreatedAt: at, UpdatedAt: at})

	assertType := func(label string, item map[string]any, want string) {
		t.Helper()
		if want == "" {
			if value, exists := item["type"]; exists {
				t.Errorf("%s type = %v, want omitted", label, value)
			}
		} else {
			raw, exists := item["type"]
			if !exists {
				t.Errorf("%s has no type, want %q", label, want)
				return
			}
			obj, ok := raw.(map[string]any)
			if !ok {
				t.Errorf("%s type = %v, want object", label, raw)
				return
			}
			assertIssuesFields(t, label+" type", obj, "name")
			if got := issuesString(t, label+" type.name", obj["name"]); got != want {
				t.Errorf("%s type.name = %q, want %q", label, got, want)
			}
		}
		raw := issuesString(t, label+" created_at", item["created_at"])
		if !strings.HasSuffix(raw, "Z") || !issuesTime(t, label+" created_at", item["created_at"]).Equal(at) {
			t.Errorf("%s created_at = %q, want %v in UTC", label, raw, at)
		}
	}
	checkListAndSingle := func(number int, want string) {
		t.Helper()
		resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues?state=all&sort=created&direction=asc", nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("list issues: status = %d, want 200 (body %s)", resp.StatusCode, body)
		}
		items := decodeIssuesArray(t, "list issues", body)
		item := issuesItemByNumber(t, "list issues", items, number)
		wantFields := issueFieldsWanted()
		if want != "" {
			wantFields = issueFieldsWanted("type")
		}
		assertIssuesFields(t, fmt.Sprintf("list issue %d", number), item, wantFields...)
		assertType(fmt.Sprintf("list issue %d", number), item, want)

		resp, body = request(t, nil, http.MethodGet, fmt.Sprintf("%s/repos/acme/repo/issues/%d", s.URL(), number), nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("single issue %d: status = %d, want 200 (body %s)", number, resp.StatusCode, body)
		}
		single := decodeIssuesObject(t, fmt.Sprintf("single issue %d", number), body)
		assertIssuesFields(t, fmt.Sprintf("single issue %d", number), single, wantFields...)
		assertType(fmt.Sprintf("single issue %d", number), single, want)
	}
	checkListAndSingle(1, "Bug")
	checkListAndSingle(2, "")

	s.SetIssue("acme/repo", Issue{Number: 3, Title: "set typed", Type: "Feature", CreatedAt: at, UpdatedAt: at})
	checkListAndSingle(3, "Feature")
	stored := s.Issues("acme/repo")
	if len(stored) != 3 || stored[2].Number != 3 || stored[2].Type != "Feature" {
		t.Errorf("Issues = %+v, want issue 3 with type Feature", stored)
	}
	details := s.IssueDetails("acme/repo")
	if len(details) != 3 || details[2].Type != "Feature" || details[2].Issue.Type != "Feature" {
		t.Errorf("IssueDetails[2] = %+v, want type Feature on detail and issue", details[2])
	}

	clk.Advance(time.Hour)
	created := s.CreateIssue("acme/repo", IssueDetail{
		Issue: Issue{Title: "created"},
		Type:  "Task",
	})
	if created.Type != "Task" || created.Issue.Type != "Task" {
		t.Errorf("CreateIssue type = %q/%q, want Task/Task", created.Type, created.Issue.Type)
	}
	checkListAndSingle(created.Number, "Task")

	embedded := s.CreateIssue("acme/repo", IssueDetail{Issue: Issue{Title: "embedded", Type: "Bug"}})
	if embedded.Type != "Bug" || embedded.Issue.Type != "Bug" {
		t.Errorf("CreateIssue embedded type = %q/%q, want Bug/Bug", embedded.Type, embedded.Issue.Type)
	}
	checkListAndSingle(embedded.Number, "Bug")

	if err := s.ChangeIssue("acme/repo", created.Number, func(d *IssueDetail) { d.Type = "Bug" }); err != nil {
		t.Fatalf("ChangeIssue type: %v", err)
	}
	checkListAndSingle(created.Number, "Bug")
	details = s.IssueDetails("acme/repo")
	if found := details[len(details)-2]; found.Number != created.Number || found.Type != "Bug" || found.Issue.Type != "Bug" {
		t.Errorf("IssueDetails after ChangeIssue = %+v, want Bug", found)
	}

	if err := s.ChangeIssue("acme/repo", created.Number, func(d *IssueDetail) { d.Issue.Type = "Task" }); err != nil {
		t.Fatalf("ChangeIssue embedded type: %v", err)
	}
	checkListAndSingle(created.Number, "Task")

	if err := s.ChangeIssue("acme/repo", created.Number, func(d *IssueDetail) { d.Type = "" }); err != nil {
		t.Fatalf("ChangeIssue clear type: %v", err)
	}
	checkListAndSingle(created.Number, "")

	s.SetIssue("acme/repo", Issue{Number: 1, Title: "typed", CreatedAt: at, UpdatedAt: at})
	checkListAndSingle(1, "")
}
